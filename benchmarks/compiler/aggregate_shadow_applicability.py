"""Assess applicability between two reviewer-pinned aggregate shadow archives."""

import argparse
from datetime import datetime
import json
from pathlib import Path
import re
import subprocess
from tempfile import TemporaryDirectory
from zipfile import BadZipFile

import aggregate_shadow_bundle as bundle
import runtime_conformance as conformance

REPOSITORY = "gosplash/splash"
REPOSITORY_ID = 1199033514
WORKFLOW = ".github/workflows/ci.yml"
WORKFLOW_ID = 255903797
REF = "refs/heads/master"
GITHUB = f"https://github.com/{REPOSITORY}"
CERT = f"{GITHUB}/{WORKFLOW}@{REF}"
PROVENANCE = "https://slsa.dev/provenance/v1"
ARCHIVE = "splash-aggregate-shadow-evidence.zip"
PIN_FIELDS = {"revision", "tree", "archiveSha256", "runId", "attempt"}
PROTOCOL_FILES = (
    WORKFLOW, "go.mod",
    "benchmarks/compiler/closed_aggregate_shadow.py",
    "benchmarks/compiler/closed_vm_evidence.py",
    "benchmarks/compiler/runtime_conformance.py",
    "benchmarks/ttcs/invoice/grade.py",
    "testdata/closed/embedding_oracle.py",
    "testdata/closed/embed/main.go",
)


def positive_integer(value):
    return type(value) is int and 0 < value < 10**19


def load_policy(path):
    data = bundle.read_bounded(path, 4096)
    policy = json.loads(data)
    if set(policy) != {"schemaVersion", "prior", "current"} or type(policy["schemaVersion"]) is not int or policy["schemaVersion"] != 1:
        raise ValueError("invalid aggregate review policy")
    for pin in (policy["prior"], policy["current"]):
        if (not isinstance(pin, dict) or set(pin) != PIN_FIELDS or not bundle.REVISION.fullmatch(pin["revision"])
                or not bundle.REVISION.fullmatch(pin["tree"]) or not bundle.SHA256.fullmatch(pin["archiveSha256"])
                or not positive_integer(pin["runId"]) or not positive_integer(pin["attempt"])):
            raise ValueError("invalid aggregate run pin")
    if any(policy["prior"][field] == policy["current"][field] for field in ("revision", "archiveSha256", "runId")):
        raise ValueError("aggregate review requires distinct revisions, runs and archives")
    return policy, bundle.digest(data)


def invocation(pin):
    return f'{GITHUB}/actions/runs/{pin["runId"]}/attempts/{pin["attempt"]}'


def check_attestation(verified, pin):
    expected_certificate = {
        "runInvocationURI": invocation(pin), "buildTrigger": "push",
        "sourceRepositoryIdentifier": str(REPOSITORY_ID), "runnerEnvironment": "github-hosted",
    }
    for record in verified:
        result = record["verificationResult"]
        certificate = result.get("signature", {}).get("certificate", {})
        if any(certificate.get(key) != value for key, value in expected_certificate.items()):
            continue
        statement = result["statement"]
        predicate = statement["predicate"]
        identity = predicate["buildDefinition"]["internalParameters"]["github"]
        if (statement["predicateType"] == PROVENANCE
                and statement["subject"] == [{"name": ARCHIVE, "digest": {"sha256": pin["archiveSha256"]}}]
                and identity["event_name"] == "push" and identity["repository_id"] == str(REPOSITORY_ID)
                and identity["runner_environment"] == "github-hosted"
                and predicate["runDetails"]["metadata"]["invocationId"] == invocation(pin)):
            return
    raise ValueError("attestation does not match the pinned push, subject and run attempt")


