"""Independent native transcript grading for typed Warehouse controls."""

import base64
import json
import os
import re
import subprocess
import time

from public_shadow_experiment import run_command
from public_test_attribution import WAREHOUSE_HOST, canonical_identity, digest, manifest_identity, sha_id
from public_typed_warehouse_shadow import ENTRY, REPLAY_ENV, SELECTOR


SOURCE_QUOTE = "source-quote"
ORACLE = f"{WAREHOUSE_HOST}/testdata/typed-order-oracle.txt"
TOOL_MODULE, TOOL_NAME = SELECTOR.split(".")
TOOL = {"path": ENTRY, "module": TOOL_MODULE, "name": TOOL_NAME}
GRADER_FLAG = "--typed-order-fixture"
QUOTE_ERROR = (
    b"first order: unexpected application result, durable disposition or VM output: "
    b"SPLASH_VM_OUTPUT_ERROR: typed order VM output differs from the expected transcript\n"
)
PROMOTION_ERROR = re.compile(
    r'(?ms)^ERROR: setUpClass \(test_worker_integration\.TypedDurableWorkerTests\)\n.*?'
    r'^  File "[^\n]+/test_protected_warehouse_staging\.py", line \d+, in local_grade\n.*?'
    r'^protected_review\.ReviewFailure: oracle_failed\n.*?^Ran 0 tests in [^\n]+\n\nFAILED \(errors=1\)\n\Z'
)


def native_grade_status(step, stdout, stderr, transcript):
    if step["phase"] != "native_grade" or step["fault"] is not None:
        return "infrastructure_ungraded"
    if step["exitCode"] == 0 and stdout == transcript and not stderr:
        return "passed"
    if step["exitCode"] == 1 and not stdout and stderr == QUOTE_ERROR:
        return "behavioral_failure"
    return "unclassified_oracle_failure"


def promotion_setup_failed(step, stdout, diagnostics):
    return (step["phase"] == "oracle" and step["fault"] is None and step["exitCode"] == 1
            and not stdout and PROMOTION_ERROR.search(diagnostics) is not None)


def transcript_failure_witness(step, stdout, diagnostics, grade_status, *, kind="typed_quote_transcript"):
    if grade_status == "behavioral_failure" and promotion_setup_failed(step, stdout, diagnostics):
        return {"kind": kind, "expected": "matches_literal_oracle",
                "observed": "first_order_output_mismatch"}
    return None


def read_log(step, output, stream):
    log = step["logs"][stream]
    data = (output / log["path"]).read_bytes()
    if digest(data) != log["digest"]:
        raise ValueError(f"{log['path']}: command output changed after capture")
    return data


def build_grader(base, grader, output, *, label="native-grader"):
    step, _ = run_command(
        ["go", "build", "-trimpath", "-buildvcs=false", "-o", str(grader), f"./{WAREHOUSE_HOST}"],
        base, {**os.environ, **REPLAY_ENV, "CGO_ENABLED": "0"}, output, label, phase="native_grader_build",
    )
    return step


