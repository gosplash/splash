import plistlib
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from ios_simulator_conformance import build_app, verify_result


class IOSProbeBuildTests(unittest.TestCase):
    def test_uses_matching_sdk_target_and_bundle_platform(self):
        for sdk, target, platform_name in (
            ("iphonesimulator", "arm64-apple-ios15.0-simulator", "iPhoneSimulator"),
            ("iphoneos", "arm64-apple-ios15.0", "iPhoneOS"),
        ):
            with self.subTest(sdk=sdk), tempfile.TemporaryDirectory() as directory:
                stage = Path(directory)
                app = stage / "VMProbe.app"
                app.mkdir()
                with patch("ios_simulator_conformance.host_command", return_value=b"/fixture/sdk") as run:
                    build_app(stage, app, "example.splash.probe", sdk_name=sdk)

                self.assertEqual(run.call_args_list[0].args[0], ["xcrun", "--sdk", sdk, "--show-sdk-path"])
                go_env = run.call_args_list[1].kwargs["env"]
                self.assertEqual((go_env["GOOS"], go_env["GOARCH"]), ("ios", "arm64"))
                self.assertIn(f"--sdk {sdk} clang -target {target} ", Path(go_env["CC"]).read_text())
                for call in run.call_args_list[2:]:
                    self.assertEqual(call.args[0][:8], ["xcrun", "--sdk", sdk, "swiftc", "-sdk", "/fixture/sdk", "-target", target])
                info = plistlib.loads((app / "Info.plist").read_bytes())
                self.assertEqual(info["CFBundleIdentifier"], "example.splash.probe")
                self.assertEqual(info["CFBundleSupportedPlatforms"], [platform_name])
                self.assertEqual(info["DTPlatformName"], sdk)

    def test_device_grader_rejects_simulator_or_malformed_rows(self):
        for rows in (b'[{"target":"iphonesimulator"}]', b'[null]'):
            with self.subTest(rows=rows), self.assertRaisesRegex(ValueError, "evidence target"):
                verify_result(rows, {"warehouse": None}, None, None, sdk_name="iphoneos")

    def test_device_grader_rejects_a_saved_result_from_an_earlier_launch(self):
        rows = b'[{"target":"iphoneos","runID":"previous"}]'
        with self.assertRaisesRegex(ValueError, "evidence run ID"):
            verify_result(rows, {"warehouse": None}, None, None, sdk_name="iphoneos", run_id="current")
