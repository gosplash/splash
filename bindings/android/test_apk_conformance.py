"""Host regressions for receipts from the instrumented Android APK."""

import base64
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, call, patch

from apk_conformance import AndroidAPK, decode_receipt, run_arguments


NONCE = "a" * 32


def receipt(exit_code=0, output=b"output\x00", error=b"", nonce=NONCE, instrumentation=-1):
    stdout = b"INSTRUMENTATION_RESULT: splash_result=" + b":".join((
        nonce.encode("ascii"), str(exit_code).encode("ascii"),
        base64.b64encode(output), base64.b64encode(error),
    )) + f"\nINSTRUMENTATION_CODE: {instrumentation}\n".encode("ascii")
    return subprocess.CompletedProcess(["am", "instrument"], 0, stdout, b"")


class ReceiptTest(unittest.TestCase):
    def test_exact_streams_and_vm_status(self):
        result = decode_receipt(receipt(1, b"partial\x00", b"VM fault\n"), NONCE)
        self.assertEqual((result.returncode, result.stdout, result.stderr), (1, b"partial\x00", b"VM fault\n"))

    def test_instrumentation_failure_cannot_become_a_vm_fault(self):
        for result in (receipt(1, instrumentation=0), receipt(1, nonce="b" * 32), receipt(7)):
            with self.subTest(result=result):
                with self.assertRaisesRegex(ValueError, "instrumentation"):
                    decode_receipt(result, NONCE)

    def test_bad_base64_and_duplicate_receipts_fail(self):
        for stdout in (
            receipt().stdout.replace(b"b3V0cHV0AA==", b"invalid!"),
            receipt().stdout + receipt().stdout,
        ):
            with self.subTest(stdout=stdout):
                result = subprocess.CompletedProcess([], 0, stdout, b"")
                with self.assertRaisesRegex(ValueError, "instrumentation"):
                    decode_receipt(result, NONCE)

    def test_transport_failure_cannot_return_receipt(self):
        result = receipt()
        result.returncode = 1
        with self.assertRaisesRegex(ValueError, "instrumentation"):
            decode_receipt(result, NONCE)


class RunArgumentsTest(unittest.TestCase):
    def test_exact_limits_and_cancellation_mapping(self):
        self.assertEqual(
            run_arguments(["--pre-canceled", "--max-instructions", "18446744073709551615",
                           "--max-output-bytes", "9223372036854775807", "--max-frames", "0"]),
            ["-e", "canceled", "true", "-e", "instructions", "18446744073709551615",
             "-e", "output_bytes", "9223372036854775807", "-e", "frames", "0"],
        )

    def test_malformed_limits_fail_closed(self):
        for arguments in (["--unknown", "3"], ["--max-instructions"], ["--max-output-bytes", "-1"],
                          ["--max-aggregate-slots", "18446744073709551616"],
                          ["--max-output-bytes", "9223372036854775808"]):
            with self.subTest(arguments=arguments):
                with self.assertRaises(ValueError):
                    run_arguments(arguments)


class PackageTest(unittest.TestCase):
    def setUp(self):
        self.device = Mock()
        self.app = AndroidAPK(self.device, "dev.gosplash.probe.pnew")
        self.apk = Path("/tmp/dev.gosplash.probe.pnew.apk")
        self.absent = subprocess.CompletedProcess([], 0, b"", b"")
        self.present = subprocess.CompletedProcess([], 0, b"package:dev.gosplash.probe.pnew\n", b"")

    def test_existing_package_refuses_without_mutation(self):
        self.device.completed.return_value = self.present
        with self.assertRaisesRegex(ValueError, "already installed"):
            with self.app.installed(self.apk):
                self.fail("existing app should remain untouched")
        self.device.run.assert_not_called()

    def test_install_timeout_after_commit_removes_the_owned_package(self):
        self.device.completed.side_effect = [self.absent, self.present, self.absent]
        self.device.run.side_effect = [
            subprocess.TimeoutExpired("install", 45),
            subprocess.CompletedProcess([], 0, b"Success\n", b""),
        ]
        with self.assertRaises(subprocess.TimeoutExpired):
            with self.app.installed(self.apk):
                self.fail("timed-out installation cannot proceed to grading")
        self.assertEqual(self.device.run.call_args_list, [
            call("install", "--streaming", "--user", "0", self.apk),
            call("uninstall", "--user", "0", self.app.package),
        ])

    def test_cleanup_failure_retains_the_primary_diagnostic(self):
        self.device.completed.side_effect = [self.absent, self.present]
        self.device.run.side_effect = [
            subprocess.CompletedProcess([], 0, b"Success\n", b""),
            subprocess.CompletedProcess([], 1, b"", b"disconnect"),
        ]
        with self.assertRaisesRegex(ValueError, "original mismatch.*cleanup.*disconnect"):
            with self.app.installed(self.apk):
                raise ValueError("original mismatch")

    def test_stage_requires_exact_app_private_readback(self):
        with tempfile.TemporaryDirectory() as temporary:
            artifact = Path(temporary) / "fixture.spb"
            artifact.write_bytes(b"closed bytecode")
            reply = subprocess.CompletedProcess([], 0, b"closed", b"")
            with patch("apk_conformance.subprocess.run", return_value=reply) as run:
                with self.assertRaisesRegex(ValueError, "fixture differs from host transfer"):
                    self.app.stage_fixture(artifact, "current.spb")
            self.assertEqual(run.call_args.kwargs["input"], b"closed bytecode")


if __name__ == "__main__":
    unittest.main()
