"""Run the protected Warehouse promotion coordinator from a trusted checkout."""

import argparse
from pathlib import Path
import subprocess
import sys

from promotion_evidence import read_object
from protected_build import sha256
from protected_hosted_warehouse_promotion import (
    create_hosted_warehouse_promotion, create_hosted_warehouse_typed_order_promotion,
    pin_policy, pin_typed_order_policy,
)
from protected_promotion import DIGEST, IMAGE, ORACLE_LIMIT
from protected_review import ReviewFailure, matches, read_regular
from protected_warehouse_staging import WarehouseOracle


MAX_CONFIGURATION = 64 * 1024
CONFIG_FIELDS = {"schemaVersion", "candidateRepository", "candidateRepositoryId", "candidateRef", "roles", "oracle"}
ORACLE_FIELDS = {"graderUrl", "graderDigest", "image", "transcriptDigest"}


def load_inputs(args):
    try:
        config = read_object(read_regular(args.config, MAX_CONFIGURATION))
        if set(config) != CONFIG_FIELDS:
            raise ValueError("invalid policy fields")
        oracle = config.pop("oracle")
        if (not isinstance(oracle, dict) or set(oracle) != ORACLE_FIELDS
                or not isinstance(oracle["graderUrl"], str) or not oracle["graderUrl"].startswith("https://")
                or not matches(DIGEST, oracle["graderDigest"]) or not matches(DIGEST, oracle["transcriptDigest"])
                or not matches(IMAGE, oracle["image"])):
            raise ValueError("invalid Warehouse oracle")
        transcript = read_regular(args.transcript, ORACLE_LIMIT)
        selectors = read_object(read_regular(args.selectors, MAX_CONFIGURATION))
    except (KeyError, OSError, RecursionError, TypeError, ValueError) as err:
        raise ReviewFailure("invalid_hosted_warehouse_configuration") from err

    if oracle["transcriptDigest"] != "sha256:" + sha256(transcript):
        raise ReviewFailure("warehouse_transcript_digest_mismatch")
    validate_policy = pin_typed_order_policy if args.typed_order else pin_policy
    policy = validate_policy(dict(
        config, candidateCommit=args.candidate, promotionRepository=args.promotion_repository,
        promotionRepositoryId=args.promotion_repository_id, promotionBranch=args.promotion_branch,
        promotionRevision=args.promotion_revision,
    ))
    if any(role["reviewRepositoryId"] == policy["promotionRepositoryId"] for role in policy["roles"].values()):
        raise ReviewFailure("invalid_hosted_warehouse_configuration")
    return policy, selectors, WarehouseOracle(args.grader, oracle["graderDigest"], oracle["image"], transcript)


def main(argv=None, *, promote=None):
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("config", "selectors", "grader", "transcript", "output"):
        parser.add_argument("--" + name, type=Path, required=True)
    for name in ("candidate", "promotion-repository", "promotion-branch", "promotion-revision"):
        parser.add_argument("--" + name, required=True)
    parser.add_argument("--promotion-repository-id", type=int, required=True)
    parser.add_argument("--typed-order", action="store_true")
    args = parser.parse_args(argv)
    if promote is None:
        promote = create_hosted_warehouse_typed_order_promotion if args.typed_order else create_hosted_warehouse_promotion
    try:
        policy, selectors, oracle = load_inputs(args)
        promote(policy, selectors, oracle, args.output)
    except ReviewFailure as failure:
        print(f"hosted Warehouse promotion failed: {failure.reason}", file=sys.stderr)
        return 1
    except (OSError, subprocess.SubprocessError):
        print("hosted Warehouse promotion failed: input_or_runner_unavailable", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
