"""Evaluate pinned source objects using inputs from a protected review runner."""

import argparse
import hashlib
import json
from pathlib import Path, PurePosixPath
import re
import subprocess
from tempfile import TemporaryDirectory


COMMIT_ID = re.compile(r"[0-9a-f]{40}")
SHA256 = re.compile(r"[0-9a-f]{64}")
ANALYSIS_ID = re.compile(r"splash-analysis-v1:sha256:[0-9a-f]{64}")
REPOSITORY = re.compile(r"https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+")
POLICY_FIELDS = frozenset((
    "schemaVersion", "candidateRepository", "baselineCommit", "baselineAnalysisId",
    "sourceRoot", "entry", "preserve", "verifierUrl", "verifierSha256",
))


class ReviewFailure(Exception):
    def __init__(self, reason, **evidence):
        super().__init__(reason)
        self.reason = reason
        self.evidence = evidence


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON field")
        result[key] = value
    return result


def literal_path(name):
    if not isinstance(name, str) or not name or "\\" in name or "\0" in name:
        return False
    path = PurePosixPath(name)
    return not path.is_absolute() and bool(path.parts) and ".." not in path.parts and path.as_posix() == name


def matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def load_policy(path):
    try:
        data = path.read_bytes()
        policy = json.loads(data, object_pairs_hook=unique_object)
    except (OSError, ValueError) as err:
        raise ReviewFailure("invalid_policy") from err
    if not isinstance(policy, dict) or set(policy) != POLICY_FIELDS:
        raise ReviewFailure("invalid_policy")
    if type(policy["schemaVersion"]) is not int or policy["schemaVersion"] != 1:
        raise ReviewFailure("invalid_policy")
    root, entry = policy["sourceRoot"], policy["entry"]
    if not literal_path(root) or not literal_path(entry) or not is_source(root, entry):
        raise ReviewFailure("invalid_policy")
    if (not matches(REPOSITORY, policy["candidateRepository"])
            or not matches(COMMIT_ID, policy["baselineCommit"])
            or not matches(ANALYSIS_ID, policy["baselineAnalysisId"])
            or not matches(SHA256, policy["verifierSha256"])
            or not isinstance(policy["verifierUrl"], str)
            or not policy["verifierUrl"].startswith("https://")):
        raise ReviewFailure("invalid_policy")
    properties = policy["preserve"]
    if (not isinstance(properties, list) or not properties
            or any(not isinstance(name, str) or not name for name in properties)
            or len(set(properties)) != len(properties)):
        raise ReviewFailure("invalid_policy")
    return policy, hashlib.sha256(data).hexdigest()


def is_source(root, path):
    return path.startswith(root + "/") and path.endswith(".splash")


def git(objects, *args):
    completed = subprocess.run(
        ["git", "--no-replace-objects", "--git-dir", objects, *args],
        stdin=subprocess.DEVNULL, capture_output=True,
    )
    if completed.returncode:
        raise ReviewFailure("git_input_unavailable")
    return completed.stdout


def commit_tree(objects, revision):
    if git(objects, "cat-file", "-t", revision) != b"commit\n":
        raise ReviewFailure("invalid_commit")
    result = {}
    try:
        for row in git(objects, "ls-tree", "-r", "-z", "--full-tree", revision).split(b"\0"):
            if not row:
                continue
            metadata, path = row.split(b"\t", 1)
            mode, kind, object_id = metadata.decode("ascii").split()
            name = path.decode("utf-8")
            if not literal_path(name) or name in result:
                raise ReviewFailure("invalid_tree")
            result[name] = (mode, kind, object_id)
    except ValueError as err:
        raise ReviewFailure("invalid_tree") from err
    return result


def write_snapshot(objects, tree, destination, source_root):
    for name, (mode, kind, object_id) in tree.items():
        if not is_source(source_root, name):
            continue
        if mode not in ("100644", "100755") or kind != "blob" or not matches(COMMIT_ID, object_id):
            raise ReviewFailure("nonregular_source", paths=[name])
        target = destination / name
        target.parent.mkdir(parents=True, exist_ok=True)
        with target.open("xb") as output:
            output.write(git(objects, "cat-file", "blob", object_id))


def invoke(verifier, *args):
    complete = subprocess.run([verifier, *args], stdin=subprocess.DEVNULL, capture_output=True)
    try:
        result = json.loads(complete.stdout, object_pairs_hook=unique_object)
    except ValueError as err:
        raise ReviewFailure("invalid_verifier_result") from err
    if not isinstance(result, dict) or complete.stderr:
        raise ReviewFailure("invalid_verifier_result")
    return complete.returncode, result


def check(verifier, entry, side):
    status, result = invoke(verifier, "check", entry, "--json")
    if status or result.get("schemaVersion") != 1 or result.get("verdict") != "verified":
        raise ReviewFailure("unverified_capture", side=side, check=result)
    identity = result.get("identity")
    if not isinstance(identity, dict) or not matches(ANALYSIS_ID, identity.get("analysisId")):
        raise ReviewFailure("invalid_verifier_result")
    return identity["analysisId"]


