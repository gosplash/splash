"""Check archive identity and replay ledger integrity for the aggregate cohort."""

from copy import deepcopy
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from zipfile import ZipFile

import aggregate_shadow_applicability as review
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

    def test_completed_and_prepared_archive_inventories_are_distinct(self):
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "prepared.zip"
            members = (bundle.MEMBERS - {"report.json"}) | {"preparation.json"}
            with ZipFile(archive, "w") as output:
                for name in members:
                    output.writestr(name, b"{}")
            digest = hashlib.sha256(archive.read_bytes()).hexdigest()
            self.assertEqual(set(bundle.read_archive(archive, digest, prepare_only=True)), members)
            with self.assertRaisesRegex(ValueError, "archive inventory"):
                bundle.read_archive(archive, digest)

    def test_preparation_never_promotes_a_runtime_observation(self):
        proposal = {"controls": []}
        raw = json.dumps(proposal).encode()
        receipt = bundle.shadow.preparation_ledger(proposal, bundle.digest(raw))
        with patch.object(bundle, "verify_proposal", return_value=(proposal, {})):
            files = {"proposal.json": raw, "preparation.json": json.dumps(receipt).encode()}
            self.assertEqual(bundle.verify_preparation(files, "compiler")[1]["replayStatus"], "not_run")
            for change in ({"replayStatus": "passed"}, {"requiresFullReplay": False}, {"observations": []}):
                files["preparation.json"] = json.dumps({**receipt, **change}).encode()
                with self.assertRaisesRegex(ValueError, "preparation receipt"):
                    bundle.verify_preparation(files, "compiler")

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


