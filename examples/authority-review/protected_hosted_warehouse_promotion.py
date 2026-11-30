"""Grade and stage the three authenticated Warehouse origins for one candidate."""

import os
from pathlib import Path
from tempfile import TemporaryDirectory

from promotion_evidence import read_object
from protected_build import sha256
from protected_governed_hosted_evidence import check_governed_freshness, collect_governed_evidence
from protected_integration import REVIEW_REPOSITORY
from protected_promotion import GitHub, current_candidate, grade_program
from protected_review import COMMIT_ID, REPOSITORY, ReviewFailure, canonical_json, matches, read_regular
from protected_warehouse_staging import (
    CandidatePin, LOCAL_RECEIPT, SELECTIONS, publish_release,
    stage_warehouse_promotion, stage_warehouse_typed_order_promotion,
)


HOSTED_RECEIPT = "hosted-promotion-receipt.json"
HOSTED_PROMOTION_ID_PREFIX = "splash-hosted-warehouse-promotion-v1:sha256:"
HOSTED_TYPED_ORDER_PROMOTION_ID_PREFIX = "splash-hosted-warehouse-typed-order-promotion-v1:sha256:"
MAX_LOCAL_RECEIPT_BYTES = 64 * 1024
CANDIDATE_FIELDS = ("candidateRepository", "candidateRepositoryId", "candidateRef", "candidateCommit")
PROMOTION_FIELDS = ("promotionRepository", "promotionRepositoryId", "promotionBranch", "promotionRevision")
REVIEW_FIELDS = {"reviewRepository", "reviewRepositoryId", "reviewBranch", "reviewRevision", "workflowId"}
TYPED_ORDER_ROLES = ("commit",)


def valid_branch(value):
    return isinstance(value, str) and 0 < len(value) <= 240


def pin_policy(policy):
    return _pin_policy(policy, version=1, roles=SELECTIONS)


def pin_typed_order_policy(policy):
    return _pin_policy(policy, version=2, roles=TYPED_ORDER_ROLES)


def _pin_policy(policy, *, version, roles):
    try:
        policy = read_object(canonical_json(policy))
        if (set(policy) != {"schemaVersion", *CANDIDATE_FIELDS, *PROMOTION_FIELDS, "roles"}
                or type(policy["schemaVersion"]) is not int or policy["schemaVersion"] != version
                or not matches(REPOSITORY, policy["candidateRepository"])
                or not valid_branch(policy["candidateRef"]) or not policy["candidateRef"].startswith("refs/heads/")
                or policy["candidateRef"] == "refs/heads/" or not matches(COMMIT_ID, policy["candidateCommit"])
                or not matches(REVIEW_REPOSITORY, policy["promotionRepository"])
                or not valid_branch(policy["promotionBranch"]) or not matches(COMMIT_ID, policy["promotionRevision"])
                or any(type(policy[key]) is not int or policy[key] <= 0 for key in ("candidateRepositoryId", "promotionRepositoryId"))
                or policy["promotionRepositoryId"] == policy["candidateRepositoryId"]
                or not isinstance(policy["roles"], dict) or set(policy["roles"]) != set(roles)):
            raise ValueError("invalid hosted Warehouse promotion policy")
        for role in policy["roles"].values():
            if (not isinstance(role, dict) or set(role) != REVIEW_FIELDS
                    or not matches(REVIEW_REPOSITORY, role["reviewRepository"])
                    or not valid_branch(role["reviewBranch"]) or not matches(COMMIT_ID, role["reviewRevision"])
                    or any(type(role[key]) is not int or role[key] <= 0 for key in ("reviewRepositoryId", "workflowId"))
                    or role["reviewRepositoryId"] == policy["candidateRepositoryId"]
                    or (version == 2 and role["reviewRepositoryId"] == policy["promotionRepositoryId"])):
                raise ValueError("invalid hosted Warehouse role policy")
    except (KeyError, RecursionError, TypeError, ValueError) as err:
        raise ReviewFailure("invalid_hosted_warehouse_policy") from err
    return policy


def pin_selectors(selectors, *, roles=SELECTIONS):
    if not isinstance(selectors, dict) or set(selectors) != set(roles):
        raise ReviewFailure("invalid_evidence_selector")
    pinned = {}
    for role, selection in selectors.items():
        if (not isinstance(selection, dict) or set(selection) != {"runId", "artifactId"}
                or any(type(value) is not int or value <= 0 for value in selection.values())):
            raise ReviewFailure("invalid_evidence_selector")
        pinned[role] = selection["runId"], selection["artifactId"]
    return pinned


