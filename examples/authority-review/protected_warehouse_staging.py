"""Grade and stage local, independently verified Warehouse VM artifacts."""

import base64
import ctypes
import errno
from dataclasses import dataclass
import os
from pathlib import Path, PurePosixPath
import sys
from tempfile import TemporaryDirectory

from governed_promotion_evidence import VerifiedGovernedBundle
from promotion_evidence import check_native_target, read_object
from protected_build import sha256
from protected_governed_build import (
    ARTIFACT_KIND, ARTIFACT_NAME, BATCH_TOOL_PROFILE, FRAME_HEADER, GOVERNED_PROFILE, MAX_FRAME,
)
from protected_governed_integration import INTEGRATION_ID_PREFIX
from protected_promotion import DIGEST, IMAGE, ORACLE_LIMIT, grade_program
from protected_review import COMMIT_ID, REPOSITORY, ReviewFailure, canonical_json, matches, read_regular


PROMOTION_ID_PREFIX = "splash-governed-warehouse-promotion-v1:sha256:"
TYPED_ORDER_PROMOTION_ID_PREFIX = "splash-governed-warehouse-typed-order-promotion-v1:sha256:"
LOCAL_RECEIPT = "promotion-receipt.json"
MAX_GRADER_BYTES = 64 * 1024 * 1024
SELECTIONS = {
    "read": {"entry": "read.splash", "tool": {"path": "read.splash", "module": "governed_read", "name": "stock"}},
    "commit": {"entry": "commit.splash"},
    "shortage": {"entry": "shortage.splash"},
}
TYPED_ORDER_SELECTION = {"entry": "commit_order.splash", "tool": {
    "path": "commit_order.splash", "module": "governed_order", "name": "commit_order",
}}
TYPED_ORDER_ORACLE_KIND = "warehouse-governed-typed-order-fixture"
LINK_FIELDS = (
    "integrationId", "buildReceiptId", "verificationId", "contractId", "candidateAnalysisId", "candidateSourceId",
    "entry", "baselineCommit",
    "reviewRepository", "reviewRevision", "sourcePolicySha256", "signerPolicySha256", "verifierSha256", "buildProfileSha256",
)


@dataclass(frozen=True)
class CandidatePin:
    repository: str
    ref: str
    commit: str


@dataclass(frozen=True)
class WarehouseOracle:
    executable: Path
    grader_digest: str
    image: str
    transcript: bytes


@dataclass(frozen=True)
class _StagingProfile:
    selections: dict
    artifact_profile: int
    grader_flag: str
    oracle_kind: str
    receipt_prefix: str


_LEGACY_STAGING = _StagingProfile(
    SELECTIONS, GOVERNED_PROFILE, "--artifact-fixture", "warehouse-governed-artifact-fixture", PROMOTION_ID_PREFIX,
)
_TYPED_ORDER_STAGING = _StagingProfile(
    {"commit": TYPED_ORDER_SELECTION},
    BATCH_TOOL_PROFILE, "--typed-order-fixture", TYPED_ORDER_ORACLE_KIND,
    TYPED_ORDER_PROMOTION_ID_PREFIX,
)


def capture_artifacts(bundles, candidate):
    return _capture_artifacts(bundles, candidate, _LEGACY_STAGING)


def _capture_artifacts(bundles, candidate, profile):
    if not isinstance(bundles, dict) or set(bundles) != set(profile.selections):
        raise ReviewFailure("warehouse_artifact_inventory_mismatch")
    pins = {"candidateRepository": candidate.repository, "candidateRef": candidate.ref, "candidateCommit": candidate.commit}
    artifacts, records = {}, {}
    for role, selection in profile.selections.items():
        bundle = bundles[role]
        if not isinstance(bundle, VerifiedGovernedBundle):
            raise ReviewFailure("invalid_warehouse_verified_bundle")
        try:
            # Detach each reviewed identity from the caller's mutable receipt before grading.
            link = read_object(canonical_json(bundle.link))
            identity = {key: value for key, value in link.items() if key != "integrationId"}
            if (link["integrationId"] != INTEGRATION_ID_PREFIX + sha256(canonical_json(identity))
                    or type(link["schemaVersion"]) is not int or link["schemaVersion"] != 1
                    or link["verdict"] not in ("preserved", "authorized")):
                raise ReviewFailure("invalid_warehouse_verified_bundle")
            if any(link[key] != value for key, value in pins.items()):
                raise ReviewFailure("warehouse_candidate_mismatch")
            artifact = link["artifact"]
            if artifact["selection"] != selection or PurePosixPath(link["entry"]).name != selection["entry"]:
                raise ReviewFailure("warehouse_artifact_role_mismatch")
            raw = bundle.artifact_bytes
            if (artifact["kind"] != ARTIFACT_KIND or artifact["name"] != ARTIFACT_NAME
                    or type(artifact["formatVersion"]) is not int or artifact["formatVersion"] != 1
                    or type(artifact["profile"]) is not int or artifact["profile"] != profile.artifact_profile
                    or type(raw) is not bytes or not FRAME_HEADER.size < len(raw) <= MAX_FRAME
                    or type(artifact["size"]) is not int or artifact["size"] != len(raw)
                    or FRAME_HEADER.unpack_from(raw) != (b"SPBC", 1, profile.artifact_profile,
                                                         len(raw) - FRAME_HEADER.size)
                    or artifact["digest"] != "sha256:" + sha256(raw)
                    or link["files"][ARTIFACT_NAME] != artifact["digest"]):
                raise ReviewFailure("warehouse_artifact_mismatch")
            records[role] = {key: link[key] for key in LINK_FIELDS}
            records[role].update(reviewVerdict=link["verdict"], artifact=dict(artifact, name=f"{role}.spb"))
            artifacts[role] = raw
        except (KeyError, TypeError, ValueError, RecursionError) as err:
            raise ReviewFailure("invalid_warehouse_verified_bundle") from err
    return artifacts, records


