"""Attribute the public Invoice and Warehouse test commands to staged source."""

import argparse
import base64
import hashlib
import json
import re
import runpy
import shutil
import stat
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
INVOICE = "benchmarks/ttcs/invoice"
INVOICE_GRADER = f"{INVOICE}/grade.py"
INVOICE_CASES = f"{INVOICE}/oracle/cases.json"
INVOICE_REFERENCE = f"{INVOICE}/oracle/testdata/splash/invoice.splash"
WAREHOUSE_VM = "examples/warehouse-vm2"
WAREHOUSE_HOST = "examples/warehouse-governed"

OPEN_WORLD = (
    "dependency_completeness",
    "actual_execution_and_transitive_reads",
    "selected_toolchain_sdk_cache_and_environment",
    "external_host_and_service_behavior",
    "runtime_state_and_outputs",
)


def digest(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def sha_id(value, prefix):
    return isinstance(value, str) and re.fullmatch(re.escape(prefix) + r"[0-9a-f]{64}", value) is not None


def input_records(repo, roles):
    records = []
    contents = {}
    for path, role in sorted(roles.items()):
        record = {"path": path, "role": role, "evidence": "declared"}
        source = repo / path
        try:
            resolved = source.resolve(strict=True)
            if resolved != source or not resolved.is_file():
                raise ValueError("declared input is not a regular file at its configured public path")
            data = resolved.read_bytes()
        except (OSError, RuntimeError, ValueError):
            record["status"] = "unavailable"
        else:
            record.update(status="available", digest=digest(data))
            contents[path] = data
        records.append(record)
    return records, contents


def command(argv, *, roles=None, environment=None):
    return {
        "argv": argv, "directory": ".", "argumentRoles": roles or {},
        "environmentOverrides": environment or {},
    }


def lane(test_id, commands, inputs, *, compiler_role, unknowns=()):
    return {
        "testId": test_id,
        "commands": commands,
        "compilerRole": compiler_role,
        "caseLabels": [],
        "inputs": inputs,
        "generatedInputs": [],
        "generatedArtifacts": [],
        "sourceCaptures": [],
        "declaredSubchecks": [],
        "declaredRuntimeState": [],
        "dependencies": {
            "completeness": "unknown",
            "observed": [],
            "unknowns": [*OPEN_WORLD, *unknowns],
        },
    }


def compiler_report(splash, directory, arguments):
    try:
        response = subprocess.run(
            [str(splash), *arguments], cwd=directory,
            capture_output=True, timeout=30, check=False,
        )
        report = json.loads(response.stdout)
    except (OSError, subprocess.TimeoutExpired, ValueError):
        return None, None
    if not isinstance(report, dict) or type(report.get("schemaVersion")) is not int or report["schemaVersion"] != 1:
        return None, None
    return response.returncode, report


def canonical_identity(report):
    identity = report.get("identity")
    if not isinstance(identity, dict):
        return None
    if not sha_id(identity.get("sourceId"), "splash-source-v1:sha256:"):
        return None
    if not sha_id(identity.get("analysisId"), "splash-analysis-v1:sha256:"):
        return None
    return {key: identity[key] for key in ("sourceId", "analysisId")}


def diagnostic_codes(report):
    diagnostics = report.get("diagnostics")
    if not isinstance(diagnostics, list):
        return []
    return sorted({
        diag["code"] for diag in diagnostics
        if isinstance(diag, dict) and isinstance(diag.get("code"), str)
    })


def inspect_capture(splash, directory, entry, selector, root_kind, staged_inputs, *, stage_error=None):
    capture = {
        "entry": entry, "identity": None, "stagedInputs": staged_inputs,
        "sourceVerification": {"status": "unavailable", "effectCoverage": None, "diagnosticCodes": []},
        "root": {"status": "unavailable", "selector": selector, "invocationKind": root_kind},
    }
    root = capture["root"]
    if directory is None:
        root["reason"] = stage_error or "required_staged_input_unavailable"
        return capture
    rc, check = compiler_report(splash, directory, ["check", entry, "--json"])
    if check is None or check.get("entryPath") != entry:
        root["reason"] = "source_check_unavailable"
        return capture
    capture["identity"] = canonical_identity(check)
    verdict = check.get("verdict")
    if (rc == 0 and verdict == "verified") or (rc == 1 and verdict in ("rejected", "indeterminate")):
        capture["sourceVerification"]["status"] = verdict
    coverage = check.get("effectCoverage")
    if isinstance(coverage, dict) and coverage.get("status") in ("complete", "incomplete"):
        capture["sourceVerification"]["effectCoverage"] = coverage["status"]
    capture["sourceVerification"]["diagnosticCodes"] = diagnostic_codes(check)
    if capture["sourceVerification"]["status"] != "verified":
        root["reason"] = "source_not_verified"
        return capture
    if capture["identity"] is None:
        root["reason"] = "capture_identity_unavailable"
        return capture

    rc, inspect = compiler_report(splash, directory, ["inspect", entry, selector, "--json"])
    if inspect is None or inspect.get("entryPath") != entry or inspect.get("query") != selector:
        root["reason"] = "inspection_unavailable"
        return capture
    if canonical_identity(inspect) != capture["identity"]:
        root["reason"] = "capture_identity_mismatch"
        return capture
    checked = inspect.get("contract")
    if rc != 0 or not isinstance(checked, dict):
        root.update(reason="checked_root_unavailable", diagnosticCodes=diagnostic_codes(inspect))
        return capture
    location = checked.get("declaration")
    if (
        checked.get("symbol") != selector or not isinstance(location, dict)
        or location.get("file") != entry
        or any(type(location.get(key)) is not int or location[key] < 1 for key in ("line", "column"))
    ):
        root["reason"] = "checked_root_locator_mismatch"
        return capture
    module, _, name = selector.rpartition(".")
    root.update(
        status="matched", declaration={"path": entry, "module": module, "name": name},
        location={"line": location["line"], "column": location["column"]},
    )
    return capture


def manifest_identity(prefix, *fields):
    """Hash the prefix and the versioned manifest's length-prefixed UTF-8 fields."""
    manifest = hashlib.sha256()
    for field in (prefix, *fields):
        encoded = field.encode("utf-8")
        size = len(encoded)
        while size >= 128:
            manifest.update(bytes(((size & 127) | 128,)))
            size >>= 7
        manifest.update(bytes((size,)))
        manifest.update(encoded)
    return prefix + manifest.hexdigest()


def emitted_go(splash, directory, capture, compiler_digest):
    unavailable = {"kind": "go-executable-source", "status": "unavailable"}
    if capture["root"]["status"] != "matched":
        return {**unavailable, "reason": "verified_root_unavailable"}
    rc, report = compiler_report(splash, directory, ["emit", capture["entry"], "--json", "--executable"])
    if rc != 0 or report is None:
        return {**unavailable, "reason": "emission_unavailable"}
    artifact = report.get("artifact")
    verification = report.get("verification")
    if not isinstance(artifact, dict) or not isinstance(verification, dict):
        return {**unavailable, "reason": "emission_provenance_unavailable"}
    source = artifact.get("source")
    rules = verification.get("rulesVersion")
    coverage = verification.get("effectCoverage")
    mismatch = {**unavailable, "reason": "emission_provenance_mismatch"}
    if (
        any(verification.get(key) != value for key, value in capture["identity"].items())
        or verification.get("compilerDigest") != compiler_digest
        or verification.get("scope") != "required-source-policies"
        or not isinstance(rules, str) or not rules or coverage not in ("complete", "incomplete")
        or coverage != capture["sourceVerification"]["effectCoverage"]
        or artifact.get("kind") != unavailable["kind"] or not isinstance(source, str)
    ):
        return mismatch
    try:
        source_digest = digest(source.encode("utf-8"))
        verification_id = manifest_identity(
            "splash-verification-v1:sha256:", capture["identity"]["analysisId"],
            compiler_digest, rules, verification["scope"], coverage,
        )
        artifact_id = manifest_identity("splash-artifact-v1:sha256:", verification_id, artifact["kind"], source_digest)
    except UnicodeError:
        return mismatch
    if (artifact.get("digest") != source_digest or artifact.get("artifactId") != artifact_id
            or verification.get("verificationId") != verification_id):
        return mismatch
    return {
        "status": "emitted", "evidence": "compiler_emission",
        "kind": artifact["kind"], "digest": artifact["digest"], "artifactId": artifact["artifactId"],
        "verificationId": verification["verificationId"],
    }


def invoice_staged_inputs(directory, entry, candidate_bytes):
    candidate = directory / "invoice.splash"
    staged = [{"path": entry, "generated": True}]
    try:
        if candidate.name != entry and not candidate.is_symlink() and candidate.is_file():
            if candidate.read_bytes() == candidate_bytes:
                staged.insert(0, {"path": candidate.name, "repoPath": INVOICE_REFERENCE})
        actual = {path.relative_to(directory).as_posix() for path in directory.rglob("*.splash")}
    except OSError:
        return staged, False
    return staged, len(staged) == 2 and actual == {item["path"] for item in staged}


def invoice_lanes(repo, splash, stage, compiler_digest, trusted_grader_digest):
    roles = {INVOICE_GRADER: "harness", INVOICE_CASES: "public_case_table", INVOICE_REFERENCE: "candidate_source"}
    inputs, contents = input_records(repo, roles)
    cases = None
    entry = "probe.splash"
    stage_error = "required_staged_input_unavailable"
    if (
        trusted_grader_digest is not None and INVOICE_GRADER in contents
        and digest(contents[INVOICE_GRADER]) != trusted_grader_digest
    ):
        stage_error = "public_grader_differs_from_trusted_copy"
    elif len(contents) == len(roles):
        harness = stage / "grade.py"
        harness.write_bytes(contents[INVOICE_GRADER])
        case_table = stage / "cases.json"
        case_table.write_bytes(contents[INVOICE_CASES])
        candidate = stage / "invoice-reference.splash"
        candidate.write_bytes(contents[INVOICE_REFERENCE])
        try:
            grader = runpy.run_path(str(harness))
            configured = grader["SPLASH_DRIVER"]
            if not isinstance(configured, str) or not configured.endswith(".splash") or Path(configured).name != configured:
                raise ValueError("invalid public grader entry name")
            entry = configured
            cases = grader["read_cases"](case_table)
        except (KeyError, OSError, SyntaxError, ValueError):
            stage_error = "public_grader_configuration_unavailable"

    tests = []
    for backend, profile in (("vm", "splash-vm"), ("go", "splash")):
        recipe = command(
            ["python3", "-B", INVOICE_GRADER, "--lane", profile, "--splash", "{splash}",
             "--candidate", INVOICE_REFERENCE, "--cases", INVOICE_CASES],
            roles={"--lane": "grader_profile", "--splash": "lane_compiler",
                   "--candidate": "candidate_source", "--cases": "public_case_table"},
        )
        if backend == "go":
            build_inputs, _ = input_records(repo, {
                "go.mod": "repository_compiler_build_configuration",
                "cmd/splash/main.go": "repository_native_build_recipe",
            })
            lane_inputs = sorted(inputs + build_inputs, key=lambda row: row["path"])
        else:
            lane_inputs = inputs
        test = lane(
            f"invoice.splash-{backend}.reference", [recipe], lane_inputs,
            compiler_role="lane_compiler",
            unknowns=("native_build_receipt_and_executable",) if backend == "go" else ("actual_vm_artifact",),
        )
        directory = None
        staged = []
        failure = stage_error
        if cases is not None:
            directory = stage / profile
            directory.mkdir()
            test["caseLabels"] = [case["name"] for case in cases]
            try:
                grader["stage_candidate"](profile, candidate, cases, splash, directory)
                probe = (directory / entry).read_bytes()
            except (KeyError, OSError, ValueError):
                directory = None
                failure = "public_grader_staging_unavailable"
            else:
                test["generatedInputs"].append({
                    "path": entry, "role": "generated_candidate_entry",
                    "generator": INVOICE_GRADER, "caseTable": INVOICE_CASES,
                    "encoding": "base64", "data": base64.b64encode(probe).decode("ascii"), "digest": digest(probe),
                })
                staged, mapping_known = invoice_staged_inputs(directory, entry, contents[INVOICE_REFERENCE])
                if not mapping_known:
                    test["dependencies"]["unknowns"].append("public_grader_staged_source_mapping")
        capture = inspect_capture(
            splash, directory, entry, "invoice_probe.main", "entry_function", staged, stage_error=failure,
        )
        test["sourceCaptures"].append(capture)
        if backend == "go":
            test["generatedArtifacts"].append(emitted_go(splash, directory, capture, compiler_digest))
        tests.append(test)
    return tests


def stage_sources(stage, directory, names, contents):
    staged = [{"path": name, "repoPath": f"{directory}/{name}"} for name in names]
    if any(source["repoPath"] not in contents for source in staged):
        return None, []
    stage.mkdir()
    for source in staged:
        (stage / source["path"]).write_bytes(contents[source["repoPath"]])
    return stage, staged


def warehouse_vm_lane(repo, splash, stage):
    source_names = (
        "fixture.splash", "fulfillment.splash", "inventory.splash",
        "main.splash", "model.splash", "pricing.splash", "report.splash",
    )
    roles = {f"{WAREHOUSE_VM}/{name}": "candidate_source" for name in source_names}
    oracle = f"{WAREHOUSE_VM}/oracle.py"
    fixture = f"{WAREHOUSE_VM}/fixture.json"
    roles.update({oracle: "harness", fixture: "public_fixture", f"{WAREHOUSE_VM}/expected.json": "public_oracle"})
    inputs, contents = input_records(repo, roles)
    test = lane(
        "warehouse.vm2.oracle",
        [command(["python3", "-B", oracle, "{splash}"], roles={"{splash}": "lane_compiler"})],
        inputs, compiler_role="lane_compiler", unknowns=("actual_vm_artifact",),
    )
    directory, staged = stage_sources(stage, WAREHOUSE_VM, source_names, contents)
    test["sourceCaptures"].append(inspect_capture(splash, directory, "main.splash", "warehouse.main", "entry_function", staged))
    if fixture in contents:
        try:
            test["caseLabels"] = [f"order:{row['id']}" for row in json.loads(contents[fixture])["orders"]]
        except (KeyError, TypeError, ValueError):
            test["dependencies"]["unknowns"].append("public_order_labels_unavailable")
    test["declaredRuntimeState"] = [
        {"name": "opening_stock_and_order_sequence", "source": fixture},
        {"name": "embedded_stock_and_order_fixture", "source": f"{WAREHOUSE_VM}/fixture.splash"},
        {"name": "execution_limits_and_empty_path", "source": oracle},
    ]
    test["declaredSubchecks"] = [
        {"name": "oracle_outcomes_conservation_and_determinism", "source": oracle},
        {"name": "exact_vm_limits", "source": oracle},
        {"name": "malformed_source_rejection", "source": oracle,
         "generatedInput": "harness_generated_invalid_source", "verifiedRoot": "intentionally_unavailable"},
    ]
    return test


def warehouse_governed_lane(repo, splash, stage):
    source_names = ("catalog.splash", "commit.splash", "fulfillment.splash", "planning.splash", "read.splash", "shortage.splash")
    oracle = f"{WAREHOUSE_HOST}/oracle.go"
    roles = {f"{WAREHOUSE_HOST}/{name}": "candidate_source" for name in source_names}
    roles.update({oracle: "trusted_harness", f"{WAREHOUSE_HOST}/main.go": "host_build_input", "go.mod": "host_build_configuration"})
    for path in (
        "internal/compiler/vm_tool.go", "internal/hostops/contract.go", "internal/vm/inventory.go",
        "internal/vm/reservation.go", "internal/vm/reservation_batch.go", "internal/vm/source_approval.go",
        "internal/vm/tool.go",
    ):
        roles[path] = "declared_host_and_binding_source"
    inputs, contents = input_records(repo, roles)
    test = lane(
        "warehouse.governed.oracle",
        [
            command(["go", "build", "-trimpath", "-o", "{governedOracle}", f"./{WAREHOUSE_HOST}"],
                    roles={"{governedOracle}": "output_host_executable"}, environment={"CGO_ENABLED": "0"}),
            command(["{governedOracle}", WAREHOUSE_HOST], roles={
                "{governedOracle}": "go_host_executable", WAREHOUSE_HOST: "candidate_source_directory",
            }, environment={"PATH": ""}),
        ], inputs, compiler_role="inspection_only",
        unknowns=("actual_host_executable_and_build_closure", "embedded_compiler_linkage", "actual_vm_artifacts"),
    )
    directory, staged = stage_sources(stage, WAREHOUSE_HOST, source_names, contents)
    for entry, selector, kind in (
        ("read.splash", "governed_read.stock", "tool"),
        ("commit.splash", "governed_commit.main", "entry_function"),
        ("shortage.splash", "governed_shortage.main", "entry_function"),
    ):
        test["sourceCaptures"].append(inspect_capture(splash, directory, entry, selector, kind, staged))
    test["caseLabels"] = [
        "wrong read role", "opening", "missing per-call read grant", "missing approval",
        "commit", "after commit", "missing per-call write grant", "replay",
        "out-of-scope second line", "shortage", "shortage replay", "final",
    ]
    test["declaredRuntimeState"] = [
        {"name": name, "source": oracle}
        for name in (
            "synthetic_principals_roles_and_invocation_grants", "fixed_clock_and_request_bound_approvals",
            "opening_stock_order_sequence_and_retained_receipt", "in_memory_adapter_dispatch_and_audit",
            "expected_outcomes_and_vm_limits",
        )
    ]
    return test


def build_report(repo, compiler, *, trusted_grader_digest=None):
    repo = repo.resolve()
    with tempfile.TemporaryDirectory(prefix="splash-public-attribution-") as temp:
        stage = Path(temp)
        splash = stage / ("splash" + compiler.suffix)
        shutil.copyfile(compiler, splash)
        splash.chmod(stat.S_IRUSR | stat.S_IXUSR)
        compiler_digest = digest(splash.read_bytes())
        invoice = stage / "invoice"
        invoice.mkdir()
        tests = invoice_lanes(repo, splash, invoice, compiler_digest, trusted_grader_digest)
        tests.append(warehouse_vm_lane(repo, splash, stage / "warehouse-vm"))
        tests.append(warehouse_governed_lane(repo, splash, stage / "warehouse-governed"))
    return {
        "schemaVersion": 1, "requiresFullSuite": True, "evidence": "public_harness_attribution",
        "inspectionCompiler": {"digest": compiler_digest, "evidence": "supplied_executable_bytes"},
        "tests": tests,
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--splash", type=Path, required=True, help="trusted built Splash compiler")
    args = parser.parse_args(argv)
    try:
        report = build_report(ROOT, args.splash.resolve())
    except OSError as error:
        parser.exit(2, f"attribution collection failed: {error}\n")
    print(json.dumps(report, indent=2, sort_keys=True))
    return 0


if __name__ == "__main__":
    sys.exit(main())
