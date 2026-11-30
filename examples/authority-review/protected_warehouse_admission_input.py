"""Collect the immutable Warehouse host input from one authenticated promotion run."""

import argparse
import base64
from dataclasses import dataclass
from io import BytesIO
import os
from pathlib import Path, PurePosixPath
from subprocess import TimeoutExpired
from tempfile import TemporaryDirectory

from promotion_evidence import read_object, unpack_archive
from protected_build import manifest_identity, sha256
from protected_governed_build import ARTIFACT_ID_PREFIX, ARTIFACT_KIND, BATCH_TOOL_PROFILE, FRAME_HEADER, MAX_FRAME
from protected_governed_hosted_evidence import MAX_ARCHIVE as MAX_GOVERNED_ARCHIVE, snapshot_origin_policy
from protected_governed_integration import INTEGRATION_ID_PREFIX
from protected_hosted_warehouse_promotion import (
    CANDIDATE_FIELDS, HOSTED_RECEIPT, HOSTED_TYPED_ORDER_PROMOTION_ID_PREFIX, MAX_LOCAL_RECEIPT_BYTES,
    PROMOTION_FIELDS, REVIEW_FIELDS, check_promotion_state, pin_policy, pin_typed_order_policy, promotion_review_policy,
)
from protected_promotion import DIGEST, IMAGE, GitHub, authenticate_run, authenticate_run_artifact, current_candidate
from protected_review import SHA256, ReviewFailure, canonical_json, literal_path, matches, read_regular
from protected_warehouse_staging import (
    LINK_FIELDS, LOCAL_RECEIPT, SELECTIONS, TYPED_ORDER_ORACLE_KIND, TYPED_ORDER_PROMOTION_ID_PREFIX,
    TYPED_ORDER_SELECTION, publish_release,
)


WORKFLOW = ".github/workflows/governed-warehouse-promotion.yml"
ARTIFACT = "splash-promoted-warehouse"
TYPED_ORDER_ARTIFACT = "splash-promoted-warehouse-typed-order"
ENVELOPE_FILES = {"hostedReceipt": HOSTED_RECEIPT, "localReceipt": LOCAL_RECEIPT,
                  **{role: f"{role}.spb" for role in SELECTIONS}}
FILE_LIMITS = {HOSTED_RECEIPT: 64 * 1024, LOCAL_RECEIPT: MAX_LOCAL_RECEIPT_BYTES,
               **{f"{role}.spb": MAX_FRAME for role in SELECTIONS}}
TYPED_ORDER_ENVELOPE_FILES = {key: ENVELOPE_FILES[key] for key in ("hostedReceipt", "localReceipt", "commit")}
TYPED_ORDER_FILE_LIMITS = {name: FILE_LIMITS[name] for name in TYPED_ORDER_ENVELOPE_FILES.values()}


@dataclass(frozen=True)
class WarehouseAdmissionInput:
    envelope: bytes
    receipt_sha256: str


def validate_promotion_receipt(files, policy, origin_digests):
    receipt = read_object(files[HOSTED_RECEIPT].decode("utf-8"))
    _validate_hosted_receipt(receipt, files, policy, origin_digests)


def _validate_hosted_receipt(receipt, files, policy, origin_digests):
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


def _matches_identity(identity, prefix):
    return isinstance(identity, str) and identity.startswith(prefix) and matches(SHA256, identity[len(prefix):])


