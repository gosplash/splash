"""Produce protected closed pure-VM evidence from reviewer-provisioned Git objects."""

import argparse
import base64
from functools import partial
import os
from pathlib import Path
import re
import stat
import subprocess
import tempfile
from uuid import uuid4

from promotion_evidence import read_object
from protected_build import sha256
from protected_integration import REVIEW_REPOSITORY
from protected_promotion import DIGEST, IMAGE
from protected_review import COMMIT_ID, REPOSITORY, ReviewFailure, canonical_json, git, literal_path, matches


CASE_ID = "closed-vm.literal-total"
PROFILE = "closed-vm-shadow.json"
ORACLE = b"42\n"
LIMITS = {"instructions": 100, "frames": 4, "aggregateSlots": 16, "outputBytes": 32}
ROOT = {"path": "main.splash", "module": "verification_probe", "name": "main"}
PROFILE_FIELDS = {
    "schemaVersion", "candidateRepository", "candidateRef", "baselineCommit", "sourcePath",
    "workerRevision", "workerDigest", "workerImage", "analysisRulesVersion", "oracle", "limits", "mandatory",
}
SOURCES = {
    "source": ("main.splash", "compiler_source"), "oracle": ("oracle.txt", "declared_oracle"),
    "limits": ("limits.json", "execution_limits"), "outsideScope": ("unrelated.splash", "outside_scope_context"),
}
SOURCE_LIMIT = 64 * 1024
LEDGER_LIMIT = 1024 * 1024
WORKER_LIMIT = 64 * 1024 * 1024
SOURCE_PREFIX = "splash-source-v1:sha256:"
ANALYSIS_PREFIX = "splash-analysis-v1:sha256:"
ANALYSIS_RULES_VERSION = re.compile(r"[!-~]{1,64}")
PREPARATION_FIELDS = {
    "schemaVersion", "caseId", "mode", "status", "reasons", "requiresReplay", "mandatory",
    "oracleDigest", "measurement", "expectedExecutableDigest", "base", "candidate",
}
PREPARED_SIDE_FIELDS = {
    "snapshotDigest", "inputs", "limits", "identity", "root", "sourceVerification", "effectComplete",
    "diagnostics", "admission", "hostImports", "toolExports", "approvalGates", "approvalCapture",
}
MEASUREMENT_FIELDS = {"environmentDigest", "goVersion", "goos", "goarch"}
MEASUREMENT_DIGESTS = {"harnessDigest", "compilerDigest", "runtimeDigest"}
DIAGNOSTIC_REQUIRED_FIELDS = ("code", "phase", "severity", "message")


def digest(data):
    return "sha256:" + sha256(data)


def captured_git(objects, *args):
    # Missing objects stay unavailable in the exact provisioned capture.
    return git(objects, *args, env={**os.environ, "GIT_NO_LAZY_FETCH": "1"})


def exact_tree(objects, commit):
    if not matches(COMMIT_ID, commit) or captured_git(objects, "cat-file", "-t", commit) != b"commit\n":
        raise ReviewFailure("invalid_commit")
    tree = captured_git(objects, "rev-parse", "--verify", commit + "^{tree}").decode("ascii").strip()
    if not matches(COMMIT_ID, tree):
        raise ReviewFailure("invalid_tree")
    return tree


