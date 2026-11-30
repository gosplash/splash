"""Bind a fresh protected authority review to the native build of an integration commit."""

import argparse
from contextlib import contextmanager
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import shutil
import sys
from tempfile import TemporaryDirectory
from typing import Optional

from protected_build import BINARY_NAME, create_build, digest_file, load_profile, sha256
from protected_review import (
    COMMIT_ID, ReviewFailure, canonical_json, commit_tree, evaluate, git, load_policy,
    matches, unique_object,
)


REVIEW_REPOSITORY = re.compile(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+")
INTEGRATION_REF = "refs/splash/integration"


def capture_review_input(objects, tree, name, destination):
    mode, kind, object_id = tree.get(name, ("", "", ""))
    if mode not in ("100644", "100755") or kind != "blob" or not matches(COMMIT_ID, object_id):
        raise ReviewFailure("invalid_protected_input")
    target = destination / Path(name).name
    target.write_bytes(git(objects, "cat-file", "blob", object_id))
    return target


def integration_branch(path, objects):
    try:
        config = json.loads(path.read_bytes(), object_pairs_hook=unique_object)
        if (not isinstance(config, dict) or set(config) != {"schemaVersion", "candidateRef"}
                or type(config["schemaVersion"]) is not int or config["schemaVersion"] != 1):
            raise ValueError("invalid integration configuration")
        ref = config["candidateRef"]
        if not isinstance(ref, str) or not ref.startswith("refs/heads/"):
            raise ValueError("expected full branch ref")
        git(objects, "check-ref-format", ref)
    except (ValueError, ReviewFailure) as err:
        raise ReviewFailure("invalid_integration_ref") from err
    return ref


def check_review_build(receipt, review, policy, profile_digest):
    candidate = review["preservation"]["head"]["identity"]
    verification = receipt["verification"]
    if (any(receipt[key] != review[key] for key in ("candidateRepository", "candidateCommit", "baselineCommit"))
            or receipt["sourcePolicySha256"] != review["policySha256"]
            or receipt["buildProfileSha256"] != profile_digest
            or receipt["entry"] != policy["entry"]
            or verification["compilerDigest"] != "sha256:" + review["verifierSha256"]
            or any(verification[key] != candidate[key] for key in ("sourceId", "analysisId"))):
        raise ReviewFailure("review_build_mismatch")


def integration_files(bundle, review, artifact_files):
    names = [*artifact_files, "build-receipt.json", "authority-review.json"]
    if review["verdict"] == "authorized":
        names.extend(("review-request.json", "decision.sig"))
    return {name: "sha256:" + digest_file(bundle / name) for name in names}


def integration_fields(review, policy, profile_digest, review_repository, revision, ref, signer_digest, receipt, files):
    preservation = review["preservation"]
    baseline = preservation["base"]["identity"]
    candidate = preservation["head"]["identity"]
    link = {
        "schemaVersion": 1,
        "verdict": review["verdict"],
        "candidateRepository": review["candidateRepository"],
        "candidateRef": ref,
        "candidateCommit": review["candidateCommit"],
        "candidateAnalysisId": candidate["analysisId"],
        "baselineCommit": review["baselineCommit"],
        "baselineAnalysisId": baseline["analysisId"],
        "reviewRepository": review_repository,
        "reviewRevision": revision,
        "entry": policy["entry"],
        "scope": "modules" if "modules" in policy else "entryClosure",
        "preserve": policy["preserve"],
        "sourcePolicySha256": review["policySha256"],
        "signerPolicySha256": signer_digest,
        "verifierSha256": review["verifierSha256"],
        "contractId": preservation["contractId"],
        "comparisonSha256": sha256(canonical_json(preservation["comparison"])),
        "buildProfileSha256": profile_digest,
        "buildReceiptId": receipt["receiptId"],
        "files": files,
    }
    if "modules" in policy:
        link["modules"] = policy["modules"]
    if review["verdict"] == "authorized":
        link["reviewRequestSha256"] = review["reviewRequestSha256"]
        link["reviewSignatureSha256"] = review["reviewAuthorization"]["signatureSha256"]
        if (files["review-request.json"] != "sha256:" + link["reviewRequestSha256"]
                or files["decision.sig"] != "sha256:" + link["reviewSignatureSha256"]):
            raise ReviewFailure("review_decision_mismatch")
    return link


def link_build(bundle, review, policy, profile_digest, review_repository, revision, ref, signer_digest):
    receipt = json.loads((bundle / "build-receipt.json").read_bytes())
    check_review_build(receipt, review, policy, profile_digest)
    files = integration_files(bundle, review, ("main.go", "go.mod", BINARY_NAME))
    if (files["main.go"] != receipt["goSource"]["digest"]
            or files["go.mod"] != receipt["build"]["moduleFileDigest"]
            or files[BINARY_NAME] != receipt["artifact"]["digest"]
            or (bundle / BINARY_NAME).stat().st_size != receipt["artifact"]["size"]):
        raise ReviewFailure("native_bundle_mismatch")
    link = integration_fields(review, policy, profile_digest, review_repository, revision, ref, signer_digest, receipt, files)
    link["integrationId"] = "splash-integration-v1:sha256:" + sha256(canonical_json(link))
    return link


@dataclass(frozen=True)
class IntegrationStage:
    bundle: Path
    output: Path
    policy_path: Path
    policy: dict
    profile_path: Path
    profile: dict
    profile_digest: str
    ref: str
    signer_digest: str
    review: dict
    request: Path
    signature: Optional[Path]

    def record_review(self):
        (self.bundle / "authority-review.json").write_bytes(canonical_json(self.review))
        if self.review["verdict"] == "authorized":
            self.request.rename(self.bundle / "review-request.json")
            self.signature.rename(self.bundle / "decision.sig")

    def publish(self, link):
        (self.bundle / "integration-receipt.json").write_bytes(canonical_json(link))
        shutil.rmtree(self.policy_path.parent)
        if os.path.lexists(self.output):
            raise ReviewFailure("integration_output_exists")
        self.bundle.rename(self.output)


@contextmanager
def stage_integration(review_objects, revision, review_repository, objects, expected, verifier, output, *,
                      profile_name, load_build_profile):
    if not matches(COMMIT_ID, revision) or not matches(REVIEW_REPOSITORY, review_repository):
        raise ReviewFailure("invalid_protected_revision")
    if not matches(COMMIT_ID, expected):
        raise ReviewFailure("invalid_candidate_commit")
    if os.path.lexists(output):
        raise ReviewFailure("integration_output_exists")
    tree = commit_tree(review_objects, revision)
    candidate = git(objects, "rev-parse", "--verify", INTEGRATION_REF).decode("ascii").strip()
    if candidate != expected:
        raise ReviewFailure("integration_commit_mismatch")

    output = output.absolute()
    with TemporaryDirectory(prefix=".splash-integration-", dir=output.parent) as temporary:
        staging = Path(temporary)
        workspace = staging / "inputs"
        workspace.mkdir()
        policy_path, profile, configuration, signers = (
            capture_review_input(review_objects, tree, name, workspace)
            for name in ("policy.json", profile_name, "integration.json", "allowed_signers")
        )
        ref = integration_branch(configuration, review_objects)
        policy, policy_digest = load_policy(policy_path)
        loaded_profile, profile_digest = load_build_profile(profile)
        signer_digest = digest_file(signers)
        decision = f"decisions/{candidate}.sig"
        signature = capture_review_input(review_objects, tree, decision, workspace) if decision in tree else None
        request = workspace / "review-request.json"
        review = evaluate(policy_path, objects, candidate, verifier, request_path=request,
                          signature=signature, signers=signers)
        if "reason" in review:
            raise ReviewFailure(review["reason"])
        if review["verdict"] == "review_required":
            raise ReviewFailure("integration_review_required")
        if review["verdict"] not in ("preserved", "authorized"):
            raise ReviewFailure("integration_review_indeterminate")
        if review["policySha256"] != policy_digest:
            raise ReviewFailure("review_policy_mismatch")

        yield IntegrationStage(
            bundle=staging / "bundle", output=output, policy_path=policy_path, policy=policy,
            profile_path=profile, profile=loaded_profile, profile_digest=profile_digest,
            ref=ref, signer_digest=signer_digest, review=review, request=request, signature=signature,
        )


def create_integration(review_objects, revision, review_repository, objects, expected, verifier, archive, output):
    with stage_integration(review_objects, revision, review_repository, objects, expected, verifier, output,
                           profile_name="native-build.json", load_build_profile=load_profile) as staged:
        create_build(staged.policy_path, staged.profile_path, objects, expected, verifier, archive, staged.bundle)
        staged.record_review()
        link = link_build(staged.bundle, staged.review, staged.policy, staged.profile_digest,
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
    parser.add_argument("--go-archive", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        create_integration(
            args.review_objects, args.review_revision, args.review_repository, args.objects,
            args.candidate, args.verifier, args.go_archive, args.output,
        )
    except ReviewFailure as failure:
        print(f"integration build failed: {failure.reason}", file=sys.stderr)
        return 1
    except OSError:
        print("integration build failed: input_or_output_unavailable", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
