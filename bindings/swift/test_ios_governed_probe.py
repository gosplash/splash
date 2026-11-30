import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from ios_governed_conformance import build_app, verify_launch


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
                        return f"    platform {platform}\n".encode()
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
