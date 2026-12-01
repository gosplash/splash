"""Check archive identity and replay ledger integrity for the aggregate cohort."""

import hashlib
from pathlib import Path
import tempfile
import unittest
from zipfile import ZipFile

import aggregate_shadow_bundle as bundle


class AggregateShadowBundleTest(unittest.TestCase):
    def test_archive_requires_an_independent_digest(self):
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "evidence.zip"
            archive.write_bytes(b"fixture contents")
            with self.assertRaisesRegex(ValueError, "archive digest"):
                bundle.read_archive(archive, "0" * 64)

    def test_archive_requires_exact_member_inventory(self):
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "evidence.zip"
            with ZipFile(archive, "w") as output:
                for name in bundle.MEMBERS:
                    output.writestr(name, b"{}")
                output.writestr("extra.json", b"{}")
            digest = hashlib.sha256(archive.read_bytes()).hexdigest()
            with self.assertRaisesRegex(ValueError, "archive inventory"):
                bundle.read_archive(archive, digest)

    def test_self_consistent_fallback_does_not_replace_expected_eligibility(self):
        files = {"main.splash": "main", "values.splash": "values"}
        frozen = {"executableSha256": "runtime", "closedArtifactSha256": "artifact"}
        baseline = {"filesSha256": files, "outputBytes": 11, "executionInputs": {"vm-artifact": frozen}}
        identity = {"sourceId": "source", "analysisId": "analysis"}
        candidate = {**baseline, "control": "outside-capture", "sourceSelection": "unaffected",
                     "baseIdentity": identity, "candidateIdentity": identity}
        self.assertEqual(bundle.verify_eligibility(baseline, candidate, "vm-artifact")["decision"], "eligible")
        changed = {**frozen, "closedArtifactSha256": "changed"}
        candidate["executionInputs"] = {"vm-artifact": changed}
        with self.assertRaisesRegex(ValueError, "expected eligibility"):
            bundle.verify_eligibility(baseline, candidate, "vm-artifact")

    def test_dormant_control_requires_completed_widening_evidence(self):
        identity = {"sourceId": "splash-source-v1:sha256:" + "a" * 64,
                    "analysisId": "splash-analysis-v1:sha256:" + "b" * 64}
        capture = {"identity": identity, "verdict": "verified"}
        side = {"status": "matched", "membership": "widened", "complete": False}
        root = {"declaration": bundle.shadow.ROOT, "base": side, "candidate": side}
        impact = {"schemaVersion": 1, "base": capture, "candidate": capture,
                  "result": {"coverage": {"complete": False}, "root": root}}
        control = {"control": "dormant-helper", "baseIdentity": identity, "candidateIdentity": identity,
                   "impactExitCode": 0, "impactDiagnostic": None, "sourceSelection": "unavailable"}
        bundle.verify_impact(impact, control)
        for invalid_impact, invalid_control in (
            ({"base": {}, "candidate": {}}, control),
            ({**impact, "base": {"verdict": "verified", "identity": {}}}, control),
            ({**impact, "result": {"coverage": {"complete": False}}}, control),
            ({**impact, "result": {"coverage": {"complete": False},
                                   "root": {**root, "base": {**side, "membership": "not_affected"}}}}, control),
            (impact, {**control, "impactExitCode": 1}),
            (impact, {**control, "impactDiagnostic": "impact run failed"}),
        ):
            with self.subTest(impact=invalid_impact, control=invalid_control):
                with self.assertRaisesRegex(ValueError, "impact|widening"):
                    bundle.verify_impact(invalid_impact, invalid_control)

    def test_observation_matches_frozen_inputs_and_output(self):
        frozen = {"executableSha256": "a" * 64, "closedArtifactSha256": "b" * 64}
        output = b"ready\n1\n42\n"
        observation = {
            "execution": {**frozen, "exitCode": 0, "stdoutSha256": hashlib.sha256(output).hexdigest()},
            "status": "passed", "stdout": output.decode(), "stderr": "",
        }
        bundle.verify_observation(observation, frozen, "vm-artifact", output, None)
        timed_out = {**observation, "execution": {**observation["execution"], "timedOut": True}}
        with self.assertRaisesRegex(ValueError, "timed-out"):
            bundle.verify_observation(timed_out, frozen, "vm-artifact", output, None)
        with self.assertRaisesRegex(ValueError, "frozen execution inputs"):
            bundle.verify_observation(observation, {**frozen, "closedArtifactSha256": "c" * 64},
                                      "vm-artifact", output, None)
        with self.assertRaisesRegex(ValueError, "stdout digest"):
            bundle.verify_observation({**observation, "stdout": "41\n"}, frozen, "vm-artifact", output, None)


if __name__ == "__main__":
    unittest.main()