def bind_artifact(payload, capture, compiler_digest):
    """Match a profile-3 emission to the previously frozen checked capture."""
    identity = canonical_identity({"identity": capture["candidateIdentity"]})
    if identity is None or capture["candidateVerification"].get("status") != "verified":
        return None
    try:
        report = json.loads(payload)
        verification, artifact = report["verification"], report["artifact"]
        if (report["schemaVersion"] != 1 or any(verification.get(key) != value for key, value in identity.items())
                or verification["compilerDigest"] != compiler_digest
                or verification["scope"] != "required-source-policies" or verification["effectCoverage"] != "complete"
                or verification["effectCoverage"] != capture["candidateVerification"]["effectCoverage"]):
            return None
        raw = base64.b64decode(artifact["bytes"], validate=True)
        raw_digest = digest(raw)
        if (artifact["kind"] != "splash-vm-governed-bytecode" or artifact["formatVersion"] != 1 or artifact["profile"] != 3
                or artifact["selection"] != {"entry": ENTRY, "tool": TOOL} or not raw or artifact["size"] != len(raw)
                or artifact["digest"] != raw_digest or base64.b64encode(raw).decode("ascii") != artifact["bytes"]):
            return None
        verification_id = manifest_identity(
            "splash-verification-v1:sha256:", identity["analysisId"], compiler_digest,
            verification["rulesVersion"], verification["scope"], verification["effectCoverage"],
        )
        artifact_id = manifest_identity(
            "splash-governed-vm-artifact-v1:sha256:", verification_id, artifact["kind"], "1", "3", ENTRY, "tool",
            TOOL["path"], TOOL["module"], TOOL["name"], str(len(raw)), raw_digest,
        )
        if verification["verificationId"] != verification_id or artifact["artifactId"] != artifact_id:
            return None
    except (AttributeError, KeyError, TypeError, ValueError):
        return None
    encoded = artifact.pop("bytes")
    envelope = json.dumps({"commit": encoded}, separators=(",", ":")).encode("ascii") + b"\n"
    return envelope, {"verification": verification, "artifact": artifact, "graderInputDigest": digest(envelope)}


def run_native_grader(grader, cwd, envelope, output, label):
    start = time.perf_counter_ns()
    try:
        completed = subprocess.run([grader, GRADER_FLAG], cwd=cwd, env={"PATH": ""}, input=envelope,
                                   capture_output=True, check=False, timeout=15)
        code, stdout, stderr = completed.returncode, completed.stdout, completed.stderr
        fault = "signal" if code < 0 else None
    except subprocess.TimeoutExpired as error:
        code, stdout, stderr, fault = None, error.stdout or b"", error.stderr or b"", "timeout"
    except OSError as error:
        code, stdout, stderr, fault = None, b"", str(error).encode("utf-8", errors="replace"), "spawn_error"
    step = {"phase": "native_grade", "exitCode": code, "fault": fault, "elapsedNs": time.perf_counter_ns() - start,
            "logs": {}}
    for stream, data in (("stdout", stdout), ("stderr", stderr)):
        path = f"{label}.native-grade.{stream}"
        with (output / path).open("xb") as log:
            log.write(data)
        step["logs"][stream] = {"path": path, "digest": digest(data)}
    return step, stdout, stderr


def grade_capture(compiler, compiler_digest, grader, grader_digest, transcript, candidate, captures, output, work):
    name = candidate.name
    result = {"status": "infrastructure_ungraded", "graderDigest": grader_digest, "oracleDigest": digest(transcript)}
    if len(captures) != 1:
        return {**result, "reason": "checked_capture_unavailable"}
    selector = ":".join(TOOL[key] for key in ("path", "module", "name"))
    if digest(compiler.read_bytes()) != compiler_digest:
        raise ValueError("native emission compiler changed before replay")
    emission, diagnostics = run_command(
        [compiler, "emit-governed-vm", ENTRY, "--batch-tool", selector], candidate / WAREHOUSE_HOST,
        {**os.environ, **REPLAY_ENV}, output, f"{name}.native-emit", phase="native_emission",
    )
    if digest(compiler.read_bytes()) != compiler_digest:
        raise ValueError("native emission compiler changed during replay")
    result["emissionStep"] = emission
    if emission["fault"] is not None or emission["exitCode"] != 0 or diagnostics:
        return {**result, "reason": "verified_emission_unavailable"}
    bound = bind_artifact(read_log(emission, output, "stdout"), captures[0], compiler_digest)
    if bound is None:
        return {**result, "reason": "emission_does_not_match_checked_capture"}
    envelope, artifact = bound
    result.update(artifact)
    cwd = work / f"{name}-native-grade"
    cwd.mkdir()
    if digest(grader.read_bytes()) != grader_digest:
        raise ValueError("native grader changed before replay")
    step, stdout, stderr = run_native_grader(grader, cwd, envelope, output, name)
    result["gradeStep"] = step
    if digest(grader.read_bytes()) != grader_digest or any(cwd.iterdir()):
        raise ValueError("native grader or its empty working directory changed during replay")
    result["status"] = native_grade_status(step, stdout, stderr, transcript)
    return result