def _validate_typed_order_receipt(files, policy, origin_digests):
    hosted = read_object(files[HOSTED_RECEIPT].decode("utf-8"))
    _validate_hosted_receipt(hosted, files, policy, origin_digests)
    required = {"schemaVersion", *CANDIDATE_FIELDS, *PROMOTION_FIELDS, "promotionPolicySha256",
                "localPromotionId", "localReceiptSha256", "origins", "hostedPromotionId"}
    hosted_fields = {key: value for key, value in hosted.items() if key != "hostedPromotionId"}
    if (set(hosted) != required or hosted.get("hostedPromotionId") !=
            HOSTED_TYPED_ORDER_PROMOTION_ID_PREFIX + sha256(canonical_json(hosted_fields))):
        raise ReviewFailure("warehouse_hosted_promotion_identity_mismatch")

    origin = hosted["origins"]["commit"]
    if (set(origin) != {*REVIEW_FIELDS, "runId", "artifactId", "archiveDigest", "archiveSize",
                        "originPolicySha256", "integrationId"}
            or any(type(origin[key]) is not int or origin[key] <= 0 for key in ("runId", "artifactId", "archiveSize"))
            or origin["archiveSize"] > MAX_GOVERNED_ARCHIVE or not matches(DIGEST, origin["archiveDigest"])
            or not _matches_identity(origin["integrationId"], INTEGRATION_ID_PREFIX)):
        raise ReviewFailure("warehouse_admission_origin_mismatch")

    local = read_object(files[LOCAL_RECEIPT].decode("utf-8"))
    candidate_fields = ("candidateRepository", "candidateRef", "candidateCommit")
    local_fields = {key: value for key, value in local.items() if key != "promotionId"}
    identity = TYPED_ORDER_PROMOTION_ID_PREFIX + sha256(canonical_json(local_fields))
    if (set(local) != {"schemaVersion", *candidate_fields, "oracle", "artifacts", "promotionId"}
            or type(local["schemaVersion"]) is not int or local["schemaVersion"] != 1
            or any(local[key] != policy[key] for key in candidate_fields)
            or local["promotionId"] != identity or hosted["localPromotionId"] != identity):
        raise ReviewFailure("warehouse_local_promotion_identity_mismatch")
    oracle = local["oracle"]
    if (not isinstance(oracle, dict) or set(oracle) != {"kind", "graderDigest", "image", "transcriptDigest"}
            or oracle["kind"] != TYPED_ORDER_ORACLE_KIND
            or not all(matches(DIGEST, oracle[key]) for key in ("graderDigest", "transcriptDigest"))
            or not matches(IMAGE, oracle["image"])):
        raise ReviewFailure("invalid_warehouse_oracle")
    artifacts = local["artifacts"]
    if not isinstance(artifacts, dict) or set(artifacts) != {"commit"}:
        raise ReviewFailure("warehouse_typed_order_artifact_mismatch")
    record = artifacts["commit"]
    if (not isinstance(record, dict) or set(record) != {*LINK_FIELDS, "reviewVerdict", "artifact"}
            or any(record[key] != origin[key] for key in ("integrationId", "reviewRepository", "reviewRevision"))
            or record["reviewVerdict"] not in ("preserved", "authorized")):
        raise ReviewFailure("warehouse_admission_origin_mismatch")
    _validate_typed_order_artifact(record, files["commit.spb"])


def _validate_typed_order_artifact(record, raw):
    artifact = record["artifact"]
    size = len(raw)
    digest = "sha256:" + sha256(raw)
    version, profile = 1, BATCH_TOOL_PROFILE
    selection = TYPED_ORDER_SELECTION
    if (not isinstance(artifact, dict)
            or set(artifact) != {"name", "kind", "formatVersion", "profile", "selection", "size", "digest", "artifactId"}
            or artifact["name"] != "commit.spb" or artifact["kind"] != ARTIFACT_KIND
            or type(artifact["formatVersion"]) is not int or artifact["formatVersion"] != version
            or type(artifact["profile"]) is not int or artifact["profile"] != profile
            or artifact["selection"] != selection
            or not literal_path(record["entry"]) or PurePosixPath(record["entry"]).name != selection["entry"]
            or not _matches_identity(record["verificationId"], "splash-verification-v1:sha256:")
            or type(artifact["size"]) is not int or artifact["size"] != size or artifact["digest"] != digest
            or not FRAME_HEADER.size < size <= MAX_FRAME
            or FRAME_HEADER.unpack_from(raw) != (b"SPBC", version, profile, size - FRAME_HEADER.size)):
        raise ReviewFailure("warehouse_typed_order_artifact_mismatch")
    tool = selection["tool"]
    artifact_id = manifest_identity(ARTIFACT_ID_PREFIX, record["verificationId"], ARTIFACT_KIND,
                                    str(version), str(profile), selection["entry"],
                                    "tool", tool["path"], tool["module"], tool["name"], str(size), digest)
    if artifact["artifactId"] != artifact_id:
        raise ReviewFailure("warehouse_typed_order_artifact_mismatch")


def collect_warehouse_admission_input(policy, workflow_id, run_id, artifact_id, *, provider=None):
    """Return the authenticated V1 Warehouse host envelope and separate SHA-256 pin."""
    return _collect_warehouse_admission_input(
        pin_policy(policy), workflow_id, run_id, artifact_id, provider=provider, artifact_name=ARTIFACT,
        envelope_files=ENVELOPE_FILES, file_limits=FILE_LIMITS, validate_receipt=validate_promotion_receipt,
    )


