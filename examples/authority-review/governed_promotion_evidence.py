"""Verify a local governed integration bundle against trusted expected identities."""

from dataclasses import dataclass
import os
from pathlib import Path
from tempfile import TemporaryDirectory

from promotion_evidence import DECISION_FILES, validate_review
from protected_build import digest_file
from protected_governed_build import ARTIFACT_NAME, MAX_FRAME, load_governed_profile
from protected_governed_integration import MAX_BUILD_RECEIPT, link_governed_build
from protected_integration import REVIEW_REPOSITORY, capture_review_input, integration_branch
from protected_review import COMMIT_ID, REPOSITORY, ReviewFailure, canonical_json, commit_tree, load_policy, matches, read_regular


REQUIRED_FILES = {ARTIFACT_NAME, "build-receipt.json", "authority-review.json", "integration-receipt.json"}
FILE_LIMITS = {
    ARTIFACT_NAME: MAX_FRAME,
    "build-receipt.json": MAX_BUILD_RECEIPT,
    "authority-review.json": 1024 * 1024,
    "integration-receipt.json": 1024 * 1024,
    "review-request.json": 1024 * 1024,
    "decision.sig": 16 * 1024,
}


@dataclass(frozen=True)
class VerifiedGovernedBundle:
    link: dict
    artifact_bytes: bytes


def capture_bundle(bundle, staged):
    names = set()
    with os.scandir(bundle) as members:
        for member in members:
            if member.name not in FILE_LIMITS:
                raise ReviewFailure("invalid_bundle_inventory")
            names.add(member.name)
    if names not in (REQUIRED_FILES, REQUIRED_FILES | DECISION_FILES):
        raise ReviewFailure("invalid_bundle_inventory")
    files = {}
    for name in sorted(names):
        try:
            files[name] = read_regular(bundle / name, FILE_LIMITS[name])
        except (OSError, ValueError) as err:
            raise ReviewFailure("invalid_bundle_member") from err
    staged.mkdir()
    for name, data in files.items():
        (staged / name).write_bytes(data)
    return files[ARTIFACT_NAME]


def verify_governed_bundle(bundle, config, candidate, review_objects):
    """Check the bounded bundle using caller-pinned expected reviewer and candidate identities."""
    if (not isinstance(config, dict)
            or not matches(REVIEW_REPOSITORY, config.get("reviewRepository"))
            or not matches(COMMIT_ID, config.get("reviewRevision"))
            or not matches(REPOSITORY, config.get("candidateRepository"))
            or not isinstance(config.get("candidateRef"), str)
            or not config["candidateRef"].startswith("refs/heads/")
            or not matches(COMMIT_ID, candidate)):
        raise ReviewFailure("invalid_governed_verification_context")

    revision = config["reviewRevision"]
    try:
        with TemporaryDirectory(prefix="splash-verify-governed-") as directory:
            workspace = Path(directory)
            controls = workspace / "controls"
            controls.mkdir()
            tree = commit_tree(review_objects, revision)
            policy_path, profile_path, integration_path, signers = (
                capture_review_input(review_objects, tree, name, controls)
                for name in ("policy.json", "governed-build.json", "integration.json", "allowed_signers")
            )
            policy, policy_digest = load_policy(policy_path)
            profile, profile_digest = load_governed_profile(profile_path)
            ref = integration_branch(integration_path, review_objects)
            if policy["candidateRepository"] != config["candidateRepository"] or ref != config["candidateRef"]:
                raise ReviewFailure("protected_integration_input_mismatch")

            staged = workspace / "bundle"
            artifact_bytes = capture_bundle(bundle, staged)
            review = validate_review(staged, policy, policy_digest, candidate, review_objects, tree, controls, signers)
            link = link_governed_build(staged, review, policy, profile, profile_digest, config["reviewRepository"],
                                       revision, ref, digest_file(signers))
            if (staged / "integration-receipt.json").read_bytes() != canonical_json(link):
                raise ReviewFailure("integration_receipt_mismatch")
            return VerifiedGovernedBundle(link=link, artifact_bytes=artifact_bytes)
    except (AttributeError, KeyError, RecursionError, TypeError, ValueError) as err:
        raise ReviewFailure("invalid_bundle_evidence") from err
    except OSError as err:
        raise ReviewFailure("governed_verification_input_unavailable") from err
