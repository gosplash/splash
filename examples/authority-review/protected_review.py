"""Evaluate pinned source objects using inputs from a protected review runner."""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import stat
import subprocess
from tempfile import TemporaryDirectory


COMMIT_ID = re.compile(r"[0-9a-f]{40}")
SHA256 = re.compile(r"[0-9a-f]{64}")
ANALYSIS_ID = re.compile(r"splash-analysis-v1:sha256:[0-9a-f]{64}")
REPOSITORY = re.compile(r"https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+")
REVIEW_PRINCIPAL = "splash-authority-review"
REVIEW_NAMESPACE = "authority-review@gosplash.dev"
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


def read_regular(path, limit):
    # Evidence files must not follow symlinks or wait on nonregular endpoints.
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as source:
        info = os.fstat(source.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > limit:
            raise ValueError("expected bounded regular file")
        data = source.read(limit + 1)
        if len(data) != info.st_size or len(data) > limit:
            raise ValueError("file changed during read")
        return data


def load_policy(path):
    try:
        data = path.read_bytes()
        policy = json.loads(data, object_pairs_hook=unique_object)
    except (OSError, ValueError) as err:
        raise ReviewFailure("invalid_policy") from err
    if not isinstance(policy, dict):
        raise ReviewFailure("invalid_policy")
    version = policy.get("schemaVersion")
    if type(version) is not int or version not in (1, 2):
        raise ReviewFailure("invalid_policy")
    expected_fields = POLICY_FIELDS if version == 1 else POLICY_FIELDS | {"modules"}
    if set(policy) != expected_fields:
        raise ReviewFailure("invalid_policy")
    if version == 2:
        validate_modules(policy["modules"])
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


def validate_modules(modules):
    if not isinstance(modules, list) or not modules:
        raise ReviewFailure("invalid_policy")
    seen = set()
    for module in modules:
        if (not isinstance(module, dict) or set(module) != {"path", "module"}
                or not literal_path(module["path"])
                or not isinstance(module["module"], str) or not module["module"]):
            raise ReviewFailure("invalid_policy")
        identity = (module["path"], module["module"])
        if identity in seen:
            raise ReviewFailure("invalid_policy")
        seen.add(identity)


def is_source(root, path):
    return path.startswith(root + "/") and path.endswith(".splash")


def git(objects, *args, env=None):
    completed = subprocess.run(
        ["git", "--no-replace-objects", "--git-dir", objects, *args],
        stdin=subprocess.DEVNULL, capture_output=True, env=env,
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


def invoke(verifier, *args, failure_reason=None):
    complete = subprocess.run([verifier, *args], stdin=subprocess.DEVNULL, capture_output=True)
    if complete.returncode and failure_reason is not None:
        raise ReviewFailure(failure_reason)
    try:
        result = json.loads(complete.stdout, object_pairs_hook=unique_object)
    except ValueError as err:
        raise ReviewFailure("invalid_verifier_result") from err
    if not isinstance(result, dict) or complete.stderr:
        raise ReviewFailure("invalid_verifier_result")
    return complete.returncode, result


def check_capture(verifier, entry, side):
    status, result = invoke(verifier, "check", entry, "--json")
    if status or result.get("schemaVersion") != 1 or result.get("verdict") != "verified":
        raise ReviewFailure("unverified_capture", side=side, check=result)
    identity = result.get("identity")
    if not isinstance(identity, dict) or not matches(ANALYSIS_ID, identity.get("analysisId")):
        raise ReviewFailure("invalid_verifier_result")
    return result


def check(verifier, entry, side):
    return check_capture(verifier, entry, side)["identity"]["analysisId"]


def preservation_contract(policy, baseline_id, candidate_id):
    contract = {
        "schemaVersion": policy["schemaVersion"], "scope": "entryClosure",
        "baseAnalysisId": baseline_id, "headAnalysisId": candidate_id,
        "preserve": policy["preserve"],
    }
    if "modules" in policy:
        contract.update(scope="modules", modules=policy["modules"])
    return contract


def check_complete_result(result, contract, contract_bytes):
    digest = f"splash-preservation-contract-v{contract['schemaVersion']}:sha256:" + hashlib.sha256(contract_bytes).hexdigest()
    comparison = result.get("comparison")
    if result.get("contractId") != digest or not isinstance(comparison, dict):
        raise ReviewFailure("invalid_verifier_result")
    for side, expected in (("base", contract["baseAnalysisId"]), ("head", contract["headAnalysisId"])):
        check_report = result.get(side)
        identity = check_report.get("identity") if isinstance(check_report, dict) else None
        if (not isinstance(identity, dict) or identity.get("analysisId") != expected
                or check_report.get("verdict") != "verified"):
            raise ReviewFailure("invalid_verifier_result")
    if "modules" in contract:
        checked_modules = result.get("modules")
        if not isinstance(checked_modules, list) or len(checked_modules) != len(contract["modules"]):
            raise ReviewFailure("invalid_verifier_result")
        for module, expected in zip(checked_modules, contract["modules"]):
            if (not isinstance(module, dict) or module.get("module") != expected
                    or module.get("basePresent") is not True or module.get("headPresent") is not True):
                raise ReviewFailure("invalid_verifier_result")
    elif "modules" in result:
        raise ReviewFailure("invalid_verifier_result")
    rows = result.get("properties")
    properties = contract["preserve"]
    if not isinstance(rows, list) or len(rows) != len(properties):
        raise ReviewFailure("invalid_verifier_result")
    changes = {}
    for row, name in zip(rows, properties):
        if (not isinstance(row, dict) or row.get("property") != name
                or row.get("status") not in ("unchanged", "changed") or row.get("complete") is not True):
            raise ReviewFailure("invalid_verifier_result")
        detail = comparison.get(name)
        status = row["status"]
        if (not isinstance(detail, dict) or detail.get("status") != status
                or detail.get("complete", True) is not True or not isinstance(detail.get("changes"), list)
                or bool(detail["changes"]) != (status == "changed")):
            raise ReviewFailure("invalid_verifier_result")
        if status == "changed":
            changes[name] = detail
    if bool(changes) != (result["verdict"] == "review_required"):
        raise ReviewFailure("invalid_verifier_result")
    return changes


def canonical_json(value):
    return (json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True) + "\n").encode("ascii")


def review_request(report, changes):
    result = report["preservation"]
    payload = {
        "schemaVersion": 1,
        "decision": "authorize",
        "candidateRepository": report["candidateRepository"],
        "baselineCommit": report["baselineCommit"],
        "candidateCommit": report["candidateCommit"],
        "policySha256": report["policySha256"],
        "verifierSha256": report["verifierSha256"],
        "baselineAnalysisId": result["base"]["identity"]["analysisId"],
        "candidateAnalysisId": result["head"]["identity"]["analysisId"],
        "contractId": result["contractId"],
        "comparisonSha256": hashlib.sha256(canonical_json(result["comparison"])).hexdigest(),
        "authorizedChanges": changes,
    }
    if "modules" in result:
        payload["modules"] = [row["module"] for row in result["modules"]]
    return canonical_json(payload)


def verify_review_signature(request, signature, signers):
    signature_bytes = signature.read_bytes()
    with TemporaryDirectory(prefix="splash-review-signature-") as temporary:
        captured_signature = Path(temporary) / "decision.sig"
        captured_signature.write_bytes(signature_bytes)
        verified = subprocess.run(
            ["ssh-keygen", "-Y", "verify", "-f", signers, "-I", REVIEW_PRINCIPAL,
             "-n", REVIEW_NAMESPACE, "-s", captured_signature],
            input=request, capture_output=True,
        )
    if verified.returncode:
        raise ReviewFailure("invalid_review_signature")
    return {
        "principal": REVIEW_PRINCIPAL,
        "signatureSha256": hashlib.sha256(signature_bytes).hexdigest(),
    }


def review_source_trees(objects, policy, candidate):
    baseline_tree = commit_tree(objects, policy["baselineCommit"])
    candidate_tree = commit_tree(objects, candidate)
    source_root, entry = policy["sourceRoot"], policy["entry"]
    outside = sorted(name for name in baseline_tree.keys() | candidate_tree.keys()
                     if baseline_tree.get(name) != candidate_tree.get(name) and not is_source(source_root, name))
    if outside:
        raise ReviewFailure("out_of_scope_change", paths=outside)
    if entry not in baseline_tree or entry not in candidate_tree:
        raise ReviewFailure("missing_entry")
    return baseline_tree, candidate_tree


def evaluate(policy_path, objects, candidate, binary, *, request_path=None, signature=None, signers=None):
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
        baseline_tree, candidate_tree = review_source_trees(objects, policy, candidate)
        source_root, entry = policy["sourceRoot"], policy["entry"]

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
            contract_path = workspace / "contract.json"
            contract = preservation_contract(policy, baseline_id, candidate_id)
            contract_bytes = json.dumps(contract).encode("utf-8")
            contract_path.write_bytes(contract_bytes)
            status, result = invoke(
                verifier, "authority", "preserve", before / entry, after / entry,
                "--contract", contract_path, "--json",
            )
            verdict = result.get("verdict")
            if result.get("schemaVersion") != 1 or (status, verdict) not in (
                (0, "preserved"), (1, "review_required"), (1, "indeterminate"),
            ):
                raise ReviewFailure("invalid_verifier_result")
            if verdict != "indeterminate":
                changes = check_complete_result(result, contract, contract_bytes)
        report.update(verdict=verdict, preservation=result)
        if verdict == "review_required":
            request = review_request(report, changes)
            report["reviewRequestSha256"] = hashlib.sha256(request).hexdigest()
            if request_path is not None:
                with request_path.open("xb") as output:
                    output.write(request)
            if signature is not None:
                authorization = verify_review_signature(request, signature, signers)
                report.update(verdict="authorized", reviewAuthorization=authorization)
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
    parser.add_argument("--review-request", type=Path)
    parser.add_argument("--review-signature", type=Path)
    parser.add_argument("--allowed-signers", type=Path)
    args = parser.parse_args()
    if (args.review_signature is None) != (args.allowed_signers is None):
        parser.error("--review-signature and --allowed-signers are required together")
    report = evaluate(
        args.policy, args.objects, args.candidate, args.verifier,
        request_path=args.review_request, signature=args.review_signature, signers=args.allowed_signers,
    )
    print(json.dumps(report, separators=(",", ":")))
    return 0 if report["verdict"] in ("preserved", "authorized") else 1


if __name__ == "__main__":
    raise SystemExit(main())