def grade_runtime_control(compiler, compiler_digest, suffix, transcript, candidate, captures, output, work):
    grader = work / ("edited-runtime-grader" + suffix)
    build = build_grader(candidate, grader, output, label=f"{candidate.name}.native-grader")
    if build["fault"] is not None or build["exitCode"] != 0 or not grader.is_file():
        return {"status": "infrastructure_ungraded", "reason": "native_grader_build_failed", "buildStep": build}
    result = grade_capture(compiler, compiler_digest, grader, digest(grader.read_bytes()), transcript,
                           candidate, captures, output, work)
    return {**result, "buildStep": build}


def matches_runtime_grade(baseline, observed):
    """Require the same checked artifact and literal oracle on two native runtimes."""
    return (baseline["status"] == "passed" and observed["status"] == "behavioral_failure"
            and baseline["artifact"] == observed.get("artifact")
            and baseline["oracleDigest"] == observed.get("oracleDigest")
            and observed.get("graderDigest") is not None
            and baseline["graderDigest"] != observed["graderDigest"])


def build_compiler(snapshot, compiler, output):
    step, _ = run_command(
        ["go", "build", "-trimpath", "-buildvcs=false", "-o", str(compiler), "./cmd/splash"],
        snapshot, {**os.environ, **REPLAY_ENV, "CGO_ENABLED": "0"}, output, f"{snapshot.name}.compiler-build",
        phase="native_compiler_build",
    )
    return step


def grade_compiler_control(compiler, compiler_digest, grader, grader_digest, transcript, candidate, captures, output, work):
    """Build and replay the edited compiler with the unchanged native grader."""
    build_dir = work / f"{candidate.name}-compiler"
    build_dir.mkdir()
    candidate_compiler = build_dir / ("splash" + compiler.suffix)
    build = build_compiler(candidate, candidate_compiler, output)
    evidence = {"buildStep": build}
    if build["fault"] is not None or build["exitCode"] != 0 or not candidate_compiler.is_file():
        return {**evidence, "status": "infrastructure_ungraded", "reason": "candidate_compiler_build_failed"}
    candidate_digest = digest(candidate_compiler.read_bytes())
    evidence["candidateCompilerDigest"] = candidate_digest
    if candidate_digest == compiler_digest:
        return {**evidence, "status": "infrastructure_ungraded", "reason": "candidate_compiler_unchanged"}
    grade = grade_capture(candidate_compiler, candidate_digest, grader, grader_digest, transcript,
                          candidate, captures, output, work)
    if digest(compiler.read_bytes()) != compiler_digest:
        raise ValueError("baseline compiler changed during native replay")
    return {**grade, **evidence}


def matches_compiler_grade(baseline, observed):
    """Require fresh bytecode from a distinct compiler for the same checked capture."""
    try:
        if baseline["status"] != "passed" or observed["status"] != "behavioral_failure":
            return False
        if any(not sha_id(baseline[key], "sha256:") or baseline[key] != observed[key]
               for key in ("graderDigest", "oracleDigest")):
            return False
        before, after = baseline["verification"], observed["verification"]
        identity = canonical_identity({"identity": before})
        if identity is None or identity != canonical_identity({"identity": after}):
            return False
        if any(not isinstance(before[key], str) or not before[key] or before[key] != after[key]
               for key in ("rulesVersion", "scope", "effectCoverage")):
            return False
        baseline_compiler, candidate_compiler = before["compilerDigest"], after["compilerDigest"]
        baseline_artifact, candidate_artifact = baseline["artifact"]["digest"], observed["artifact"]["digest"]
        return (all(sha_id(value, "sha256:") for value in
                    (baseline_compiler, candidate_compiler, baseline_artifact, candidate_artifact))
                and candidate_compiler == observed["candidateCompilerDigest"]
                and baseline_compiler != candidate_compiler and baseline_artifact != candidate_artifact)
    except (KeyError, TypeError):
        return False
