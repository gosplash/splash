"""Authenticate and verify one governed bundle from the protected GitHub workflow."""

from dataclasses import dataclass
from pathlib import Path
from tempfile import TemporaryDirectory

from governed_promotion_evidence import FILE_LIMITS, REQUIRED_FILES, VerifiedGovernedBundle, verify_governed_bundle
from promotion_evidence import unpack_archive
from protected_build import digest_file
from protected_promotion import GitHub, authenticate_run, authenticate_run_artifact, current_candidate
from protected_review import COMMIT_ID, ReviewFailure, matches


INTEGRATION_WORKFLOW = ".github/workflows/governed-integration-build.yml"
INTEGRATION_ARTIFACT = "splash-governed-integration-build"
MAX_ARCHIVE = sum(FILE_LIMITS.values()) + 64 * 1024


@dataclass(frozen=True)
class HostedGovernedEvidence:
    bundle: VerifiedGovernedBundle
    candidate: str
    run_id: int
    artifact_id: int
    archive_route: str
    archive_digest: str
    archive_size: int


def authenticate_governed_artifact(provider, policy, run_id, artifact_id):
    authenticate_run(provider, policy, run_id, INTEGRATION_WORKFLOW)
    route, artifact = authenticate_run_artifact(provider, policy, run_id, artifact_id, INTEGRATION_ARTIFACT, MAX_ARCHIVE)
    return route, artifact["digest"], artifact["size_in_bytes"]


def check_governed_freshness(policy, evidence, *, provider=None):
    """Recheck the protected refs and exact artifact origin before publishing."""
    if provider is None:
        provider = GitHub()
    if current_candidate(provider, policy) != evidence.candidate:
        raise ReviewFailure("candidate_advanced")
    current = authenticate_governed_artifact(provider, policy, evidence.run_id, evidence.artifact_id)
    if current != (evidence.archive_route, evidence.archive_digest, evidence.archive_size):
        raise ReviewFailure("artifact_metadata_mismatch")
    return True


def collect_governed_evidence(policy, candidate, run_id, artifact_id, *, provider=None):
    """Capture an authenticated, verified byte snapshot for a trusted candidate pin."""
    if not matches(COMMIT_ID, candidate):
        raise ReviewFailure("invalid_candidate_commit")
    if any(type(value) is not int or value <= 0 for value in (run_id, artifact_id)):
        raise ReviewFailure("invalid_evidence_selector")
    if provider is None:
        provider = GitHub()
    if current_candidate(provider, policy) != candidate:
        raise ReviewFailure("candidate_advanced")
    route, digest, size = authenticate_governed_artifact(provider, policy, run_id, artifact_id)
    with TemporaryDirectory(prefix="splash-hosted-governed-") as directory:
        workspace = Path(directory)
        review_objects = provider.capture_review(policy, workspace)
        archive = workspace / "artifact.zip"
        provider.download(route + "/zip", archive, limit=size)
        if archive.stat().st_size != size or "sha256:" + digest_file(archive) != digest:
            raise ReviewFailure("artifact_archive_mismatch")
        bundle = workspace / "bundle"
        bundle.mkdir()
        unpack_archive(archive, bundle, required_files=REQUIRED_FILES, file_limits=FILE_LIMITS)
        verified = verify_governed_bundle(bundle, policy, candidate, review_objects)
    evidence = HostedGovernedEvidence(verified, candidate, run_id, artifact_id, route, digest, size)
    check_governed_freshness(policy, evidence, provider=provider)
    return evidence