def check_run(run, pin):
    expected = {
        "id": pin["runId"], "run_attempt": pin["attempt"], "workflow_id": WORKFLOW_ID, "path": WORKFLOW,
        "head_sha": pin["revision"], "head_branch": "master", "event": "push", "status": "completed",
        "conclusion": "success",
    }
    if (any(run.get(field) != value for field, value in expected.items()) or not positive_integer(run["run_number"])
            or any(run[repo]["id"] != REPOSITORY_ID for repo in ("repository", "head_repository"))):
        raise ValueError("run does not match the pinned successful CI dispatch")
    created, started, completed = (datetime.strptime(run[key], "%Y-%m-%dT%H:%M:%SZ")
                                   for key in ("created_at", "run_started_at", "updated_at"))
    if not created <= started <= completed:
        raise ValueError("invalid aggregate review run chronology")
    return run["run_number"], created, completed


def check_order(before, after):
    if before[0] >= after[0] or before[2] >= after[1]:
        raise ValueError("aggregate review run order does not establish a prior completed observation")


def gh_json(*arguments):
    result = subprocess.run(["gh", *arguments], capture_output=True, check=True, timeout=40)
    return json.loads(result.stdout)


def get_run(pin):
    route = f'repos/{REPOSITORY}/actions/runs/{pin["runId"]}/attempts/{pin["attempt"]}'
    return check_run(gh_json("api", route), pin)


def git_objects(revision):
    names = [revision + "^{tree}", *(f"{revision}:{path}" for path in PROTOCOL_FILES)]
    values = subprocess.check_output(
        ["git", "--no-replace-objects", "rev-parse", "--verify", names[0]],
        cwd=conformance.REPO, text=True, timeout=15,
    ).strip()
    protocol = subprocess.check_output(
        ["git", "--no-replace-objects", "rev-parse", *names[1:]],
        cwd=conformance.REPO, text=True, timeout=15,
    ).splitlines()
    if len(protocol) != len(PROTOCOL_FILES) or any(not bundle.REVISION.fullmatch(entry) for entry in protocol):
        raise ValueError("aggregate replay protocol objects are unavailable")
    return values, protocol


def read_archive(path, pin):
    data = bundle.read_bounded(path, bundle.ARCHIVE_LIMIT)
    if bundle.digest(data) != pin["archiveSha256"]:
        raise ValueError("aggregate archive does not match the review pin")
    revision = pin["revision"]
    with TemporaryDirectory(prefix="splash-aggregate-review-") as scratch:
        archive = Path(scratch) / ARCHIVE
        archive.write_bytes(data)
        verified = gh_json(
            "attestation", "verify", str(archive), "--repo", REPOSITORY,
            "--cert-identity", CERT, "--signer-digest", revision, "--source-ref", REF, "--source-digest", revision,
            "--predicate-type", PROVENANCE, "--deny-self-hosted-runners", "--format", "json",
        )
        check_attestation(verified, pin)
        return bundle.verify_contents(archive, {"revision": revision, "tree": pin["tree"]}, pin["archiveSha256"])


def applicability(before, after, prior_row, current_row, common_reasons):
    lane = current_row["lane"]
    if current_row["eligibility"]["decision"] != "eligible":
        return "fresh_replay_required", current_row["eligibility"]["reasons"]
    reasons = list(common_reasons)
    if prior_row["candidateStatus"] != "passed":
        reasons.append("prior_literal_not_passed")
    for key, reason in (
        ("baseIdentity", "baseline_capture_changed"), ("candidateIdentity", "candidate_capture_changed"),
        ("filesSha256", "staged_files_changed"), ("outputBytes", "output_budget_changed"),
    ):
        if before[key] != after[key]:
            reasons.append(reason)
    if before["executionInputs"][lane] != after["executionInputs"][lane]:
        reasons.append("execution_inputs_changed")
    if reasons:
        return "fresh_replay_required", reasons
    return "applicable", ["matching_inputs_and_prior_literal_pass"]


