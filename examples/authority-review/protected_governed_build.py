"""Derive a governed VM artifact from a pinned candidate and protected inputs."""

import argparse
import base64
import json
import os
from pathlib import Path, PurePosixPath
import re
import struct
import sys
from tempfile import TemporaryDirectory

from protected_build import manifest_identity, sha256, validate_emission_verification
from protected_review import (
    COMMIT_ID, ReviewFailure, canonical_json, check_capture, invoke, literal_path,
    load_policy, matches, review_source_trees, unique_object, write_snapshot,
)


ARTIFACT_NAME = "application.spb"
ARTIFACT_KIND = "splash-vm-governed-bytecode"
ARTIFACT_ID_PREFIX = "splash-governed-vm-artifact-v1:sha256:"
RECEIPT_ID_PREFIX = "splash-governed-vm-build-v1:sha256:"
FRAME_HEADER = struct.Struct("<4sHHI")
MAX_FRAME = 256 * 1024
MAX_BASE64 = 4 * ((MAX_FRAME + 2) // 3)
TOOL_NAME = re.compile(r"[A-Za-z_][A-Za-z_0-9]{0,127}")
GOVERNED_PROFILE = 2
BATCH_TOOL_PROFILE = 3


def valid_tool_selector(tool):
    if not isinstance(tool, dict) or set(tool) != {"path", "module", "name"}:
        return False
    path = tool["path"]
    return (
        literal_path(path) and ":" not in path and len(path.encode("utf-8")) <= 1024
        and matches(TOOL_NAME, tool["module"]) and matches(TOOL_NAME, tool["name"])
    )


def load_governed_profile(path):
    try:
        raw = path.read_bytes()
        profile = json.loads(raw, object_pairs_hook=unique_object)
        if (not isinstance(profile, dict)
                or set(profile) != {"schemaVersion", "formatVersion", "profile", "tool"}
                or type(profile["schemaVersion"]) is not int or profile["schemaVersion"] != 1
                or type(profile["formatVersion"]) is not int or profile["formatVersion"] != 1
                or type(profile["profile"]) is not int or profile["profile"] not in (GOVERNED_PROFILE, BATCH_TOOL_PROFILE)
                or (profile["profile"] == BATCH_TOOL_PROFILE and profile["tool"] is None)
                or (profile["tool"] is not None and not valid_tool_selector(profile["tool"]))):
            raise ValueError("invalid governed build profile")
    except (OSError, ValueError) as err:
        raise ReviewFailure("invalid_governed_build_profile") from err
    return profile, sha256(raw)


def validate_governed_emission(report, checked, verifier_digest, entry, profile):
    verification = report.get("verification")
    artifact = report.get("artifact")
    selection = {"entry": PurePosixPath(entry).name}
    tool = profile["tool"]
    if tool is not None:
        selection["tool"] = tool

    if (set(report) != {"schemaVersion", "verification", "artifact"}
            or type(report["schemaVersion"]) is not int or report["schemaVersion"] != 1
            or not isinstance(artifact, dict)
            or set(artifact) != {"kind", "formatVersion", "profile", "selection", "size", "digest", "artifactId", "bytes"}
            or artifact["kind"] != ARTIFACT_KIND
            or type(artifact["formatVersion"]) is not int or artifact["formatVersion"] != profile["formatVersion"]
            or type(artifact["profile"]) is not int or artifact["profile"] != profile["profile"]
            or artifact["selection"] != selection
            or type(artifact["size"]) is not int or not FRAME_HEADER.size < artifact["size"] <= MAX_FRAME
            or not isinstance(artifact["bytes"], str) or len(artifact["bytes"]) > MAX_BASE64):
        raise ReviewFailure("invalid_governed_emission")
    verification_id = validate_emission_verification(verification, checked, verifier_digest)
    if verification["effectCoverage"] != "complete":
        raise ReviewFailure("incomplete_governed_effect_coverage")

    try:
        raw = base64.b64decode(artifact["bytes"], validate=True)
    except ValueError as err:
        raise ReviewFailure("invalid_governed_emission") from err
    if (len(raw) != artifact["size"] or base64.b64encode(raw).decode("ascii") != artifact["bytes"]
            or FRAME_HEADER.unpack_from(raw) != (b"SPBC", profile["formatVersion"], profile["profile"],
                                                 len(raw) - FRAME_HEADER.size)):
        raise ReviewFailure("invalid_governed_frame")

    digest = "sha256:" + sha256(raw)
    fields = [verification_id, ARTIFACT_KIND, str(profile["formatVersion"]), str(profile["profile"]), selection["entry"]]
    if tool is None:
        fields.append("main")
    else:
        fields.extend(("tool", tool["path"], tool["module"], tool["name"]))
    artifact_id = manifest_identity(ARTIFACT_ID_PREFIX, *fields, str(len(raw)), digest)
    if artifact["digest"] != digest or artifact["artifactId"] != artifact_id:
        raise ReviewFailure("invalid_governed_derivation")
    metadata = {key: value for key, value in artifact.items() if key != "bytes"}
    return raw, metadata, verification


def create_governed_build(policy_path, profile_path, objects, candidate, verifier_path, output):
    policy, policy_digest = load_policy(policy_path)
    profile, profile_digest = load_governed_profile(profile_path)
    if not matches(COMMIT_ID, candidate):
        raise ReviewFailure("invalid_candidate_commit")
    if os.path.lexists(output):
        raise ReviewFailure("build_output_exists")
    verifier_bytes = verifier_path.read_bytes()
    verifier_digest = sha256(verifier_bytes)
    if verifier_digest != policy["verifierSha256"]:
        raise ReviewFailure("verifier_digest_mismatch")
    _, tree = review_source_trees(objects, policy, candidate)

    output = output.absolute()
    with TemporaryDirectory(prefix=".splash-governed-build-", dir=output.parent) as temporary:
        workspace = Path(temporary)
        verifier = workspace / "splash"
        verifier.write_bytes(verifier_bytes)
        verifier.chmod(0o500)
        snapshot = workspace / "source"
        write_snapshot(objects, tree, snapshot, policy["sourceRoot"])
        entry = snapshot / policy["entry"]
        checked = check_capture(verifier, entry, "candidate")
        arguments = ["emit-governed-vm", entry]
        if profile["tool"] is not None:
            tool = profile["tool"]
            option = "--batch-tool" if profile["profile"] == BATCH_TOOL_PROFILE else "--tool"
            arguments.extend((option, ":".join(tool[field] for field in ("path", "module", "name"))))
        _, emission = invoke(verifier, *arguments, failure_reason="governed_emission_failed")
        raw, artifact, verification = validate_governed_emission(
            emission, checked, verifier_digest, policy["entry"], profile,
        )
        receipt = {
            "schemaVersion": 1,
            "candidateRepository": policy["candidateRepository"],
            "candidateCommit": candidate,
            "baselineCommit": policy["baselineCommit"],
            "entry": policy["entry"],
            "sourcePolicySha256": policy_digest,
            "buildProfileSha256": profile_digest,
            "verification": verification,
            "artifact": dict(artifact, name=ARTIFACT_NAME),
        }
        receipt["receiptId"] = RECEIPT_ID_PREFIX + sha256(canonical_json(receipt))
        bundle = workspace / "bundle"
        bundle.mkdir()
        (bundle / ARTIFACT_NAME).write_bytes(raw)
        (bundle / "build-receipt.json").write_bytes(canonical_json(receipt))
        if os.path.lexists(output):
            raise ReviewFailure("build_output_exists")
        bundle.rename(output)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--policy", type=Path, required=True)
    parser.add_argument("--profile", type=Path, required=True)
    parser.add_argument("--objects", type=Path, required=True)
    parser.add_argument("--candidate", required=True)
    parser.add_argument("--verifier", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        create_governed_build(args.policy, args.profile, args.objects, args.candidate, args.verifier, args.output)
    except ReviewFailure as failure:
        print(f"governed build failed: {failure.reason}", file=sys.stderr)
        return 1
    except OSError:
        print("governed build failed: build_input_or_output_unavailable", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