def publish_release(prepared, output):
    """Atomically publish a complete directory without replacing another output."""
    if os.name == "nt":
        try:
            prepared.rename(output)
        except FileExistsError as err:
            raise ReviewFailure("warehouse_promotion_output_exists") from err
        return

    libc = ctypes.CDLL(None, use_errno=True)
    source_path, output_path = os.fsencode(prepared), os.fsencode(output)
    if b"\0" in source_path or b"\0" in output_path:
        raise ValueError("embedded null byte")
    try:
        if sys.platform == "linux":
            at_fdcwd, rename_noreplace = -100, 1
            rename = libc.renameat2
            rename.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
            result = rename(at_fdcwd, source_path, at_fdcwd, output_path, rename_noreplace)
        elif sys.platform == "darwin":
            rename_excl = 0x4
            rename = libc.renamex_np
            rename.argtypes = [ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint]
            result = rename(source_path, output_path, rename_excl)
        else:
            raise ReviewFailure("warehouse_promotion_publication_unavailable")
    except AttributeError as err:
        raise ReviewFailure("warehouse_promotion_publication_unavailable") from err
    if result == 0:
        return
    error = ctypes.get_errno()
    if error in (errno.EEXIST, errno.ENOTEMPTY):
        raise ReviewFailure("warehouse_promotion_output_exists")
    if error in (errno.ENOSYS, errno.ENOTSUP, errno.EINVAL):
        raise ReviewFailure("warehouse_promotion_publication_unavailable")
    raise OSError(error, os.strerror(error), output)


def stage_warehouse_promotion(bundles, candidate, oracle, output, *, check_freshness=None, grader=grade_program):
    """Stage the three verified Warehouse snapshots after local grading."""
    return _stage_warehouse_promotion(bundles, candidate, oracle, output, _LEGACY_STAGING, check_freshness, grader)


def stage_warehouse_typed_order_promotion(bundles, candidate, oracle, output, *, check_freshness, grader=grade_program):
    """Stage the one verified typed-order artifact after local grading and a trusted freshness check."""
    if not callable(check_freshness):
        raise ReviewFailure("invalid_warehouse_freshness_check")
    return _stage_warehouse_promotion(bundles, candidate, oracle, output, _TYPED_ORDER_STAGING, check_freshness, grader)


def _stage_warehouse_promotion(bundles, candidate, oracle, output, profile, check_freshness, grader):
    if os.path.lexists(output):
        raise ReviewFailure("warehouse_promotion_output_exists")
    if (not isinstance(candidate, CandidatePin) or not matches(REPOSITORY, candidate.repository)
            or not isinstance(candidate.ref, str) or not candidate.ref.startswith("refs/heads/")
            or not matches(COMMIT_ID, candidate.commit)):
        raise ReviewFailure("invalid_warehouse_candidate_pin")
    if (not isinstance(oracle, WarehouseOracle) or not matches(DIGEST, oracle.grader_digest)
            or not matches(IMAGE, oracle.image) or type(oracle.transcript) is not bytes
            or not 0 < len(oracle.transcript) <= ORACLE_LIMIT):
        raise ReviewFailure("invalid_warehouse_oracle")
    try:
        transcript = oracle.transcript.decode("utf-8")
    except UnicodeError as err:
        raise ReviewFailure("invalid_warehouse_oracle") from err

    artifacts, records = _capture_artifacts(bundles, candidate, profile)
    envelope = canonical_json({role: base64.b64encode(raw).decode("ascii") for role, raw in artifacts.items()})
    cases = [{"args": [profile.grader_flag], "stdin": envelope.decode("ascii"), "stdout": transcript}]
    try:
        grader_bytes = read_regular(oracle.executable, MAX_GRADER_BYTES)
    except (OSError, ValueError) as err:
        raise ReviewFailure("warehouse_grader_unavailable") from err
    if "sha256:" + sha256(grader_bytes) != oracle.grader_digest:
        raise ReviewFailure("warehouse_grader_digest_mismatch")

    output = output.absolute()
    with TemporaryDirectory(prefix=".splash-warehouse-stage-", dir=output.parent) as temporary:
        root = Path(temporary)
        executable = root / "warehouse-grader"
        executable.write_bytes(grader_bytes)
        executable.chmod(0o555)
        check_native_target(executable)
        grader(executable, oracle.image, cases)
        if "sha256:" + sha256(read_regular(executable, MAX_GRADER_BYTES)) != oracle.grader_digest:
            raise ReviewFailure("warehouse_grader_digest_mismatch")
        if check_freshness is not None and check_freshness() is not True:
            raise ReviewFailure("warehouse_inputs_advanced")

        receipt = {
            "schemaVersion": 1,
            "candidateRepository": candidate.repository, "candidateRef": candidate.ref, "candidateCommit": candidate.commit,
            "oracle": {
                "kind": profile.oracle_kind, "graderDigest": oracle.grader_digest,
                "image": oracle.image, "transcriptDigest": "sha256:" + sha256(oracle.transcript),
            },
            "artifacts": records,
        }
        receipt["promotionId"] = profile.receipt_prefix + sha256(canonical_json(receipt))
        release = root / "release"
        release.mkdir()
        for role, raw in artifacts.items():
            (release / records[role]["artifact"]["name"]).write_bytes(raw)
        (release / LOCAL_RECEIPT).write_bytes(canonical_json(receipt))
        publish_release(release, output)
        return receipt
