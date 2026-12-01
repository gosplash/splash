"""Verify retained aggregate evidence from a pinned protected reviewer run."""

import argparse
from io import BytesIO
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

from promotion_evidence import read_object, unpack_archive
from protected_aggregate_shadow import (
    ARCHIVE_LIMIT, POLICY, PUBLISHER, PUBLISHER_ID, PUBLISHER_REF, PUBLISHER_URL, REPORT_LIMIT, SIDES,
    WORKFLOW, check_report, load_policy, positive_integer, verify_review_context,
)
from protected_build import sha256
from protected_closed_vm import capture_blob, exact_tree
from protected_integration import REVIEW_REPOSITORY
from protected_promotion import DIGEST, GitHub, authenticate_run, authenticate_run_artifact, current_candidate
from protected_review import COMMIT_ID, SHA256, ReviewFailure, canonical_json, matches, read_regular

ARTIFACT = "splash-protected-aggregate-shadow"
ORIGIN_FIELDS = {"schemaVersion", "reviewRepository", "reviewRepositoryId", "reviewBranch", "reviewRevision",
                 "workflowId", "runId", "artifactId", "archiveSha256"}
POLICY_LIMIT = 4096
RECEIPT = "review-receipt.json"
LIMITS = {POLICY: POLICY_LIMIT, "comparison.json": POLICY_LIMIT, "assessment.json": REPORT_LIMIT,
          "prior.zip": ARCHIVE_LIMIT, "current.zip": ARCHIVE_LIMIT, RECEIPT: 8192}
ARCHIVE_SIZE = sum(LIMITS.values()) + 64 * 1024


def load_origin(path):
    raw = read_regular(path, POLICY_LIMIT)
    origin = read_object(raw)
    if (set(origin) != ORIGIN_FIELDS or type(origin["schemaVersion"]) is not int or origin["schemaVersion"] != 1
            or not matches(REVIEW_REPOSITORY, origin["reviewRepository"])
            or origin["reviewRepository"].lower() == PUBLISHER
            or origin["reviewRepositoryId"] == PUBLISHER_ID
            or not isinstance(origin["reviewBranch"], str) or not 0 < len(origin["reviewBranch"]) <= 240
            or not matches(COMMIT_ID, origin["reviewRevision"]) or not matches(SHA256, origin["archiveSha256"])
            or any(not positive_integer(origin[field]) for field in ("reviewRepositoryId", "workflowId", "runId", "artifactId"))):
        raise ReviewFailure("invalid_aggregate_review_origin")
    return origin, sha256(raw)


def reviewer_context(origin):
    return {"repository": origin["reviewRepository"], "repositoryId": origin["reviewRepositoryId"],
            "branch": origin["reviewBranch"], "revision": origin["reviewRevision"], "workflow": WORKFLOW,
            "workflowId": origin["workflowId"], "run": {"id": origin["runId"], "attempt": 1}}


def capture_policy(provider, origin, workspace):
    objects = provider.capture_review(origin, workspace)
    tree = exact_tree(objects, origin["reviewRevision"])
    _, raw = capture_blob(objects, tree, POLICY, POLICY_LIMIT)
    if raw is None:
        raise ReviewFailure("aggregate_review_policy_unavailable")
    return raw


def check_candidate(provider, origin, policy, candidate):
    pin = policy["comparison"]["current"]
    ref = pin.get("sourceRef", "refs/heads/" + PUBLISHER_REF)
    context = {**origin, "candidateRepository": PUBLISHER_URL, "candidateRepositoryId": PUBLISHER_ID, "candidateRef": ref}
    if pin["revision"] != candidate or current_candidate(provider, context) != candidate:
        raise ReviewFailure("candidate_advanced")
    return ref


def archive_identity(provider, origin):
    run_id, artifact_id = origin["runId"], origin["artifactId"]
    authenticate_run(provider, origin, run_id, WORKFLOW, f"{WORKFLOW}@{origin['reviewBranch']}",
                     exact_first_attempt=True)
    route, artifact = authenticate_run_artifact(provider, origin, run_id, artifact_id, ARTIFACT, ARCHIVE_SIZE)
    if artifact["digest"] != "sha256:" + origin["archiveSha256"]:
        raise ReviewFailure("review_archive_digest_mismatch")
    return route, artifact["size_in_bytes"]


