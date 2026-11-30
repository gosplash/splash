"""Contracts for the opt-in typed Warehouse shadow report."""

import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from public_test_attribution import ROOT, canonical_identity, compiler_report, digest
from public_typed_warehouse_calibration import run_calibration
from public_typed_warehouse_shadow import replay_typed, run_sidecar, run_typed_command, typed_lane


class TypedWarehouseShadowTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        scratch = tempfile.TemporaryDirectory()
        cls.addClassCleanup(scratch.cleanup)
        cls.compiler = Path(scratch.name) / "splash"
        subprocess.run(["go", "build", "-o", cls.compiler, "./cmd/splash"], cwd=ROOT, check=True, timeout=120)

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name).resolve()
        self.checkout = self.root / "checkout"
        self.checkout.mkdir()

    def git(self, *args):
        return subprocess.check_output([
            "git", "-c", "user.name=Shadow fixture", "-c", "user.email=fixture@example.test", *args,
        ], cwd=self.checkout, text=True).strip()

    def commit(self):
        self.git("add", "--all")
        self.git("commit", "-qm", "shadow fixture")
        return self.git("rev-parse", "HEAD")

    def seed_checkout(self, test_name, *, legacy_layout=False):
        commit_wrapper = "examples/warehouse-governed/embedding/warehouse_commit.go"
        files = [
            "go.mod", "cmd/splash/main.go", "internal/vm/reservation_durable.go", "vm/closed.go", commit_wrapper,
            "examples/authority-review/test_protected_warehouse_admission_input.py",
            "examples/warehouse-durable-reservation/reservation_store.py",
            *(f"examples/warehouse-governed/{name}" for name in (
                "commit_order.splash", "fulfillment.splash", "planning.splash", "catalog.splash", "read.splash",
            )),
        ]
        for name in files:
            relative = "vm/warehouse_commit.go" if legacy_layout and name == commit_wrapper else name
            target = self.checkout / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / name, target)
        tests = self.checkout / "examples/warehouse-durable-reservation/test_worker_integration.py"
        tests.write_text(
            "import unittest\n"
            f"class TypedDurableWorkerTests(unittest.TestCase):\n    def {test_name}(self): pass\n"
            "class LegacyWorkerTests(unittest.TestCase):\n    def test_legacy(self): self.fail('legacy ran')\n",
            encoding="utf-8",
        )
        self.git("init", "-q")
        return self.commit()

    def test_exact_typed_capture_keeps_promotion_tree_separate(self):
        lane = typed_lane(ROOT, self.compiler, self.root / "staged")
        capture, = lane["sourceCaptures"]
        rc, checked = compiler_report(self.compiler, ROOT / "examples/warehouse-governed",
                                      ["check", "commit_order.splash", "--json"])
        self.assertEqual(rc, 0)
        self.assertEqual(capture["identity"], canonical_identity(checked))
        self.assertEqual(capture["root"]["declaration"], {
            "path": "commit_order.splash", "module": "governed_order", "name": "commit_order",
        })
        self.assertEqual(capture["root"]["invocationKind"], "tool")
        self.assertEqual(capture["root"]["invocationKindEvidence"], "declared_recipe")
        self.assertEqual({item["path"] for item in capture["stagedInputs"]},
                         {"commit_order.splash", "fulfillment.splash", "planning.splash", "catalog.splash"})
        inputs = {item["path"]: item["role"] for item in lane["inputs"]}
        self.assertEqual(inputs["examples/warehouse-governed/read.splash"], "promotion_fixture_source")
        self.assertEqual(inputs["examples/warehouse-durable-reservation/reservation_store.py"], "sqlite_adapter")
        self.assertEqual(inputs["examples/warehouse-governed/embedding/warehouse_commit.go"],
                         "declared_runtime_and_binding_source")
        self.assertEqual(inputs["examples/warehouse-governed/internal/warehouse/promoted_order.go"],
                         "declared_runtime_and_binding_source")
        self.assertNotIn("vm/warehouse_commit.go", inputs)
        self.assertEqual(lane["compilerRole"], "inspection_only")
        self.assertEqual(lane["dependencies"]["completeness"], "unknown")
        self.assertIn("sqlite_transaction_state_and_worker_scheduling", lane["dependencies"]["unknowns"])
        self.assertTrue(all(item["status"] == "declared" for item in lane["generatedArtifacts"]))

    def test_report_only_attributes_lineage_without_touching_checkout(self):
        baseline = self.seed_checkout("test_typed")
        outside = self.checkout / "examples/warehouse-governed/read.splash"
        with outside.open("a", encoding="utf-8") as stream:
            stream.write("\n// Changes the synthetic Git tree, outside the typed closure.\n")
        candidate = self.commit()
        output = self.root / "evidence"
        proposal, replay = run_sidecar(self.checkout, baseline, candidate, self.compiler, output)
        self.assertIsNone(replay)
        self.assertEqual(list(output.iterdir()), [output / "proposal.json"])
        self.assertEqual(json.loads((output / "proposal.json").read_bytes()), proposal)
        comparison = proposal["comparison"]
        self.assertEqual(comparison["captures"][0]["status"], "unchanged")
        self.assertEqual([item["kind"] for item in comparison["reasons"]], ["declared_input_changed"])
        self.assertEqual(comparison["reasons"][0]["path"], "examples/warehouse-governed/read.splash")
        self.assertIn("open_world_dependencies", comparison["gaps"])
        self.assertTrue(proposal["requiresFullSuite"])
        self.assertEqual(proposal["evidenceReuse"], "unsupported")
        self.assertEqual(self.git("status", "--porcelain"), "")
        self.assertEqual(self.git("rev-parse", "HEAD"), candidate)
        self.assertFalse(any(path.name == "__pycache__" for path in self.checkout.rglob("*")))

    def test_replay_runs_full_typed_command_even_without_attributed_changes(self):
        commit = self.seed_checkout("test_typed", legacy_layout=True)
        output = self.root / "replay"
        proposal, replay = run_sidecar(self.checkout, commit, commit, self.compiler, output, replay=True)
        self.assertEqual(proposal["comparison"]["reasons"], [])
        inputs = {item["path"]: item["status"] for item in proposal["attribution"]["base"]["inputs"]}
        self.assertEqual(inputs["vm/warehouse_commit.go"], "available")
        self.assertNotIn("examples/warehouse-governed/embedding/warehouse_commit.go", inputs)
        self.assertEqual(replay["status"], "passed")
        self.assertEqual(replay["step"]["exitCode"], 0)
        self.assertIn("test_typed", (output / "typed-worker.stderr").read_text(encoding="utf-8"))
        self.assertNotIn("test_legacy", (output / "typed-worker.stderr").read_text(encoding="utf-8"))
        self.assertEqual(self.git("status", "--porcelain"), "")

    def test_reached_source_edit_uses_exact_typed_root_evidence(self):
        baseline = self.seed_checkout("test_typed")
        source = self.checkout / "examples/warehouse-governed/fulfillment.splash"
        before = source.read_text(encoding="utf-8")
        self.assertEqual(before.count('println("quote")'), 1)
        source.write_text(before.replace('println("quote")', 'println("reviewed_quote")'), encoding="utf-8")
        candidate = self.commit()
        proposal, _ = run_sidecar(self.checkout, baseline, candidate, self.compiler, self.root / "root-impact")
        comparison = proposal["comparison"]
        self.assertEqual(comparison["captures"][0]["status"], "compared")
        reason, = comparison["reasons"]
        self.assertEqual(reason["kind"], "checked_root_affected")
        self.assertEqual(reason["root"], {
            "path": "commit_order.splash", "module": "governed_order", "name": "commit_order", "kind": "function",
        })
        self.assertEqual(reason["witnesses"], [
            {"capture": "base", "kind": "call_dependency"},
            {"capture": "candidate", "kind": "call_dependency"},
        ])
        self.assertIn("open_world_dependencies", comparison["gaps"])

    def test_empty_unittest_selection_is_ungraded(self):
        commit = self.seed_checkout("helper")
        _, replay = run_sidecar(self.checkout, commit, commit, self.compiler, self.root / "empty", replay=True)
        self.assertIn(replay["step"]["exitCode"], (0, 5))
        self.assertEqual(replay["status"], "infrastructure_ungraded")

    def test_python_314_empty_exit_is_ungraded(self):
        step = {"fault": None, "exitCode": 5}
        diagnostics = "\nRan 0 tests in 0.000s\n\nNO TESTS RAN\n"
        recipe = {"argv": ["python3"], "directory": ".", "environmentOverrides": {}}
        with patch("public_typed_warehouse_shadow.run_command", return_value=(step, diagnostics)):
            replay = replay_typed(recipe, self.checkout, self.root)
        self.assertEqual(replay["status"], "infrastructure_ungraded")

    def test_calibration_baseline_failure_keeps_the_frozen_cohort(self):
        self.seed_checkout("helper")
        lineage = self.checkout / "examples/warehouse-governed/read.splash"
        worker = self.checkout / "examples/warehouse-governed/testdata/durable-worker/typed_order.go"
        quote = self.checkout / "examples/warehouse-governed/fulfillment.splash"
        quote_edit = quote.read_bytes().replace(b"println(plan.quote.total)", b"println(plan.quote.total + 1)")
        worker.parent.mkdir(parents=True)
        worker.write_bytes(b"package main\n\nconst presentedReceipt = 1\n")
        baseline = self.commit()
        fixtures = [{"name": "baseline", "edit": None, "expectedWitness": None}]
        for name, path, role, after in (
            ("promotion-lineage", lineage, "promotion_fixture_source", lineage.read_bytes() + b"\n// lineage\n"),
            ("receipt-presentation", worker, "worker_source", b"package main\n\nconst presentedReceipt = 101\n"),
            ("source-quote", quote, "candidate_source", quote_edit),
        ):
            before = path.read_bytes()
            fixtures.append({
                "name": name, "expectedInputRole": role, "expectedWitness": None,
                "edit": {"path": path.relative_to(self.checkout).as_posix(), "find": before.decode(),
                         "replace": after.decode(), "beforeDigest": digest(before), "afterDigest": digest(after)},
            })
        manifest = self.root / "calibration-fixtures.json"
        manifest.write_text(json.dumps({"schemaVersion": 1, "baselineCommit": baseline, "fixtures": fixtures}),
                            encoding="utf-8")
        output = self.root / "calibration"

        def empty_selection(recipe, candidate, directory, name):
            self.assertEqual(name, "baseline")
            proposal = json.loads((directory / "proposals.json").read_bytes())
            self.assertEqual(len(proposal["fixtures"]), 4)
            self.assertEqual(proposal["protocol"]["baselineCommit"], baseline)
            self.assertEqual(proposal["protocol"]["fixtureManifestDigest"], digest(manifest.read_bytes()))
            return run_typed_command(recipe, candidate, directory, name)

        with patch("public_typed_warehouse_calibration.run_typed_command", side_effect=empty_selection):
            result = run_calibration(self.checkout, self.compiler, output, manifest_path=manifest)
        scores = result["measurements"]
        self.assertEqual(scores["failureRecall"]["availability"], "baseline_failed")
        self.assertIsNone(scores["failureRecall"]["value"])
        self.assertEqual(scores["rawSelection"], {"numerator": 3, "denominator": 4, "fraction": 3 / 4})
        self.assertEqual(scores["effectiveRun"], {"numerator": 1, "denominator": 4, "fraction": 1 / 4})
        self.assertEqual(scores["fallback"], {"numerator": 4, "denominator": 4})
        self.assertEqual(scores["notRun"], 3)
        self.assertEqual(scores["nativeGradeStarts"], 0)
        self.assertEqual([row["classification"] for row in result["outcomes"]],
                         ["infrastructure_ungraded", "not_run", "not_run", "not_run"])

    def test_output_refuses_existing_paths_and_checkout_paths(self):
        for output in (self.checkout / "cannot-write", self.root):
            with self.subTest(output=output), self.assertRaisesRegex(ValueError, "new evidence directory outside"):
                run_sidecar(self.checkout, "", "", self.compiler, output)
        self.assertEqual(list(self.checkout.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