def runner_environment(manifest):
    platform = manifest.get("platform")
    if not isinstance(platform, dict):
        return None
    system, machine, image, image_version = (platform.get(key)
                                              for key in ("system", "machine", "runnerImage", "runnerImageVersion"))
    go_version, python_version = manifest.get("goVersion"), manifest.get("pythonVersion")
    if not all(isinstance(item, str) and item for item in (system, machine, image, image_version, go_version, python_version)):
        return None
    arch = {"x86_64": "amd64", "aarch64": "arm64"}.get(machine)
    if (system != "linux" or arch is None or not re.fullmatch(r"go version go\d+\.\d+(?:\.\d+)? linux/" + arch, go_version)
            or not re.fullmatch(r"\d+\.\d+\.\d+", python_version)
            or any(not re.fullmatch(r"[A-Za-z0-9._-]{1,100}", label) for label in (image, image_version))):
        return None
    return system, machine, image, image_version, go_version, python_version


def compare(prior, current, protocol_matches):
    prior_manifest, prior_proposal, prior_report = prior
    current_manifest, current_proposal, current_report = current
    common_reasons = []
    if not protocol_matches:
        common_reasons.append("replay_protocol_changed")
    prior_environment, current_environment = (runner_environment(manifest)
                                              for manifest in (prior_manifest, current_manifest))
    if prior_environment is None or current_environment is None:
        common_reasons.append("runner_environment_unavailable")
    elif prior_environment != current_environment:
        common_reasons.append("runner_environment_changed")
    if prior_proposal["oracleSha256"] != current_proposal["oracleSha256"]:
        common_reasons.append("literal_oracle_changed")

    prior_controls = {control["control"]: control for control in prior_proposal["controls"]}
    current_controls = {control["control"]: control for control in current_proposal["controls"]}
    prior_rows = {(row["control"], row["lane"]): row for row in prior_report["rows"]}
    rows = []
    for row in current_report["rows"]:
        name, lane = row["control"], row["lane"]
        before = prior_rows[(name, lane)]
        status, reasons = applicability(prior_controls[name], current_controls[name], before, row, common_reasons)
        rows.append({"control": name, "lane": lane, "status": status, "reasons": reasons,
                     "priorObservation": before["candidateStatus"], "currentObservation": row["candidateStatus"]})
    return rows


def assess(policy_path, prior_path, current_path):
    policy, policy_digest = load_policy(policy_path)
    prior, current = policy["prior"], policy["current"]
    before_run, after_run = get_run(prior), get_run(current)
    check_order(before_run, after_run)
    before_tree, before_protocol = git_objects(prior["revision"])
    after_tree, after_protocol = git_objects(current["revision"])
    if before_tree != prior["tree"] or after_tree != current["tree"]:
        raise ValueError("aggregate review Git tree does not match its pin")
    before, after = read_archive(prior_path, prior), read_archive(current_path, current)
    if get_run(prior) != before_run or get_run(current) != after_run:
        raise ValueError("aggregate review run metadata changed during assessment")
    rows = compare(before, after, before_protocol == after_protocol)
    return {"schemaVersion": 1, "mode": "shadow", "policySha256": policy_digest, "prior": prior, "current": current,
            "fullReplayRequired": True, "ordinaryFullCIRequired": True, "rows": rows}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--policy", type=Path, required=True)
    parser.add_argument("--prior-archive", type=Path, required=True)
    parser.add_argument("--current-archive", type=Path, required=True)
    args = parser.parse_args()
    try:
        report = assess(args.policy, args.prior_archive, args.current_archive)
    except subprocess.SubprocessError as error:
        parser.exit(1, f"aggregate applicability: trusted Git or GitHub evidence unavailable ({type(error).__name__})\n")
    except (OSError, BadZipFile, KeyError, AttributeError, TypeError, ValueError, RecursionError) as error:
        parser.exit(1, f"aggregate applicability: {error}\n")
    print(json.dumps(report, sort_keys=True))


if __name__ == "__main__":
    main()