def collect_warehouse_typed_order_admission_input(policy, workflow_id, run_id, artifact_id, *, provider=None):
    """Return the authenticated typed-order host envelope and separate SHA-256 pin."""
    return _collect_warehouse_admission_input(
        pin_typed_order_policy(policy), workflow_id, run_id, artifact_id, provider=provider, artifact_name=TYPED_ORDER_ARTIFACT,
        envelope_files=TYPED_ORDER_ENVELOPE_FILES, file_limits=TYPED_ORDER_FILE_LIMITS,
        validate_receipt=_validate_typed_order_receipt,
    )


def _collect_warehouse_admission_input(policy, workflow_id, run_id, artifact_id, *,
                                       provider, artifact_name, envelope_files, file_limits, validate_receipt):
    if any(type(value) is not int or value <= 0 for value in (workflow_id, run_id, artifact_id)):
        raise ReviewFailure("invalid_evidence_selector")
    if provider is None:
        provider = GitHub()
    common = {key: policy[key] for key in CANDIDATE_FIELDS if key != "candidateCommit"}
    promotion = dict(promotion_review_policy(policy, common), workflowId=workflow_id)
    roles = {role: dict(common, **pins) for role, pins in policy["roles"].items()}
    origin_digests = {role: snapshot_origin_policy(origin)[1] for role, origin in roles.items()}
    max_archive = sum(file_limits.values()) + 64 * 1024

    def check_refs():
        check_promotion_state(provider, policy, common)
        for origin in roles.values():
            if current_candidate(provider, origin) != policy["candidateCommit"]:
                raise ReviewFailure("candidate_advanced")

    def authenticate_archive():
        authenticate_run(provider, promotion, run_id, WORKFLOW, f"{WORKFLOW}@{policy['promotionBranch']}")
        route, metadata = authenticate_run_artifact(provider, promotion, run_id, artifact_id, artifact_name, max_archive)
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
            unpack_archive(BytesIO(archive), bundle, required_files=frozenset(file_limits), file_limits=file_limits,
                           optional_files=frozenset())
            files = {name: read_regular(bundle / name, limit) for name, limit in file_limits.items()}
        if any(not content for content in files.values()):
            raise ReviewFailure("invalid_bundle_member")
        validate_receipt(files, policy, origin_digests)
        envelope = canonical_json({field: base64.b64encode(files[name]).decode("ascii")
                                   for field, name in envelope_files.items()})
        check_refs()
        if authenticate_archive() != authenticated:
            raise ReviewFailure("artifact_metadata_mismatch")
        return WarehouseAdmissionInput(envelope, sha256(files[HOSTED_RECEIPT]))
    except (AttributeError, KeyError, RecursionError, TypeError, ValueError) as err:
        raise ReviewFailure("invalid_warehouse_admission_evidence") from err


def main(argv=None):
    parser = argparse.ArgumentParser(description="Stage authenticated input for a typed Warehouse deployment.")
    parser.add_argument("--policy", required=True, type=Path, help="supervisor-owned concrete schema-2 policy")
    parser.add_argument("--workflow-id", required=True, type=int, help="supervisor-pinned promotion workflow ID")
    parser.add_argument("--run-id", required=True, type=int, help="first-attempt promotion run ID")
    parser.add_argument("--artifact-id", required=True, type=int, help="typed promotion artifact ID")
    parser.add_argument("--output", required=True, type=Path, help="new directory under a supervisor-owned parent")
    args = parser.parse_args(argv)

    try:
        output = args.output.absolute()
        if os.path.lexists(output):
            raise ReviewFailure("warehouse_admission_output_exists")
        policy = read_object(read_regular(args.policy, 64 * 1024))
        admitted = collect_warehouse_typed_order_admission_input(policy, args.workflow_id, args.run_id, args.artifact_id)
        envelope = read_object(admitted.envelope)
        target = {
            "role": "commit",
            "receiptSha256": admitted.receipt_sha256,
            "artifactSha256": sha256(base64.b64decode(envelope["commit"], validate=True)),
        }
        with TemporaryDirectory(prefix=".splash-warehouse-admission-", dir=output.parent) as temporary:
            prepared = Path(temporary) / "input"
            prepared.mkdir(mode=0o700)
            (prepared / "envelope.json").write_bytes(admitted.envelope)
            (prepared / "target.json").write_bytes(canonical_json(target))
            publish_release(prepared, output)
    except (OSError, ReviewFailure, ValueError, RecursionError, TimeoutExpired) as err:
        parser.exit(1, f"Warehouse admission failed ({err})\n")


if __name__ == "__main__":
    main()
