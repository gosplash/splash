"""Regression tests for independent closed-VM replay evidence."""

import base64
from pathlib import Path
import tempfile
import unittest

from closed_vm_evidence import check_replay_output, digest, output_inside_checkout


class ClosedVMEvidenceLauncherTest(unittest.TestCase):
    def test_passing_output_must_match_the_literal_oracle(self):
        captured = {"bytecodeDigest": "prepared-bytecode"}
        observed = {
            "status": "passed", "bytecodeDigest": "prepared-bytecode",
            "outputBase64": base64.b64encode(b"41\n").decode(), "outputDigest": digest(b"41\n"),
        }
        with self.assertRaisesRegex(ValueError, "literal oracle"):
            check_replay_output("outside-source-change", "candidate", captured, observed)
        observed.update(outputBase64=base64.b64encode(b"42\n").decode(), outputDigest=digest(b"42\n"))
        check_replay_output("outside-source-change", "candidate", captured, observed)

    def test_checkout_containment_uses_directory_identity(self):
        with tempfile.TemporaryDirectory() as tmp:
            parent = Path(tmp)
            checkout = parent / "FixtureCheckout"
            checkout.mkdir()
            self.assertTrue(output_inside_checkout(checkout / "details", checkout))
            self.assertFalse(output_inside_checkout(parent / "elsewhere", checkout))
            alias = parent / "fixturecheckout"
            if alias.exists() and alias.samefile(checkout):
                self.assertTrue(output_inside_checkout(alias / "details", checkout))