def capture_blob(objects, tree, path, limit):
    # Resolve the protected literal in the tree without listing or staging the candidate repository.
    found = captured_git(objects, "--literal-pathspecs", "ls-tree", "-z", "--full-tree", tree, "--", path)
    record = {"path": path, "status": "missing"}
    if not found:
        return record, None
    meta, observed = found.split(b"\t", 1)
    if observed != path.encode("utf-8") + b"\0":
        raise ReviewFailure("invalid_tree")
    mode, kind, object_id = meta.decode("ascii").split()
    if not matches(COMMIT_ID, object_id):
        raise ReviewFailure("invalid_tree")
    record.update(objectId=object_id, mode=mode)
    if mode not in ("100644", "100755") or kind != "blob":
        record["status"] = "nonregular"
        return record, None
    try:
        size = int(captured_git(objects, "cat-file", "-s", object_id))
        record["size"] = size
        if size > limit:
            record["status"] = "oversized"
            return record, None
        data = captured_git(objects, "cat-file", "blob", object_id)
        if len(data) != size:
            raise ReviewFailure("git_input_unavailable")
    except ReviewFailure:
        record["status"] = "unavailable"
        return record, None
    record.update(status="captured", digest=digest(data))
    return record, data


def load_profile(objects, revision):
    _, data = capture_blob(objects, exact_tree(objects, revision), PROFILE, 4096)
    try:
        profile = read_object(data)
        ref, source = profile["candidateRef"], profile["sourcePath"]
        limits = profile["limits"]
        if (set(profile) != PROFILE_FIELDS or type(profile["schemaVersion"]) is not int
                or profile["schemaVersion"] != 1
                or not matches(REPOSITORY, profile["candidateRepository"])
                or not isinstance(ref, str) or not ref.startswith("refs/heads/")
                or not literal_path(source) or len(source.encode("utf-8")) > 240
                or not source.endswith(".splash")
                or not matches(COMMIT_ID, profile["baselineCommit"])
                or not matches(COMMIT_ID, profile["workerRevision"])
                or not matches(DIGEST, profile["workerDigest"]) or not matches(IMAGE, profile["workerImage"])
                or not matches(ANALYSIS_RULES_VERSION, profile["analysisRulesVersion"])
                or profile["oracle"] != ORACLE.decode("ascii") or type(profile["mandatory"]) is not bool
                or not isinstance(limits, dict) or set(limits) != set(LIMITS)
                or any(type(limits[key]) is not int or not 0 < limits[key] <= maximum
                       for key, maximum in LIMITS.items())):
            raise ValueError("unsupported shadow profile")
        captured_git(objects, "check-ref-format", ref)
    except (KeyError, TypeError, ValueError) as err:
        raise ReviewFailure("invalid_shadow_profile") from err
    return profile, digest(data)


def stage_side(objects, commit, source_path, directory, oracle, limits):
    directory.mkdir()
    directory.chmod(0o755)
    tree = exact_tree(objects, commit)
    record, source = capture_blob(objects, tree, source_path, SOURCE_LIMIT)
    for name, data in (("main.splash", source), ("oracle.txt", oracle), ("limits.json", limits)):
        if data is not None:
            path = directory / name
            path.write_bytes(data)
            path.chmod(0o444)
    return {"commit": commit, "tree": tree, "source": record}


