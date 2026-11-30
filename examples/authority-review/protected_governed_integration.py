"""Link a fresh protected authority review to a governed VM build offline."""

import argparse
import base64
import json
from pathlib import Path
import sys

from protected_build import sha256
from protected_governed_build import (
    ARTIFACT_NAME, MAX_FRAME, RECEIPT_ID_PREFIX, create_governed_build, load_governed_profile,
    validate_governed_emission,
)
from protected_integration import check_review_build, integration_fields, integration_files, stage_integration
from protected_review import ReviewFailure, canonical_json, unique_object


INTEGRATION_ID_PREFIX = "splash-governed-vm-integration-v1:sha256:"
BUILD_RECEIPT_FIELDS = {
    "schemaVersion", "candidateRepository", "candidateCommit", "baselineCommit", "entry",
    "sourcePolicySha256", "buildProfileSha256", "verification", "artifact", "receiptId",
}
MAX_BUILD_RECEIPT = 64 * 1024


def read_build_receipt(path):
    try:
        with path.open("rb") as source:
            raw = source.read(MAX_BUILD_RECEIPT + 1)
        if len(raw) > MAX_BUILD_RECEIPT:
            raise ValueError("build receipt is too large")
        receipt = json.loads(raw, object_pairs_hook=unique_object)
        if (not isinstance(receipt, dict) or set(receipt) != BUILD_RECEIPT_FIELDS
                or type(receipt["schemaVersion"]) is not int or receipt["schemaVersion"] != 1
                or canonical_json(receipt) != raw
                or not isinstance(receipt["verification"], dict)
                or not isinstance(receipt["artifact"], dict)):
            raise ValueError("invalid governed build receipt")
        unsigned = {key: value for key, value in receipt.items() if key != "receiptId"}
        if receipt["receiptId"] != RECEIPT_ID_PREFIX + sha256(canonical_json(unsigned)):
            raise ValueError("invalid governed build receipt identity")
    except (ValueError, RecursionError) as err:
        raise ReviewFailure("invalid_governed_build_receipt") from err
    return receipt, raw


def link_governed_build(bundle, review, policy, profile, profile_digest, review_repository, revision, ref, signer_digest):
    receipt, receipt_raw = read_build_receipt(bundle / "build-receipt.json")
    artifact = receipt["artifact"].copy()
    if artifact.pop("name", None) != ARTIFACT_NAME or "bytes" in artifact:
        raise ReviewFailure("invalid_governed_build_receipt")
    with (bundle / ARTIFACT_NAME).open("rb") as source:
        raw = source.read(MAX_FRAME + 1)
    if len(raw) > MAX_FRAME:
        raise ReviewFailure("governed_bundle_mismatch")
    # Recheck the build's derivation against the fresh authority check and protected profile.
    artifact["bytes"] = base64.b64encode(raw).decode("ascii")
    checked = review["preservation"]["head"]
    validate_governed_emission(
        {"schemaVersion": 1, "verification": receipt["verification"], "artifact": artifact},
        checked, review["verifierSha256"], policy["entry"], profile,
    )
    check_review_build(receipt, review, policy, profile_digest)
    files = integration_files(bundle, review, (ARTIFACT_NAME,))
    if (files[ARTIFACT_NAME] != artifact["digest"]
            or files["build-receipt.json"] != "sha256:" + sha256(receipt_raw)
            or files["authority-review.json"] != "sha256:" + sha256(canonical_json(review))):
        raise ReviewFailure("governed_bundle_mismatch")
    link = integration_fields(review, policy, profile_digest, review_repository, revision, ref, signer_digest, receipt, files)
    link.update(candidateSourceId=checked["identity"]["sourceId"],
                verificationId=receipt["verification"]["verificationId"], artifact=receipt["artifact"])
    link["integrationId"] = INTEGRATION_ID_PREFIX + sha256(canonical_json(link))
    return link


def create_governed_integration(review_objects, revision, review_repository, objects, expected, verifier, output):
    with stage_integration(review_objects, revision, review_repository, objects, expected, verifier, output,
                           profile_name="governed-build.json", load_build_profile=load_governed_profile) as staged:
        create_governed_build(staged.policy_path, staged.profile_path, objects, expected, verifier, staged.bundle)
        staged.record_review()
        link = link_governed_build(staged.bundle, staged.review, staged.policy, staged.profile, staged.profile_digest,
                                   review_repository, revision, staged.ref, staged.signer_digest)
        staged.publish(link)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--review-objects", type=Path, required=True)
    parser.add_argument("--review-revision", required=True)
    parser.add_argument("--review-repository", required=True)
    parser.add_argument("--objects", type=Path, required=True)
    parser.add_argument("--candidate", required=True)
    parser.add_argument("--verifier", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        create_governed_integration(args.review_objects, args.review_revision, args.review_repository, args.objects,
                                    args.candidate, args.verifier, args.output)
    except ReviewFailure as failure:
        print(f"governed integration build failed: {failure.reason}", file=sys.stderr)
        return 1
    except OSError:
        print("governed integration build failed: input_or_output_unavailable", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