def promotion_review_policy(policy, common):
    return dict(common, reviewRepository=policy["promotionRepository"], reviewRepositoryId=policy["promotionRepositoryId"],
                reviewBranch=policy["promotionBranch"], reviewRevision=policy["promotionRevision"])


def check_promotion_state(provider, policy, common):
    try:
        current = current_candidate(provider, promotion_review_policy(policy, common))
    except ReviewFailure as err:
        if err.reason == "review_revision_mismatch":
            raise ReviewFailure("promotion_revision_mismatch") from err
        raise
    if current != policy["candidateCommit"]:
        raise ReviewFailure("candidate_advanced")


def create_hosted_warehouse_promotion(policy, selectors, oracle, output, *, provider=None, grader=grade_program):
    """Stage verified hosted evidence locally and return its outer promotion receipt."""
    return _create_hosted_promotion(policy, selectors, oracle, output, provider=provider, grader=grader,
                                    pin=pin_policy, roles=SELECTIONS,
                                    stage=stage_warehouse_promotion, prefix=HOSTED_PROMOTION_ID_PREFIX)


def create_hosted_warehouse_typed_order_promotion(policy, selectors, oracle, output, *, provider=None, grader=grade_program):
    """Stage one authenticated typed order artifact and its outer promotion receipt."""
    return _create_hosted_promotion(policy, selectors, oracle, output, provider=provider, grader=grader,
                                    pin=pin_typed_order_policy, roles=TYPED_ORDER_ROLES,
                                    stage=stage_warehouse_typed_order_promotion,
                                    prefix=HOSTED_TYPED_ORDER_PROMOTION_ID_PREFIX)


def _create_hosted_promotion(policy, selectors, oracle, output, *, provider, grader, pin, roles, stage, prefix):
    if os.path.lexists(output):
        raise ReviewFailure("warehouse_promotion_output_exists")
    policy = pin(policy)
    selectors = pin_selectors(selectors, roles=roles)
    if provider is None:
        provider = GitHub()
    candidate = CandidatePin(policy["candidateRepository"], policy["candidateRef"], policy["candidateCommit"])
    common = {key: policy[key] for key in CANDIDATE_FIELDS if key != "candidateCommit"}
    protected_roles = {role: dict(common, **profile) for role, profile in policy["roles"].items()}
    try:
        check_promotion_state(provider, policy, common)
        selected, origins = {}, {}
        for role in roles:
            captured = collect_governed_evidence(protected_roles[role], candidate.commit, *selectors[role], provider=provider)
            selected[role] = captured
            origins[role] = dict(
                policy["roles"][role], runId=captured.run_id, artifactId=captured.artifact_id,
                archiveDigest=captured.archive_digest, archiveSize=captured.archive_size,
                originPolicySha256=captured.origin_policy_digest, integrationId=captured.bundle.link["integrationId"],
            )

        def check_freshness():
            for role, captured in selected.items():
                check_governed_freshness(protected_roles[role], captured, provider=provider)
            check_promotion_state(provider, policy, common)
            return True

        output = output.absolute()
        with TemporaryDirectory(prefix=".splash-hosted-warehouse-", dir=output.parent) as temporary:
            release = Path(temporary) / "release"
            local = stage({role: captured.bundle for role, captured in selected.items()}, candidate,
                          oracle, release, check_freshness=check_freshness, grader=grader)
            local_bytes = read_regular(release / LOCAL_RECEIPT, MAX_LOCAL_RECEIPT_BYTES)
            if local_bytes != canonical_json(local):
                raise ReviewFailure("warehouse_local_receipt_mismatch")
            receipt = {key: policy[key] for key in ("schemaVersion", *CANDIDATE_FIELDS, *PROMOTION_FIELDS)}
            receipt.update(promotionPolicySha256=sha256(canonical_json(policy)), localPromotionId=local["promotionId"],
                           localReceiptSha256=sha256(local_bytes), origins=origins)
            receipt["hostedPromotionId"] = prefix + sha256(canonical_json(receipt))
            (release / HOSTED_RECEIPT).write_bytes(canonical_json(receipt))
            check_promotion_state(provider, policy, common)
            publish_release(release, output)
            return receipt
    except (KeyError, TypeError, ValueError, RecursionError) as err:
        raise ReviewFailure("invalid_hosted_warehouse_evidence") from err