def verify_retained(bundle, origin, raw_policy, policy):
    files = {name: read_regular(bundle / name, limit) for name, limit in LIMITS.items() if name != RECEIPT}
    comparison = canonical_json(policy["comparison"])
    prospective = policy.get("currentPreparation") is True
    mode = "prospective" if prospective else "shadow"
    if files[POLICY] != raw_policy or files["comparison.json"] != comparison:
        raise ReviewFailure("retained_review_policy_mismatch")
    for side in SIDES:
        if sha256(files[f"{side}.zip"]) != policy["comparison"][side]["archiveSha256"]:
            raise ReviewFailure("retained_producer_archive_mismatch")

    receipt_bytes = read_regular(bundle / RECEIPT, LIMITS[RECEIPT])
    receipt = read_object(receipt_bytes)
    producer = receipt.get("producerArtifacts")
    if (canonical_json(receipt) != receipt_bytes
            or set(receipt) != {"schemaVersion", "mode", "review", "assessor", "producerArtifacts", "filesSha256",
                         "fullReplayRequired", "ordinaryFullCIRequired"}
            or type(receipt["schemaVersion"]) is not int or receipt["schemaVersion"] != 1 or receipt["mode"] != mode
            or receipt["review"] != reviewer_context(origin) or receipt["assessor"] != policy["assessor"]
            or receipt["fullReplayRequired"] is not True or receipt["ordinaryFullCIRequired"] is not True
            or receipt["filesSha256"] != {name: sha256(data) for name, data in files.items()}
            or not isinstance(producer, dict) or set(producer) != set(SIDES)
            or any(set(producer[side]) != {"id", "wrapperSha256"}
                   or producer[side]["id"] != policy["artifactIds"][side]
                   or not matches(DIGEST, producer[side]["wrapperSha256"]) for side in SIDES)):
        raise ReviewFailure("aggregate_review_receipt_mismatch")

    report = read_object(files["assessment.json"])
    check_report(report, policy["comparison"], sha256(comparison), current_preparation=prospective)
    return report, sha256(receipt_bytes)


def collect(origin_path, candidate, *, provider=None):
    if not matches(COMMIT_ID, candidate):
        raise ReviewFailure("invalid_candidate_commit")
    origin, origin_digest = load_origin(origin_path)
    provider = GitHub() if provider is None else provider
    verify_review_context(reviewer_context(origin), provider)
    with TemporaryDirectory(prefix="splash-aggregate-readback-") as scratch:
        root = Path(scratch)
        raw_policy = capture_policy(provider, origin, root)
        policy = load_policy(raw_policy)
        candidate_ref = check_candidate(provider, origin, policy, candidate)
        route, size = archive_identity(provider, origin)
        archive = root / "review.zip"
        provider.download(route + "/zip", archive, limit=size)
        raw = read_regular(archive, size)
        if len(raw) != size or sha256(raw) != origin["archiveSha256"]:
            raise ReviewFailure("review_archive_digest_mismatch")
        bundle = root / "bundle"
        bundle.mkdir()
        unpack_archive(BytesIO(raw), bundle, required_files=set(LIMITS), file_limits=LIMITS, optional_files=set())
        report, receipt_digest = verify_retained(bundle, origin, raw_policy, policy)
    check_candidate(provider, origin, policy, candidate)
    if archive_identity(provider, origin) != (route, size):
        raise ReviewFailure("review_archive_metadata_changed")
    return {"schemaVersion": 1, "review": reviewer_context(origin), "candidate": candidate,
            "candidateRef": candidate_ref, "originPolicySha256": origin_digest, "reviewPolicySha256": sha256(raw_policy),
            "archiveSha256": origin["archiveSha256"], "reviewReceiptSha256": receipt_digest,
            "fullReplayRequired": True, "ordinaryFullCIRequired": True, "assessment": report}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--origin", type=Path, required=True)
    parser.add_argument("--candidate", required=True)
    args = parser.parse_args()
    try:
        print(canonical_json(collect(args.origin, args.candidate)).decode("utf-8"))
    except ReviewFailure as error:
        parser.exit(1, f"protected aggregate readback: {error.reason}\n")
    except (KeyError, OSError, TypeError, ValueError, RecursionError, subprocess.SubprocessError):
        parser.exit(1, "protected aggregate readback: reviewer evidence unavailable\n")


if __name__ == "__main__":
    main()
