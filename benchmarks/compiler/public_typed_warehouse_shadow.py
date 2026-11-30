"""Attribute one typed SQLite command on pinned public snapshots.

For trusted local revisions, use --baseline, --candidate, --splash, and
--output to write the proposal. Add --replay to run the full supplemental
typed-worker command against the same staged candidate.
"""

import argparse
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile

from public_shadow_experiment import HARNESS_FILES, run_command, save_json, snapshot_digest, stage_revision
from public_test_attribution import (
    ROOT, WAREHOUSE_HOST, command, digest, input_records, inspect_capture, lane, stage_sources,
)
from public_test_shadow import proposal_for_lane


TEST_ID = "warehouse.durable-worker.typed"
DURABLE = "examples/warehouse-durable-reservation"
PROTECTION = "examples/authority-review"
WORKER = f"{WAREHOUSE_HOST}/testdata/durable-worker"
SUITE = f"{DURABLE}/test_worker_integration.py"
ADAPTER = f"{DURABLE}/reservation_store.py"
ENTRY = "commit_order.splash"
SELECTOR = "governed_order.commit_order"
SOURCE_NAMES = (ENTRY, "fulfillment.splash", "planning.splash", "catalog.splash")
ARCHIVE_PATHS = ("go.mod", "cmd/splash", "internal", "vm", WAREHOUSE_HOST, DURABLE, PROTECTION)
REPLAY_ENV = {
    "GOENV": "off", "GOFLAGS": "", "GOEXPERIMENT": "", "GOTOOLCHAIN": "local",
    "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    "GIT_NO_LAZY_FETCH": "1",
}


def typed_lane(repo, compiler, stage):
    roles = {f"{WAREHOUSE_HOST}/{name}": "candidate_source" for name in SOURCE_NAMES}
    # The protected fixture commits every top-level Splash file in its app
    # tree. Unreached files can change that Git identity without changing
    # the compiler-captured closure of the typed order tool.
    for path in (repo / WAREHOUSE_HOST).glob("*.splash"):
        roles.setdefault(path.relative_to(repo).as_posix(), "promotion_fixture_source")
    roles.update({
        SUITE: "worker_harness",
        ADAPTER: "sqlite_adapter",
        f"{WAREHOUSE_HOST}/testdata/typed-order-oracle.txt": "public_oracle",
        f"{WAREHOUSE_HOST}/typed_order_fixture.go": "promotion_grader_source",
        "go.mod": "host_build_configuration",
    })
    roles.update({f"{WORKER}/{name}.go": "worker_source"
                  for name in ("adapter", "main", "protocol", "typed_order")})
    roles.update({f"{PROTECTION}/{name}.py": "promotion_fixture_source" for name in (
        "test_protected_warehouse_admission_input", "test_protected_hosted_warehouse_promotion",
        "test_protected_warehouse_staging", "test_protected_governed_integration",
        "test_protected_governed_build", "protected_governed_build", "protected_governed_integration",
        "protected_governed_hosted_evidence", "governed_promotion_evidence",
        "protected_warehouse_staging", "protected_hosted_warehouse_promotion", "protected_warehouse_admission_input",
    )})
    binding_sources = ("vm/closed.go", "vm/error.go", "internal/vm/reservation_durable.go",
                       "internal/vm/reservation_tool.go", "internal/vm/reservation_batch.go",
                       "internal/compiler/governed_artifact.go")
    legacy_commit = "vm/warehouse_commit.go"
    example_commit = f"{WAREHOUSE_HOST}/embedding/warehouse_commit.go"
    example_layout = (repo / example_commit).exists()
    # Attribute each staged revision against its own source layout so historical
    # captures remain reproducible. Include both paths if a transition has both.
    if (repo / legacy_commit).exists() or not example_layout:
        binding_sources += (legacy_commit, "internal/warehouse/promoted_order.go", "internal/warehouse/promoted.go")
    if example_layout:
        binding_sources += (
            example_commit, f"{WAREHOUSE_HOST}/embedding/invocation.go",
            f"{WAREHOUSE_HOST}/internal/warehouse/artifact.go", f"{WAREHOUSE_HOST}/internal/warehouse/promoted.go",
            f"{WAREHOUSE_HOST}/internal/warehouse/promoted_order.go",
            "internal/vmembed/instance.go", "internal/vmembed/error.go",
        )
    roles.update({path: "declared_runtime_and_binding_source" for path in binding_sources})
    inputs, contents = input_records(repo, roles)
    recipe = command(
        ["python3", "-B", "-m", "unittest", "discover", "-s", DURABLE, "-p", "test_worker_integration.py",
         "-k", "TypedDurableWorkerTests", "-v"],
        roles={"python3": "host_python"}, environment=REPLAY_ENV,
    )
    attributed = lane(
        TEST_ID, [recipe], inputs, compiler_role="inspection_only", unknowns=(
            "actual_worker_verifier_grader_build_closures",
            "actual_promotion_receipts_and_admitted_artifact",
            "independent_issuance_grants_and_clock",
            "sqlite_transaction_state_and_worker_scheduling",
            "native_go_python_git_and_sqlite_runtime_dependencies",
        ),
    )
    directory, staged = stage_sources(stage, WAREHOUSE_HOST, SOURCE_NAMES, contents)
    capture = inspect_capture(compiler, directory, ENTRY, SELECTOR, "tool", staged)
    # Inspection matches the declaration. Typed tool admission requires replay.
    capture["root"]["invocationKindEvidence"] = "declared_recipe"
    attributed["sourceCaptures"].append(capture)
    attributed["generatedArtifacts"] = [
        {"kind": kind, "status": "declared", "source": SUITE}
        for kind in ("native_worker_and_promotion_build_tools", "synthetic_promotion_receipts_and_profile_3_bytecode",
                     "sqlite_database_and_durable_decisions")
    ]
    attributed["declaredRuntimeState"] = [
        {"name": name, "source": SUITE}
        for name in ("opening_stock_and_independently_issued_orders", "trusted_grants_and_target",
                     "worker_process_race_and_restart", "transaction_rollback_and_lost_reply_reconciliation")
    ]
    return attributed


