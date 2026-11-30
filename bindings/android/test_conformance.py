"""Test ADB command and result handling without an emulator."""

from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from conformance import AndroidEmulator, build_probe, check_target


ANDROID_ELF = (
    "Machine: AArch64\n"
    "[Requesting program interpreter: /system/bin/linker64]\n"
    "(NEEDED) Shared library: [libsplash_vm.so]\n"
)


class EmulatorTest(unittest.TestCase):
    def setUp(self):
        self.device = AndroidEmulator(Path("/abs/adb"), "emulator-5570", Path("/tmp/stage"))

    def test_device_identity_and_shell_v2(self):
        def result(output):
            return subprocess.CompletedProcess([], 0, output, b"")

        with patch.object(self.device, "run", side_effect=[
            result(b"shell_v2\nstat_v2\n"),
            result(b"1\n"), result(b"36\n"), result(b"aarch64\n"),
        ]):
            self.assertEqual(self.device.require_supported(), 36)

        for replies, message in (
            ([b"stat_v2\n"], "shell_v2"),
            ([b"shell_v2\n", b"0\n", b"0\n"], "Android emulator"),
            ([b"shell_v2\n", b"1\n", b"23\n"], "API 24"),
            ([b"shell_v2\n", b"1\n", b"36\n", b"x86_64\n"], "arm64"),
        ):
            with self.subTest(replies=replies):
                with patch.object(self.device, "run", side_effect=[result(r) for r in replies]):
                    with self.assertRaisesRegex(ValueError, message):
                        self.device.require_supported()

    def test_remote_output_and_status_are_preserved(self):
        self.device.directory = "/data/local/tmp/splash-android.Abc123"
        response = subprocess.CompletedProcess([], 1, b"partial\n", b"SPLASH_VM_OUTPUT_LIMIT")
        with patch("conformance.oracle.execute", return_value=response) as execute:
            script = self.device.program_command("consumer", ["--max-output-bytes", "18; printf unsafe", "artifact.spb"])
            result = self.device.shell_command(script)
        self.assertIs(response, result)
        command = execute.call_args.args[0]
        self.assertEqual(command[:-1], [Path("/abs/adb"), "-s", "emulator-5570", "shell", "-T", "-n"])
        self.assertIn("PATH=''", command[-1])
        self.assertIn("LD_LIBRARY_PATH=/data/local/tmp/splash-android.Abc123", command[-1])
        self.assertIn("'18; printf unsafe'", command[-1])

    def test_silent_transport_drop_cannot_grade_lifecycle_as_success(self):
        for reply, expected in ((b"", False), (b"splash-conformance-complete\n", True)):
            with self.subTest(reply=reply):
                with patch.object(self.device, "run", return_value=subprocess.CompletedProcess([], 0, reply, b"")):
                    if expected:
                        self.device.confirm("probe", "lifecycle")
                    else:
                        with self.assertRaisesRegex(ValueError, "completion receipt"):
                            self.device.confirm("probe", "lifecycle")

    def test_embedded_receipt_verifies_exit_and_preserves_output(self):
        for status, output, expected in (
            (0, b"quote\nsplash-conformance-complete\n", b"quote\n"),
            (1, b"partial\n", b"partial\n"),
        ):
            with self.subTest(status=status):
                with patch.object(self.device, "run", return_value=subprocess.CompletedProcess([], status, output, b"")):
                    result = self.device.completed("probe", "embedded")
                    self.assertEqual((result.returncode, result.stdout), (status, expected))
        reply = subprocess.CompletedProcess([], 0, b"quote\n", b"transport diagnostic")
        with patch.object(self.device, "run", return_value=reply):
            with self.assertRaisesRegex(ValueError, "completion receipt.*transport diagnostic"):
                self.device.completed("probe", "embedded")

    def test_adb_reports_successful_upload_progress_on_stderr(self):
        self.device.directory = "/data/local/tmp/splash-android.Abcd1234"
        with patch.object(self.device, "run", return_value=subprocess.CompletedProcess([], 0, b"", b"1 file pushed")):
            self.device.upload(Path("/tmp/source"), "current.spb")
        with patch.object(self.device, "run", return_value=subprocess.CompletedProcess([], 1, b"", b"offline")):
            with self.assertRaisesRegex(ValueError, "offline"):
                self.device.upload(Path("/tmp/source"), "current.spb")

    def test_old_bionic_removes_only_its_known_executable_advisory(self):
        self.device.directory = "/data/local/tmp/splash-android.Abcd1234"
        warning = (
            b"WARNING: linker: /data/local/tmp/splash-android.Abcd1234/consumer: "
            b"unsupported flags DT_FLAGS_1=0x8000001\n"
        )
        actual = b"SPLASH_VM_OUTPUT_LIMIT\n"
        for api, diagnostic, expected in (
            (24, warning + actual, actual),
            (25, warning + warning + actual, warning + actual),
            (24, warning.replace(b"consumer", b"lifecycle") + actual,
             warning.replace(b"consumer", b"lifecycle") + actual),
            (36, warning + actual, warning + actual),
        ):
            with self.subTest(api=api, diagnostic=diagnostic):
                self.device.api = api
                reply = subprocess.CompletedProcess([], 1, b"partial\n", diagnostic)
                with patch.object(self.device, "completed", return_value=reply):
                    result = self.device.run_program("consumer", ["current.spb"], "embedded")
                self.assertEqual((result.returncode, result.stdout, result.stderr), (1, b"partial\n", expected))

    def test_remote_directory_must_match_expected_root(self):
        for path in (b"/data/local/tmp\n", b"/data/local/tmp/splash-android.abc/../x\n"):
            with self.subTest(path=path):
                with patch.object(self.device, "shell", return_value=subprocess.CompletedProcess([], 0, path, b"")):
                    with self.assertRaisesRegex(ValueError, "temporary directory"):
                        with self.device:
                            self.fail("must reject unexpected directory")
        self.assertIsNone(self.device.directory)


class TargetTest(unittest.TestCase):
    def test_loader_dependency_and_architecture(self):
        check_target(ANDROID_ELF)
        lines = ANDROID_ELF.splitlines(keepends=True)
        for line in lines:
            with self.assertRaisesRegex(ValueError, "Android arm64"):
                check_target(ANDROID_ELF.replace(line, ""))

    def test_ndk_aliases_keep_their_names_with_spaces_in_parent_path(self):
        with tempfile.TemporaryDirectory(prefix="android ndk ") as temporary:
            stage = Path(temporary)
            target = stage / "llvm-tool"
            target.touch(mode=0o700)
            cc = stage / "aarch64-linux-android24-clang"
            readelf = stage / "llvm-readelf"
            cc.symlink_to(target)
            readelf.symlink_to(target)
            result = subprocess.CompletedProcess([], 0, ANDROID_ELF.encode("ascii"), b"")
            with patch("conformance.oracle.execute", return_value=result) as execute:
                build_probe(stage, stage)
            go, first_link, first_inspect, *_ = execute.call_args_list
            self.assertEqual(go.kwargs["env"]["CC"], cc.name)
            self.assertEqual(go.kwargs["env"]["PATH"].split(":")[0], str(stage))
            self.assertEqual(first_link.args[0][0], cc)
            self.assertEqual(first_inspect.args[0][0], readelf)


if __name__ == "__main__":
    unittest.main()
