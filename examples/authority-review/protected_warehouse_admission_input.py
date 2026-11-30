"""Collect the immutable Warehouse host input from one authenticated promotion run."""

import base64
from dataclasses import dataclass
from io import BytesIO
from pathlib import Path
from tempfile import TemporaryDirectory

from promotion_evidence import read_object, unpack_archive
from protected_build import sha256
from protected_governed_build import MAX_FRAME
from protected_governed_hosted_evidence import snapshot_origin_policy
from protected_hosted_warehouse_promotion import (
    CANDIDATE_FIELDS, HOSTED_RECEIPT, MAX_LOCAL_RECEIPT_BYTES, PROMOTION_FIELDS,
    check_promotion_state, pin_policy, promotion_review_policy,
)
from protected_promotion import GitHub, authenticate_run, authenticate_run_artifact, current_candidate
from protected_review import ReviewFailure, canonical_json, read_regular
from protected_warehouse_staging import LOCAL_RECEIPT, SELECTIONS


WORKFLOW = ".github/workflows/governed-warehouse-promotion.yml"
ARTIFACT = "splash-promoted-warehouse"
ENVELOPE_FILES = {"hostedReceipt": HOSTED_RECEIPT, "localReceipt": LOCAL_RECEIPT,
                  **{role: f"{role}.spb" for role in SELECTIONS}}
FILE_LIMITS = {HOSTED_RECEIPT: 64 * 1024, LOCAL_RECEIPT: MAX_LOCAL_RECEIPT_BYTES,
               **{f"{role}.spb": MAX_FRAME for role in SELECTIONS}}
REQUIRED_FILES = frozenset(FILE_LIMITS)
MAX_ARCHIVE = sum(FILE_LIMITS.values()) + 64 * 1024


@dataclass(frozen=True)
class WarehouseAdmissionInput:
    envelope: bytes
    receipt_sha256: str


def validate_promotion_receipt(files, policy, origin_digests):
    receipt = read_object(files[HOSTED_RECEIPT].decode("utf-8"))
    if (any(type(receipt.get(key)) is not type(policy[key]) or receipt[key] != policy[key]
            for key in ("schemaVersion", *CANDIDATE_FIELDS, *PROMOTION_FIELDS))
            or receipt.get("promotionPolicySha256") != sha256(canonical_json(policy))):
        raise ReviewFailure("warehouse_admission_policy_mismatch")
    origins = receipt.get("origins")
    if not isinstance(origins, dict) or set(origins) != set(policy["roles"]):
        raise ReviewFailure("warehouse_admission_origin_mismatch")
    for role, pins in policy["roles"].items():
        origin = origins[role]
        if (not isinstance(origin, dict)
                or any(type(origin.get(key)) is not type(value) or origin[key] != value for key, value in pins.items())
                or origin.get("originPolicySha256") != origin_digests[role]):
            raise ReviewFailure("warehouse_admission_origin_mismatch")
    if receipt.get("localReceiptSha256") != sha256(files[LOCAL_RECEIPT]):
        raise ReviewFailure("warehouse_local_receipt_mismatch")


def collect_warehouse_admission_input(policy, workflow_id, run_id, artifact_id, *, provider=None):
    """Verify the protected promotion snapshot and return its host envelope and separate SHA-256 pin."""
    policy = pin_policy(policy)
    if any(type(value) is not int or value <= 0 for value in (workflow_id, run_id, artifact_id)):
        raise ReviewFailure("invalid_evidence_selector")
    if provider is None:
        provider = GitHub()
    common = {key: policy[key] for key in CANDIDATE_FIELDS if key != "candidateCommit"}
    promotion = dict(promotion_review_policy(policy, common), workflowId=workflow_id)
    roles = {role: dict(common, **pins) for role, pins in policy["roles"].items()}
    origin_digests = {role: snapshot_origin_policy(origin)[1] for role, origin in roles.items()}

    def check_refs():
        check_promotion_state(provider, policy, common)
        for origin in roles.values():
            if current_candidate(provider, origin) != policy["candidateCommit"]:
                raise ReviewFailure("candidate_advanced")

    def authenticate_archive():
        authenticate_run(provider, promotion, run_id, WORKFLOW, f"{WORKFLOW}@{policy['promotionBranch']}")
        route, metadata = authenticate_run_artifact(provider, promotion, run_id, artifact_id, ARTIFACT, MAX_ARCHIVE)
        return route, metadata["digest"], metadata["size_in_bytes"]

    try:
        check_refs()
        authenticated = authenticate_archive()
        route, digest, size = authenticated
        with TemporaryDirectory(prefix="splash-warehouse-admission-") as directory:
            workspace = Path(directory)
            downloaded = workspace / "promotion.zip"
            provider.download(route + "/zip", downloaded, limit=size)
            try:
                archive = read_regular(downloaded, size)
            except (OSError, ValueError) as err:
                raise ReviewFailure("artifact_archive_mismatch") from err
            if len(archive) != size or "sha256:" + sha256(archive) != digest:
                raise ReviewFailure("artifact_archive_mismatch")
            bundle = workspace / "bundle"
            bundle.mkdir()
            unpack_archive(BytesIO(archive), bundle, required_files=REQUIRED_FILES, file_limits=FILE_LIMITS,
                           optional_files=frozenset())
            files = {name: read_regular(bundle / name, limit) for name, limit in FILE_LIMITS.items()}
        if any(not content for content in files.values()):
            raise ReviewFailure("invalid_bundle_member")
        validate_promotion_receipt(files, policy, origin_digests)
        envelope = canonical_json({field: base64.b64encode(files[name]).decode("ascii")
                                   for field, name in ENVELOPE_FILES.items()})
        check_refs()
        if authenticate_archive() != authenticated:
            raise ReviewFailure("artifact_metadata_mismatch")
        return WarehouseAdmissionInput(envelope, sha256(files[HOSTED_RECEIPT]))
    except (AttributeError, KeyError, RecursionError, TypeError, ValueError) as err:
        raise ReviewFailure("invalid_warehouse_admission_evidence") from err