def run_typed_command(recipe, candidate, output, label):
    argv = [sys.executable, *recipe["argv"][1:]]
    return run_command(
        argv, candidate / recipe["directory"], {**os.environ, **recipe["environmentOverrides"]},
        output, label, phase="oracle",
    )


def replay_typed(recipe, candidate, output):
    step, diagnostics = run_typed_command(recipe, candidate, output, "typed-worker")
    # Python 3.14 returns exit 5 for an empty selection. Older versions return 0.
    if step["fault"] is not None or (
        step["exitCode"] == 5 and re.search(r"(?m)^Ran 0 tests in ", diagnostics)
    ):
        status = "infrastructure_ungraded"
    elif step["exitCode"] != 0:
        status = "failed"
    elif re.search(r"(?m)^Ran [1-9][0-9]* tests? in ", diagnostics) and re.search(r"(?m)^OK$", diagnostics):
        status = "passed"
    else:
        status = "infrastructure_ungraded"
    return {"testId": TEST_ID, "status": status, "step": step}


def run_sidecar(repo, baseline, candidate, compiler, output, *, replay=False):
    repo, compiler, output = repo.resolve(), compiler.resolve(), output.resolve()
    if output.is_relative_to(repo) or output.exists():
        raise ValueError("--output must be a new evidence directory outside the checkout")
    with tempfile.TemporaryDirectory(prefix="splash-typed-warehouse-shadow-") as temp:
        work = Path(temp).resolve()
        base, head = work / "base", work / "candidate"
        stage_revision(repo, baseline, base, ARCHIVE_PATHS, "--baseline")
        stage_revision(repo, candidate, head, ARCHIVE_PATHS, "--candidate")
        snapshots = {"base": snapshot_digest(base), "candidate": snapshot_digest(head)}
        trusted_compiler = work / ("splash" + compiler.suffix)
        shutil.copyfile(compiler, trusted_compiler)
        trusted_compiler.chmod(stat.S_IRUSR | stat.S_IXUSR)
        compiler_digest = digest(trusted_compiler.read_bytes())
        left = typed_lane(base, trusted_compiler, work / "base-closure")
        right = typed_lane(head, trusted_compiler, work / "candidate-closure")
        comparison = proposal_for_lane(base, head, trusted_compiler, left, right, 100, "exact")
        if (snapshot_digest(base) != snapshots["base"] or snapshot_digest(head) != snapshots["candidate"]
                or digest(trusted_compiler.read_bytes()) != compiler_digest):
            raise ValueError("staged input or inspection compiler changed during attribution")
        proposal = {
            "schemaVersion": 1, "mode": "supplemental_shadow", "testId": TEST_ID,
            "baselineCommit": baseline, "candidateCommit": candidate, "snapshotDigests": snapshots,
            "inspectionCompiler": {"digest": compiler_digest, "evidence": "supplied_executable_bytes"},
            "harnessDigests": {name: digest(Path(__file__).with_name(name).read_bytes())
                               for name in (*HARNESS_FILES, Path(__file__).name)},
            "publicArchivePaths": list(ARCHIVE_PATHS), "requiresFullSuite": True, "requiresReplay": True,
            "evidenceReuse": "unsupported", "attribution": {"base": left, "candidate": right},
            "comparison": comparison,
        }
        output.mkdir(parents=True)
        proposal_file = output / "proposal.json"
        save_json(proposal_file, proposal)
        if not replay:
            return proposal, None
        proposal_digest = digest(proposal_file.read_bytes())
        # Replay the fixed baseline recipe regardless of the raw attribution.
        recipe, = left["commands"]
        outcome = replay_typed(recipe, head, output)
        if (snapshot_digest(head) != snapshots["candidate"]
                or digest(proposal_file.read_bytes()) != proposal_digest):
            raise ValueError("staged candidate or proposal changed during supplemental replay")
        result = {
            "schemaVersion": 1, "mode": "supplemental_shadow", "candidateCommit": candidate,
            "snapshotDigest": snapshots["candidate"], "proposalDigest": proposal_digest, **outcome,
        }
        save_json(output / "replay.json", result)
        return proposal, result


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--baseline", required=True, help="exact baseline commit")
    parser.add_argument("--candidate", required=True, help="exact candidate commit")
    parser.add_argument("--splash", type=Path, required=True, help="trusted built compiler for source inspection")
    parser.add_argument("--output", type=Path, required=True, help="new evidence directory outside the checkout")
    parser.add_argument("--replay", action="store_true", help="run the full supplemental typed SQLite command")
    args = parser.parse_args(argv)
    try:
        proposal, replay = run_sidecar(ROOT, args.baseline, args.candidate, args.splash, args.output, replay=args.replay)
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError, tarfile.TarError) as error:
        parser.exit(2, f"typed Warehouse shadow: {error}\n")
    print(json.dumps(replay if replay is not None else proposal, indent=2, sort_keys=True))
    return int(replay is not None and replay["status"] != "passed")


if __name__ == "__main__":
    sys.exit(main())