def read_regular(path, limit):
    # Reading ledger names must never follow symlinks or block on nonregular files.
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as source:
        info = os.fstat(source.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > limit:
            raise ValueError("expected bounded regular file")
        data = source.read(limit + 1)
        if len(data) != info.st_size or len(data) > limit:
            raise ValueError("file changed during read")
        return data


def execute_worker(executable, expected, image, base, candidate, output, mandatory, *, prepare_only=False):
    name = "splash-shadow-" + uuid4().hex
    uid, gid = os.getuid(), os.getgid()
    if uid == 0:
        uid = gid = 65534
        os.chown(output.parent, uid, gid)
    command = [
        "docker", "create", "--name", name, "--pull", "never", "--platform", "linux/amd64",
        "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
        "--user", f"{uid}:{gid}", "--cpus", "1", "--memory", "128m", "--memory-swap", "128m",
        "--pids-limit", "32", "--log-driver", "none", "--env", "PATH=",
        "--ulimit", f"fsize={LEDGER_LIMIT}:{LEDGER_LIMIT}",
        "--mount", f"type=bind,source={executable},target=/worker,readonly",
        "--mount", f"type=bind,source={base},target=/base,readonly",
        "--mount", f"type=bind,source={candidate},target=/candidate,readonly",
        "--mount", f"type=bind,source={output.parent},target=/output",
        "--entrypoint", "/worker", image, "closed-vm-evidence", "/base", "/candidate", "/output/run",
        "--expected-executable-digest", expected,
    ]
    if mandatory:
        command.append("--mandatory")
    if prepare_only:
        command.append("--prepare-only")
    quiet = {"stdin": subprocess.DEVNULL, "stdout": subprocess.DEVNULL, "stderr": subprocess.DEVNULL}
    succeeded = False
    try:
        subprocess.run(command, check=True, timeout=20, **quiet)
        subprocess.run(["docker", "start", "--attach", name], check=True, timeout=15, **quiet)
        succeeded = True
    except (OSError, subprocess.SubprocessError) as err:
        raise ReviewFailure("worker_execution_unavailable") from err
    finally:
        try:
            removed = subprocess.run(["docker", "rm", "--force", name], timeout=10, **quiet).returncode == 0
        except (OSError, subprocess.SubprocessError):
            removed = False
        if succeeded and not removed:
            raise ReviewFailure("worker_cleanup_failed")


def identity_field(value):
    raw = value.encode("utf-8")
    size = len(raw)
    prefix = bytearray()
    while size >= 0x80:
        prefix.append((size & 0x7f) | 0x80)
        size >>= 7
    prefix.append(size)
    return bytes(prefix) + raw


def capture_identity(source_digest, rules_version):
    # Use the v1 single-file manifest of internal/compiler/identities.go.
    path = ROOT["path"]
    source_manifest = identity_field(SOURCE_PREFIX) + identity_field(path)
    source_manifest += bytes.fromhex(source_digest.removeprefix("sha256:"))
    source_id = SOURCE_PREFIX + sha256(source_manifest)
    analysis_manifest = b"".join(map(identity_field, (ANALYSIS_PREFIX, source_id, path, rules_version)))
    return {"sourceId": source_id, "analysisId": ANALYSIS_PREFIX + sha256(analysis_manifest)}


def verify_prepared_side(prepared, snapshot, profile, limits_digest):
    source = snapshot["source"].get("digest")
    expected_digests = {"source": source, "oracle": digest(ORACLE), "limits": limits_digest, "outsideScope": None}
    rows = {}
    for key, (name, role) in SOURCES.items():
        value = expected_digests[key]
        row = {"path": name, "role": role, "status": "captured" if value else "missing"}
        if value:
            row["digest"] = value
        rows[key] = row
    snapshot_bytes = "".join(f"{row['path']}\n{row['status']}\n{row.get('digest', '')}\n"
                             for row in rows.values()).encode("ascii")
    limits = prepared["limits"]
    if (prepared["inputs"] != rows or prepared["snapshotDigest"] != digest(snapshot_bytes)
            or limits != profile["limits"] or any(type(value) is not int for value in limits.values())):
        raise ValueError("staged input evidence mismatch")

    if not source and (prepared["admission"] != "unavailable" or prepared.get("reason") != "source_unavailable"):
        raise ValueError("missing staged source must be reported unavailable")
    if prepared["admission"] == "unavailable":
        if not isinstance(prepared["reason"], str) or not prepared["reason"] or "bytecodeDigest" in prepared:
            raise ValueError("unavailable side has invalid preparation evidence")
        return

    if (prepared["admission"] != "admitted" or not source or prepared["root"] != ROOT
            or prepared["sourceVerification"] != "verified" or prepared["effectComplete"] is not True
            or prepared["approvalCapture"] is not False
            or any(type(prepared[key]) is not int or prepared[key] != 0
                   for key in ("hostImports", "toolExports", "approvalGates"))
            or prepared["identity"] != capture_identity(source, profile["analysisRulesVersion"])
            or not matches(DIGEST, prepared["bytecodeDigest"])):
        raise ValueError("invalid prepared VM evidence")


def verify_side(prepared, replay, snapshot, profile, limits_digest):
    verify_prepared_side(prepared, snapshot, profile, limits_digest)
    status = replay["status"]
    if prepared["admission"] == "unavailable":
        if (status != "not_run" or replay["reason"] != prepared["reason"] or replay["outputBase64"] is not None
                or replay["output"] != "" or "bytecodeDigest" in replay or "outputDigest" in replay):
            raise ValueError("unavailable side reported an execution")
        return {"status": status, "literalGrade": "unavailable", "reason": replay["reason"]}

    bytecode = prepared["bytecodeDigest"]
    if replay["bytecodeDigest"] != bytecode:
        raise ValueError("prepared and replayed VM evidence differ")
    encoded = replay["outputBase64"]
    if not isinstance(encoded, str) or len(encoded) > 4 * ((profile["limits"]["outputBytes"] + 2) // 3):
        raise ValueError("unexpected output size")
    output = base64.b64decode(encoded, validate=True)
    if len(output) > profile["limits"]["outputBytes"] or replay["outputDigest"] != digest(output):
        raise ValueError("output bytes do not match replay evidence")
    reason = replay.get("reason")
    if status == "passed":
        if output != ORACLE or reason is not None:
            raise ValueError("passing execution did not match the literal oracle")
    elif status != "failed" or reason not in ("literal_oracle_mismatch", "output_limit", "execution_failed"):
        raise ValueError("unrecognized execution status")
    elif reason == "literal_oracle_mismatch" and output == ORACLE:
        raise ValueError("failed literal check did match the oracle")
    outcome = {"status": status, "literalGrade": "matched" if output == ORACLE else "mismatch",
               "outputDigest": replay["outputDigest"], "bytecodeDigest": bytecode}
    if reason is not None:
        outcome["reason"] = reason
    return outcome


def verify_worker_report(report, profile, mode, *, measured=True):
    expected = profile["workerDigest"]
    measurement = report["measurement"]
    go_version = measurement["goVersion"]
    if (type(report["schemaVersion"]) is not int or report["schemaVersion"] != 1 or report["caseId"] != CASE_ID
            or report["mode"] != mode or report["requiresReplay"] is not True
            or report["mandatory"] is not profile["mandatory"] or report["oracleDigest"] != digest(ORACLE)
            or report["expectedExecutableDigest"] != expected
            or (measured and any(measurement[key] != expected for key in MEASUREMENT_DIGESTS))
            or measurement["goos"] != "linux" or measurement["goarch"] != "amd64"
            or not isinstance(go_version, str) or not go_version.startswith("go")
            or measurement["environmentDigest"] != digest(f"closed-vm-platform-v1\n{go_version}\nlinux\namd64".encode())):
        raise ValueError("worker report identity mismatch")


def check_ledgers(output, snapshots, profile, limits_digest):
    if not stat.S_ISDIR(output.lstat().st_mode):
        raise ValueError("expected worker output directory")
    data = {name: read_regular(output / name, LEDGER_LIMIT) for name in ("proposal.json", "replay.json")}
    proposal, replay = map(read_object, data.values())
    verify_worker_report(proposal, profile, "shadow")
    if (type(replay["schemaVersion"]) is not int or replay["schemaVersion"] != 1 or replay["caseId"] != CASE_ID
            or replay["proposalDigest"] != digest(data["proposal.json"])
            or replay["proposalMatched"] is not True or replay["measurementMatched"] is not True):
        raise ValueError("proposal and replay identities differ")
    outcomes = {side: verify_side(proposal[side], replay[side], snapshot, profile, limits_digest)
                for side, snapshot in snapshots.items()}
    base, candidate = proposal["base"], proposal["candidate"]
    reasons = []
    for side, outcome in outcomes.items():
        if outcome["status"] == "not_run":
            reasons.append(f"{side}:{outcome['reason']}")
        if profile["limits"] != LIMITS:
            reasons.append(f"{side}:limits_outside_closed_profile")
    if reasons:
        decision = "fallback"
    elif base["inputs"]["source"] != candidate["inputs"]["source"]:
        decision, reasons = "required", ["source_bytes_changed"]
    elif base["identity"] != candidate["identity"] or base["bytecodeDigest"] != candidate["bytecodeDigest"]:
        decision, reasons = "fallback", ["capture_or_bytecode_identity_mismatch"]
    elif profile["mandatory"]:
        decision, reasons = "required", ["mandatory_obligation"]
    else:
        decision, reasons = "unaffected", ["identical_closed_inputs"]
    confirmed = decision == "unaffected" and all(result["status"] == "passed" for result in outcomes.values())
    if (proposal["decision"] != decision or replay["confirmedUnaffected"] is not confirmed
            or proposal["reasons"] != reasons):
        raise ValueError("proposal eligibility or confirmation does not match the evidence")
    matched = {
        "evidenceStatus": "matched", "decision": decision, "reasons": reasons, "confirmedUnaffected": confirmed,
        "replayOutcomes": outcomes, "ledgers": {name: digest(raw) for name, raw in data.items()},
    }
    return matched, data


def verify_worker_preparation(report, snapshots, profile, limits_digest):
    measurement_fields = set(report["measurement"])
    if set(report) != PREPARATION_FIELDS or measurement_fields not in (MEASUREMENT_FIELDS, MEASUREMENT_FIELDS | MEASUREMENT_DIGESTS):
        raise ValueError("unexpected preparation fields")
    measured = measurement_fields != MEASUREMENT_FIELDS
    verify_worker_report(report, profile, "prepare_only", measured=measured)

    reasons = []
    for side in ("base", "candidate"):
        snapshot = snapshots[side]
        prepared = report[side]
        verify_prepared_side(prepared, snapshot, profile, limits_digest)
        admitted = prepared["admission"] == "admitted"
        fields = PREPARED_SIDE_FIELDS | ({"bytecodeDigest"} if admitted else {"reason"})
        diagnostics = prepared["diagnostics"]
        verification = prepared["sourceVerification"]
        if (set(prepared) != fields or not isinstance(diagnostics, list)
                or any(not isinstance(diagnostic, dict)
                       or any(not isinstance(diagnostic.get(field), str) for field in DIAGNOSTIC_REQUIRED_FIELDS)
                       for diagnostic in diagnostics)
                or verification not in ("unavailable", "verified", "indeterminate", "rejected")
                or type(prepared["effectComplete"]) is not bool or type(prepared["approvalCapture"]) is not bool
                or prepared["root"] not in (None, ROOT)
                or any(type(prepared[key]) is not int or prepared[key] < 0
                       for key in ("hostImports", "toolExports", "approvalGates"))):
            raise ValueError("unexpected preparation snapshot shape")
        if not admitted:
            source = snapshot["source"].get("digest")
            if not source and (verification != "unavailable" or diagnostics or prepared["effectComplete"]
                               or prepared["root"] is not None or prepared["approvalCapture"]
                               or any(prepared[key] for key in ("hostImports", "toolExports", "approvalGates"))):
                raise ValueError("missing source reported analyzed facts")
            if (prepared["identity"] is not None
                    and (not source or prepared["identity"] != capture_identity(source, profile["analysisRulesVersion"]))):
                raise ValueError("unavailable snapshot identity did not match the captured source")
            if source and prepared["reason"] == "source_unavailable":
                raise ValueError("captured source reported unavailable")
            reasons.append(f"{side}:{prepared['reason']}")
        if profile["limits"] != LIMITS:
            reasons.append(f"{side}:limits_outside_closed_profile")

    if not measured:
        reasons.append("executable_measurement_unavailable")
    base, candidate = report["base"], report["candidate"]
    if (not reasons and base["inputs"]["source"] == candidate["inputs"]["source"]
            and (base["identity"] != candidate["identity"] or base["bytecodeDigest"] != candidate["bytecodeDigest"])):
        reasons.append("capture_or_bytecode_identity_mismatch")
    if isinstance(report["reasons"], list) and "executable_measurement_changed" in report["reasons"]:
        # The worker remeasures itself after preparation. Reported instability can only force fallback.
        reasons.append("executable_measurement_changed")
    if report["reasons"] != reasons or report["status"] != ("fallback" if reasons else "prepared"):
        raise ValueError("preparation status does not match the evidence")
    return {"status": "fallback" if reasons else "ready", "evidenceStatus": "matched", "reasons": reasons}


def check_preparation(output, snapshots, profile, limits_digest):
    name = "preparation.json"
    if not stat.S_ISDIR(output.lstat().st_mode) or {path.name for path in output.iterdir()} != {name}:
        raise ValueError("unexpected preparation file inventory")
    data = read_regular(output / name, LEDGER_LIMIT)
    matched = verify_worker_preparation(read_object(data), snapshots, profile, limits_digest)
    return {**matched, "workerPreparationDigest": digest(data)}, {name: data}


def read_worker(worker):
    try:
        return read_regular(worker, WORKER_LIMIT)
    except (OSError, ValueError) as err:
        raise ReviewFailure("worker_unavailable") from err


def run_shadow(review_objects, revision, reviewer, objects, candidate, worker, output, *,
               run=None, runner=execute_worker):
    return _run_closed_vm(review_objects, revision, reviewer, objects, candidate, worker, output,
                         run=run, runner=runner, prepare_only=False)


def run_preparation(review_objects, revision, reviewer, objects, candidate, worker, output, *,
                    run=None, runner=None):
    if runner is None:
        runner = partial(execute_worker, prepare_only=True)
    return _run_closed_vm(review_objects, revision, reviewer, objects, candidate, worker, output,
                         run=run, runner=runner, prepare_only=True)


def _run_closed_vm(review_objects, revision, reviewer, objects, candidate, worker, output, *,
                  run, runner, prepare_only):
    if (not matches(REVIEW_REPOSITORY, reviewer) or not matches(COMMIT_ID, revision)
            or not matches(COMMIT_ID, candidate)
            or (run is not None and (set(run) != {"id", "attempt"}
                                     or any(type(value) is not int or value < 1 for value in run.values())))):
        raise ReviewFailure("invalid_shadow_identity")
    output_exists = "preparation_output_exists" if prepare_only else "shadow_output_exists"
    if os.path.lexists(output):
        raise ReviewFailure(output_exists)
    if captured_git(objects, "rev-parse", "--is-bare-repository") != b"true\n":
        raise ReviewFailure("candidate_objects_must_be_bare")
    profile, profile_digest = load_profile(review_objects, revision)
    reviewed_origin = "https://github.com/" + reviewer.lower()
    if reviewed_origin == profile["candidateRepository"].lower().removesuffix(".git"):
        raise ReviewFailure("candidate_and_reviewer_must_be_separate")
    tip = captured_git(objects, "show-ref", "--verify", "--hash", profile["candidateRef"]).decode("ascii").strip()
    if tip != candidate:
        raise ReviewFailure("candidate_commit_mismatch")

    output = output.absolute()
    with tempfile.TemporaryDirectory(prefix="splash-protected-shadow-") as scratch:
        directory = Path(scratch).resolve()
        base, head = directory / "base", directory / "candidate"
        limits = canonical_json(profile["limits"])
        snapshots = {
            "base": stage_side(objects, profile["baselineCommit"], profile["sourcePath"], base, ORACLE, limits),
            "candidate": stage_side(objects, candidate, profile["sourcePath"], head, ORACLE, limits),
        }
        identity = {"revision": profile["workerRevision"], "expectedDigest": profile["workerDigest"],
                    "image": profile["workerImage"], "platform": "linux/amd64", "launchAttempted": False,
                    "analysisRulesVersion": profile["analysisRulesVersion"]}
        receipt = {
            "schemaVersion": 1, "caseId": CASE_ID, "mode": "prepare_only" if prepare_only else "shadow",
            "review": {"repository": reviewer, "revision": revision, "profileDigest": profile_digest, "run": run},
            "candidateRepository": profile["candidateRepository"], "candidateRef": profile["candidateRef"],
            "snapshots": snapshots, "worker": identity, "oracleDigest": digest(ORACLE),
            "limits": profile["limits"], "limitsDigest": digest(limits), "mandatory": profile["mandatory"],
            "fullReplayRequired": True, "additionalSuites": "normal_ci_required",
            "evidenceStatus": "unavailable",
        }
        if prepare_only:
            receipt["status"] = "unavailable"
        else:
            receipt.update(decision="fallback", confirmedUnaffected=False)

        files = {}
        try:
            data = read_worker(worker)
            identity["measuredDigest"] = digest(data)
            if identity["measuredDigest"] != profile["workerDigest"]:
                raise ReviewFailure("worker_digest_mismatch")
            executable = directory / "worker"
            executable.write_bytes(data)
            executable.chmod(0o555)
            evidence = directory / "evidence"
            evidence.mkdir()
            identity["launchAttempted"] = True
            runner(executable, identity["measuredDigest"], identity["image"], base, head, evidence / "run",
                   profile["mandatory"])
            if prepare_only and digest(read_worker(executable)) != identity["measuredDigest"]:
                raise ReviewFailure("worker_digest_changed")
            try:
                check_evidence = check_preparation if prepare_only else check_ledgers
                matched, files = check_evidence(evidence / "run", snapshots, profile, receipt["limitsDigest"])
            except (OSError, KeyError, TypeError, ValueError, RecursionError) as err:
                reason = "invalid_worker_preparation" if prepare_only else "invalid_worker_evidence"
                raise ReviewFailure(reason) from err
            receipt.update(matched)
        except ReviewFailure as err:
            receipt["reason"] = err.reason
            if not prepare_only:
                receipt["replayOutcomes"] = {
                    side: {"status": "unavailable" if identity["launchAttempted"] else "not_run",
                           "literalGrade": "unavailable"}
                    for side in snapshots
                }

        with tempfile.TemporaryDirectory(prefix=".splash-shadow-", dir=output.parent) as temporary:
            bundle = Path(temporary) / "bundle"
            bundle.mkdir()
            for name, data in files.items():
                (bundle / name).write_bytes(data)
            receipt_name = "preparation-receipt.json" if prepare_only else "shadow-receipt.json"
            (bundle / receipt_name).write_bytes(canonical_json(receipt))
            if os.path.lexists(output):
                raise ReviewFailure(output_exists)
            bundle.rename(output)
        return receipt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--review-objects", type=Path, required=True)
    parser.add_argument("--review-revision", required=True)
    parser.add_argument("--review-repository", required=True)
    parser.add_argument("--objects", type=Path, required=True)
    parser.add_argument("--candidate", required=True)
    parser.add_argument("--worker", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--run-id", type=int)
    parser.add_argument("--attempt", type=int)
    parser.add_argument("--prepare-only", action="store_true")
    args = parser.parse_args()
    run = None
    if args.run_id is not None or args.attempt is not None:
        run = {"id": args.run_id, "attempt": args.attempt}
    try:
        run_case = run_preparation if args.prepare_only else run_shadow
        run_case(args.review_objects, args.review_revision, args.review_repository, args.objects,
                 args.candidate, args.worker, args.output, run=run)
    except (OSError, ValueError, ReviewFailure) as err:
        mode = "preparation" if args.prepare_only else "shadow"
        parser.exit(1, f"protected closed VM {mode}: {err}\n")


if __name__ == "__main__":
    main()
