import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from ios_governed_conformance import build_app, main, verify_launch


class GovernedIOSProbeTests(unittest.TestCase):
    def test_build_uses_isolated_cache_and_warehouse_abi_for_each_sdk(self):
        for sdk, platform in (("iphonesimulator", "IOSSIMULATOR"), ("iphoneos", "IOS")):
            with self.subTest(sdk=sdk), tempfile.TemporaryDirectory() as work:
                root = Path(work)
                app = root / "WarehouseProbe.app"
                app.mkdir()

                def record(command, *_args, **_kwargs):
                    if "--show-sdk-path" in command:
                        return b"/fixture/sdk"
                    if "-show-build" in command:
                        return f"      cmd LC_BUILD_VERSION\n  cmdsize 32\n platform {platform}\n".encode()
                    return b""

                with patch("ios_simulator_conformance.host_command", side_effect=record) as run:
                    with patch("ios_governed_conformance.host_command", new=run):
                        build_app(root, app, "example.warehouse.probe", sdk_name=sdk)
                build = next(call for call in run.call_args_list if call.args[0][0] == "go")
                self.assertIn("-tags=splash_c_abi,splash_warehouse_c_abi", build.args[0])
                self.assertEqual(Path(build.kwargs["env"]["GOCACHE"]).parent, root)
                swift = next(call.args[0] for call in run.call_args_list if "swiftc" in call.args[0])
                self.assertIn("-lsqlite3", swift)
                self.assertIn(str(app / "WarehouseProbe"), map(str, swift))
                self.assertTrue((app / "Info.plist").is_file())

    def packaged_framework(self, root):
        framework = root / "SplashWarehouse.xcframework"
        for identifier in ("ios-arm64", "ios-arm64-simulator"):
            slice_dir = framework / identifier
            headers = slice_dir / "Headers"
            headers.mkdir(parents=True)
            (slice_dir / "libsplash_warehouse.a").write_bytes(b"archive")
            (headers / "splash_warehouse.h").write_bytes(b"header")
            (headers / "module.modulemap").write_bytes(b"module map")
        (framework / "Info.plist").write_bytes(b"metadata")
        return framework

    def test_package_links_exact_headers_and_archive_for_each_sdk(self):
        targets = (
            ("iphoneos", "IOS", "ios-arm64", "arm64-apple-ios15.0"),
            ("iphonesimulator", "IOSSIMULATOR", "ios-arm64-simulator", "arm64-apple-ios15.0-simulator"),
        )
        for sdk, platform, identifier, target in targets:
            with self.subTest(sdk=sdk), tempfile.TemporaryDirectory() as work:
                root = Path(work)
                framework = self.packaged_framework(root)
                app = root / "WarehouseProbe.app"
                app.mkdir()

                def record(command, *_args, **_kwargs):
                    if "--show-sdk-path" in command:
                        return b"/fixture/sdk"
                    if "-show-build" in command:
                        return f"      cmd LC_BUILD_VERSION\n  cmdsize 32\n platform {platform}\n".encode()
                    return b""

                with patch("ios_governed_conformance.host_command", side_effect=record) as run:
                    with patch("ios_governed_conformance.build_runtime_archive") as rebuild:
                        build_app(root, app, "example.warehouse.probe", sdk_name=sdk, xcframework=framework)
                rebuild.assert_not_called()
                link = next(call for call in run.call_args_list if "swiftc" in call.args[0])
                self.assertEqual(link.kwargs["timeout"], 300)
                swift = link.args[0]
                self.assertEqual(swift[:8], ["xcrun", "--sdk", sdk, "swiftc", "-sdk", "/fixture/sdk", "-target", target])
                self.assertEqual(swift[swift.index("-I") + 1], framework / identifier / "Headers")
                self.assertIn(framework / identifier / "libsplash_warehouse.a", swift)
                self.assertNotIn(framework / next(row[2] for row in targets if row[0] != sdk) / "libsplash_warehouse.a", swift)
                self.assertEqual(run.call_args_list[-1].args[0], ["xcrun", "vtool", "-show-build", app / "WarehouseProbe"])

    def test_rejects_missing_linked_or_nonregular_package_inputs_before_linking(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            framework = self.packaged_framework(root)
            app = root / "WarehouseProbe.app"
            app.mkdir()
            missing_slice = framework / "ios-arm64-simulator"
            outside = root / "outside"
            outside.mkdir()
            library = missing_slice / "libsplash_warehouse.a"
            headers = missing_slice / "Headers"
            module_map = headers / "module.modulemap"
            framework_link = root / "PackageLink.xcframework"
            framework_link.symlink_to(framework, target_is_directory=True)
            cases = (
                ("framework symlink", framework_link, None, None),
                ("plain archive", library, None, None),
                ("missing slice", framework, missing_slice, None),
                ("slice symlink", framework, missing_slice, outside),
                ("headers symlink", framework, headers, outside),
                ("module map symlink", framework, module_map, library),
                ("missing header", framework, headers / "splash_warehouse.h", None),
                ("archive symlink", framework, library, module_map),
                ("missing metadata", framework, framework / "Info.plist", None),
            )
            for label, package, mutation, link in cases:
                with self.subTest(label=label), patch("ios_governed_conformance.host_command") as host:
                    original = root / "saved"
                    if mutation is not None:
                        mutation.rename(original)
                        if link is not None:
                            mutation.symlink_to(link, target_is_directory=original.is_dir())
                    try:
                        with self.assertRaises(ValueError):
                            build_app(root, app, "example.warehouse.probe", xcframework=package)
                    finally:
                        if mutation is not None:
                            if link is not None:
                                mutation.unlink()
                            original.rename(mutation)
                    host.assert_not_called()

    def test_package_rejects_wrong_linked_platform_or_legacy_load_command(self):
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            framework = self.packaged_framework(root)
            app = root / "WarehouseProbe.app"
            app.mkdir()
            for load_command in (b" cmd LC_BUILD_VERSION\n platform IOS\n",
                                 b" cmd LC_VERSION_MIN_IPHONEOS\n platform IOSSIMULATOR\n"):
                with self.subTest(load_command=load_command):
                    with patch("ios_governed_conformance.host_command", side_effect=(b"/sdk", b"", load_command)):
                        with self.assertRaisesRegex(ValueError, "does not target iphonesimulator"):
                            build_app(root, app, "example.warehouse.probe", xcframework=framework)

    def test_package_cli_checks_device_and_simulator_links_before_replay(self):
        events = []
        argv = ["probe", "--device", "12345678-1234-1234-1234-123456789ab0", "--xcframework", "/fixture/Runtime.xcframework"]
        with patch.object(sys, "argv", argv), patch("ios_governed_conformance.platform.system", return_value="Darwin"), \
                patch("ios_governed_conformance.platform.machine", return_value="arm64"), \
                patch("ios_governed_conformance.booted_ios", return_value=("iPhone", "iOS")), \
                patch("ios_governed_conformance.stage_fixtures"), patch("ios_governed_conformance.host_command"), \
                patch("ios_governed_conformance.build_app", side_effect=lambda *_, **kwargs: events.append(kwargs)), \
                patch("ios_governed_conformance.simulator_probe", side_effect=lambda *_: events.append("replay")):
            self.assertEqual(main(), 0)
        self.assertEqual(events, [
            {"sdk_name": "iphoneos", "xcframework": Path(argv[-1])},
            {"xcframework": Path(argv[-1])},
            "replay",
        ])

    def test_requires_a_matching_launch_and_result(self):
        result = {"status": 0, "receipt": 1}
        matching = {"runId": "a", "fixture": "normal", "mode": "commit", "sdk": "iphonesimulator", "result": result}
        self.assertEqual(verify_launch(json.dumps(matching).encode(), "a", "normal", "commit", result), result)
        for change in ({"runId": "b"}, {"fixture": "lost"}, {"mode": "wrong-pin"}, {"sdk": "iphoneos"},
                       {"result": {"status": False, "receipt": 1}}, {"error": "sqlite"}):
            with self.subTest(change=change), self.assertRaises(ValueError):
                verify_launch(json.dumps({**matching, **change}).encode(), "a", "normal", "commit", result)


if __name__ == "__main__":
    unittest.main()