def check_preserved_result(result, contract_bytes, baseline_id, candidate_id, properties):
    digest = "splash-preservation-contract-v1:sha256:" + hashlib.sha256(contract_bytes).hexdigest()
    comparison = result.get("comparison")
    if result.get("contractId") != digest or not isinstance(comparison, dict):
        raise ReviewFailure("invalid_verifier_result")
    for side, expected in (("base", baseline_id), ("head", candidate_id)):
        check_report = result.get(side)
        identity = check_report.get("identity") if isinstance(check_report, dict) else None
        if (not isinstance(identity, dict) or identity.get("analysisId") != expected
                or check_report.get("verdict") != "verified"):
            raise ReviewFailure("invalid_verifier_result")
    rows = result.get("properties")
    if not isinstance(rows, list) or len(rows) != len(properties):
        raise ReviewFailure("invalid_verifier_result")
    for row, name in zip(rows, properties):
        if (not isinstance(row, dict) or row.get("property") != name
                or row.get("status") != "unchanged" or row.get("complete") is not True):
            raise ReviewFailure("invalid_verifier_result")
        detail = comparison.get(name)
        if (not isinstance(detail, dict) or detail.get("status") != "unchanged"
                or detail.get("complete", True) is not True or detail.get("changes") != []):
            raise ReviewFailure("invalid_verifier_result")


def evaluate(policy_path, objects, candidate, binary):
    report = {"schemaVersion": 1, "verdict": "indeterminate"}
    try:
        policy, policy_digest = load_policy(policy_path)
        if not matches(COMMIT_ID, candidate):
            raise ReviewFailure("invalid_candidate_commit")
        report.update(
            candidateRepository=policy["candidateRepository"], candidateCommit=candidate,
            baselineCommit=policy["baselineCommit"], policySha256=policy_digest,
        )
        verifier_bytes = binary.read_bytes()
        digest = hashlib.sha256(verifier_bytes).hexdigest()
        if digest != policy["verifierSha256"]:
            raise ReviewFailure("verifier_digest_mismatch")
        report["verifierSha256"] = digest
        baseline_tree = commit_tree(objects, policy["baselineCommit"])
        candidate_tree = commit_tree(objects, candidate)
        source_root, entry = policy["sourceRoot"], policy["entry"]
        outside = sorted(name for name in baseline_tree.keys() | candidate_tree.keys()
                         if baseline_tree.get(name) != candidate_tree.get(name) and not is_source(source_root, name))
        if outside:
            raise ReviewFailure("out_of_scope_change", paths=outside)
        if entry not in baseline_tree or entry not in candidate_tree:
            raise ReviewFailure("missing_entry")

        with TemporaryDirectory(prefix="splash-authority-review-") as temporary:
            workspace = Path(temporary)
            verifier = workspace / "splash"
            verifier.write_bytes(verifier_bytes)
            verifier.chmod(0o500)
            before, after = workspace / "base", workspace / "head"
            write_snapshot(objects, baseline_tree, before, source_root)
            write_snapshot(objects, candidate_tree, after, source_root)
            baseline_id = check(verifier, before / entry, "baseline")
            if baseline_id != policy["baselineAnalysisId"]:
                raise ReviewFailure("baseline_identity_mismatch")
            candidate_id = check(verifier, after / entry, "candidate")
            contract = workspace / "contract.json"
            contract_bytes = json.dumps({
                "schemaVersion": 1, "scope": "entryClosure",
                "baseAnalysisId": baseline_id, "headAnalysisId": candidate_id,
                "preserve": policy["preserve"],
            }).encode("utf-8")
            contract.write_bytes(contract_bytes)
            status, result = invoke(
                verifier, "authority", "preserve", before / entry, after / entry,
                "--contract", contract, "--json",
            )
            verdict = result.get("verdict")
            if result.get("schemaVersion") != 1 or (status, verdict) not in (
                (0, "preserved"), (1, "review_required"), (1, "indeterminate"),
            ):
                raise ReviewFailure("invalid_verifier_result")
            if verdict == "preserved":
                check_preserved_result(result, contract_bytes, baseline_id, candidate_id, policy["preserve"])
        report.update(verdict=verdict, preservation=result)
    except ReviewFailure as failure:
        report.update(reason=failure.reason, **failure.evidence)
    except OSError:
        report["reason"] = "review_input_unavailable"
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--policy", type=Path, required=True)
    parser.add_argument("--objects", type=Path, required=True)
    parser.add_argument("--candidate", required=True)
    parser.add_argument("--verifier", type=Path, required=True)
    args = parser.parse_args()
    report = evaluate(args.policy, args.objects, args.candidate, args.verifier)
    print(json.dumps(report, separators=(",", ":")))
    return 0 if report["verdict"] == "preserved" else 1


if __name__ == "__main__":
    raise SystemExit(main())