class AggregateApplicabilityTest(unittest.TestCase):
    def setUp(self):
        self.pin = {"revision": "a" * 40, "tree": "b" * 40, "archiveSha256": "c" * 64,
                    "runId": 31, "attempt": 1}
        self.attestation = {
            "subject": [{"name": review.ARCHIVE, "digest": {"sha256": self.pin["archiveSha256"]}}],
            "predicateType": review.PROVENANCE,
            "predicate": {
                "buildDefinition": {"internalParameters": {"github": {
                    "event_name": "push", "repository_id": str(review.REPOSITORY_ID),
                    "runner_environment": "github-hosted"}}},
                "runDetails": {"metadata": {"invocationId": review.invocation(self.pin)}},
            },
        }
        self.run = {
            "id": 31, "run_number": 12, "run_attempt": 1, "workflow_id": review.WORKFLOW_ID,
            "repository": {"id": review.REPOSITORY_ID}, "head_repository": {"id": review.REPOSITORY_ID},
            "path": review.WORKFLOW, "head_sha": self.pin["revision"], "head_branch": "master",
            "status": "completed", "conclusion": "success", "event": "push",
            "created_at": "2026-11-30T00:00:00Z", "run_started_at": "2026-11-30T00:00:00Z",
            "updated_at": "2026-11-30T00:01:00Z",
        }

    def test_require_attestation_for_exact_invocation_and_subject(self):
        certificate = {
            "runInvocationURI": review.invocation(self.pin), "buildTrigger": "push",
            "sourceRepositoryIdentifier": str(review.REPOSITORY_ID), "runnerEnvironment": "github-hosted",
        }

        def verified(statement, identity=certificate):
            return {"verificationResult": {"statement": statement, "signature": {"certificate": identity}}}

        review.check_attestation([verified(self.attestation)], self.pin)
        for field in certificate:
            wrong = {**certificate, field: "unexpected"}
            with self.subTest(field=field), self.assertRaisesRegex(ValueError, "attestation"):
                review.check_attestation([verified(self.attestation, wrong)], self.pin)
        for mutate in (
            lambda statement: statement["predicate"]["runDetails"]["metadata"].update(invocationId="somewhere-else"),
            lambda statement: statement["subject"][0]["digest"].update(sha256="d" * 64),
            lambda statement: statement["predicate"]["buildDefinition"]["internalParameters"]["github"].update(
                event_name="pull_request"),
        ):
            wrong = deepcopy(self.attestation)
            mutate(wrong)
            with self.assertRaisesRegex(ValueError, "attestation"):
                review.check_attestation([verified(wrong)], self.pin)

    def test_successful_dispatch_and_strict_order(self):
        before = review.check_run(self.run, self.pin)
        after_pin = {**self.pin, "runId": 32, "revision": "d" * 40}
        successor = {**self.run, "id": 32, "run_number": 13, "head_sha": after_pin["revision"],
                     "created_at": self.run["updated_at"], "run_started_at": self.run["updated_at"],
                     "updated_at": "2026-11-30T00:02:00Z"}
        with self.assertRaisesRegex(ValueError, "order"):
            review.check_order(before, review.check_run(successor, after_pin))
        successor.update(created_at="2026-11-30T00:01:01Z", run_started_at="2026-11-30T00:01:01Z")
        review.check_order(before, review.check_run(successor, after_pin))
        with self.assertRaisesRegex(ValueError, "run"):
            review.check_run({**self.run, "conclusion": "failure"}, self.pin)

    def test_preparation_requires_its_own_workflow_event_and_exact_source_ref(self):
        pin = {**self.pin, "sourceRef": "refs/heads/control", "runId": 32, "revision": "d" * 40}
        preparation = {**self.run, "id": 32, "event": "workflow_dispatch", "workflow_id": 23, "run_number": 1,
                       "head_sha": pin["revision"], "head_branch": "control", "path": review.PREPARATION_WORKFLOW,
                       "created_at": "2026-11-30T00:02:00Z", "run_started_at": "2026-11-30T00:02:00Z",
                       "updated_at": "2026-11-30T00:03:00Z"}
        before = review.check_run(self.run, self.pin)
        after = review.check_run(preparation, pin, prepare_only=True, workflow_id=23)
        review.check_order(before, after, same_workflow=False)
        with self.assertRaisesRegex(ValueError, "order"):
            review.check_order(before, after)
        for wrong in ({"path": review.WORKFLOW}, {"head_branch": "other"}, {"event": "push"}):
            with self.assertRaisesRegex(ValueError, "dispatch"):
                review.check_run({**preparation, **wrong}, pin, prepare_only=True, workflow_id=23)

    def test_matching_absent_environment_requires_fresh_replay(self):
        control = {
            "control": "outside-capture", "baseIdentity": {}, "candidateIdentity": {},
            "filesSha256": {}, "outputBytes": 11,
            "executionInputs": {"vm-source": {"executableSha256": "runner"}},
        }
        proposal = {"oracleSha256": "literal", "controls": [control]}
        row = {"control": "outside-capture", "lane": "vm-source", "candidateStatus": "passed",
               "eligibility": {"decision": "eligible", "reasons": ["matching_measured_inputs"]}}
        report = {"rows": [row]}
        platform = {"system": "linux", "machine": "x86_64", "runnerImage": "ubuntu26", "runnerImageVersion": "1.2.3"}
        manifest = {"platform": platform, "goVersion": "go version go1.26.2 linux/amd64", "pythonVersion": "3.14.4"}
        complete = (manifest, proposal, report)
        self.assertEqual(review.compare(complete, complete, True)[0]["status"], "applicable")
        prepared = (manifest, proposal, {"mode": "prepare_only", "replayStatus": "not_run"})
        control["eligibility"] = {"vm-source": row["eligibility"]}
        result = review.compare(complete, prepared, True, current_preparation=True)[0]
        self.assertEqual(result["status"], "applicable")
        self.assertEqual(result["currentObservation"], "not_run")
        for incomplete in ({}, {**manifest, "goVersion": None}, {**manifest, "platform": {"system": "linux"}}):
            evidence = (incomplete, proposal, report)
            with self.subTest(manifest=incomplete):
                result = review.compare(evidence, evidence, True)[0]
                self.assertEqual(result["status"], "fresh_replay_required")
                self.assertIn("runner_environment_unavailable", result["reasons"])

    def test_compare_only_admits_matching_literal_and_measured_inputs(self):
        control = {
            "control": "outside-capture", "baseIdentity": {"sourceId": "base", "analysisId": "base"},
            "candidateIdentity": {"sourceId": "candidate", "analysisId": "candidate"},
            "filesSha256": {"main.splash": "main"}, "outputBytes": 11,
            "executionInputs": {"vm-artifact": {"executableSha256": "runner", "closedArtifactSha256": "bytecode"}},
        }
        row = {"control": "outside-capture", "lane": "vm-artifact", "candidateStatus": "passed",
               "eligibility": {"decision": "eligible", "reasons": ["matching_measured_inputs"]}}
        self.assertEqual(review.applicability(control, control, row, row, []),
                         ("applicable", ["matching_inputs_and_prior_literal_pass"]))
        self.assertEqual(review.applicability(control, control, row, row, ["harness_changed"])[0],
                         "fresh_replay_required")
        self.assertEqual(
            review.applicability(control, control, {**row, "candidateStatus": "failed"}, row, [])[1],
            ["prior_literal_not_passed"],
        )
        altered = deepcopy(control)
        altered["executionInputs"]["vm-artifact"]["closedArtifactSha256"] = "different"
        self.assertEqual(review.applicability(control, altered, row, row, [])[1], ["execution_inputs_changed"])
        fallback = {**row, "eligibility": {"decision": "fallback", "reasons": ["output_budget_changed"]}}
        self.assertEqual(review.applicability(control, control, row, fallback, [])[1], ["output_budget_changed"])


if __name__ == "__main__":
    unittest.main()
