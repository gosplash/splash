"""Validate the exact native bundle from an authenticated integration run."""

import json
import shutil
import stat
import struct
import zlib
from zipfile import BadZipFile, ZipFile, ZIP_DEFLATED, ZIP_STORED

from protected_build import (
    BINARY_NAME, GO_BUILD_FLAGS, GO_ENV, GO_MODULE, digest_file, load_profile, sha256,
    validate_emission,
)
from protected_integration import capture_review_input, integration_branch, link_build
from protected_review import (
    ANALYSIS_ID, ReviewFailure, canonical_json, check_complete_result, commit_tree, load_policy,
    matches, preservation_contract, review_request, unique_object, verify_review_signature,
)


MIB = 1024 * 1024
MAX_ARCHIVE = 64 * MIB
REQUIRED_FILES = {
    "main.go", "go.mod", BINARY_NAME, "build-receipt.json", "authority-review.json",
    "integration-receipt.json",
}
DECISION_FILES = {"review-request.json", "decision.sig"}
FILE_LIMITS = {"main.go": 32 * MIB, BINARY_NAME: 64 * MIB}
NATIVE_FIELDS = {
    "schemaVersion", "candidateRepository", "candidateCommit", "baselineCommit", "entry",
    "sourcePolicySha256", "buildProfileSha256", "verification", "goSource", "build", "artifact",
    "receiptId",
}


def invalid_constant(value):
    raise ValueError("invalid JSON constant")


def read_object(raw):
    value = json.loads(raw, object_pairs_hook=unique_object, parse_constant=invalid_constant)
    if not isinstance(value, dict):
        raise ValueError("expected JSON object")
    return value


def canonical_object(path):
    data = path.read_bytes()
    value = read_object(data)
    if canonical_json(value) != data:
        raise ReviewFailure("noncanonical_bundle_evidence")
    return value


def unpack_archive(path, bundle, *, required_files=REQUIRED_FILES, file_limits=FILE_LIMITS, optional_files=DECISION_FILES):
    try:
        with ZipFile(path) as archive:
            members = archive.infolist()
            names = {member.filename for member in members}
            if len(names) != len(members) or names not in (required_files, required_files | optional_files):
                raise ReviewFailure("invalid_bundle_inventory")
            for member in members:
                unix_kind = stat.S_IFMT(member.external_attr >> 16)
                if (member.filename != member.orig_filename or member.is_dir()
                        or unix_kind not in (0, stat.S_IFREG)
                        or member.compress_type not in (ZIP_STORED, ZIP_DEFLATED)
                        or member.file_size > file_limits.get(member.filename, 16 * MIB)):
                    raise ReviewFailure("invalid_bundle_member")
                with archive.open(member) as source, (bundle / member.filename).open("xb") as output:
                    shutil.copyfileobj(source, output)
    except (BadZipFile, EOFError, RuntimeError, zlib.error) as err:
        raise ReviewFailure("invalid_bundle_archive") from err


def validate_review(bundle, policy, policy_digest, candidate, objects, tree, controls, signers):
    review = canonical_object(bundle / "authority-review.json")
    preservation = review["preservation"]
    verdict = review["verdict"]
    if (type(review["schemaVersion"]) is not int or review["schemaVersion"] != 1
            or verdict not in ("preserved", "authorized") or "reason" in review
            or review["candidateRepository"] != policy["candidateRepository"]
            or review["candidateCommit"] != candidate or review["baselineCommit"] != policy["baselineCommit"]
            or review["policySha256"] != policy_digest or review["verifierSha256"] != policy["verifierSha256"]
            or type(preservation["schemaVersion"]) is not int or preservation["schemaVersion"] != 1
            or preservation["verdict"] != ("preserved" if verdict == "preserved" else "review_required")):
        raise ReviewFailure("integration_receipt_mismatch")

    analysis = preservation["head"]["identity"]["analysisId"]
    if not matches(ANALYSIS_ID, analysis):
        raise ReviewFailure("invalid_verifier_result")
    contract = preservation_contract(policy, policy["baselineAnalysisId"], analysis)
    changes = check_complete_result(preservation, contract, json.dumps(contract).encode("utf-8"))

    decision_files = {name for name in DECISION_FILES if (bundle / name).exists()}
    if verdict == "authorized":
        if decision_files != DECISION_FILES:
            raise ReviewFailure("missing_review_decision")
        signature = capture_review_input(objects, tree, f"decisions/{candidate}.sig", controls)
        request = review_request(review, changes)
        if ((bundle / "decision.sig").read_bytes() != signature.read_bytes()
                or (bundle / "review-request.json").read_bytes() != request
                or review["reviewRequestSha256"] != sha256(request)
                or review["reviewAuthorization"] != verify_review_signature(request, signature, signers)):
            raise ReviewFailure("review_decision_mismatch")
    elif decision_files or "reviewAuthorization" in review or "reviewRequestSha256" in review:
        raise ReviewFailure("unexpected_review_decision")
    return review


def validate_native(bundle, review, profile):
    receipt = canonical_object(bundle / "build-receipt.json")
    expected_build = {
        "goVersion": profile["goVersion"],
        "goArchiveSha256": profile["goArchiveSha256"],
        "moduleFileDigest": "sha256:" + sha256(GO_MODULE),
        "telemetryMode": "off", "environment": GO_ENV, "flags": list(GO_BUILD_FLAGS),
    }
    artifact = receipt["artifact"]
    if (set(receipt) != NATIVE_FIELDS or type(receipt["schemaVersion"]) is not int or receipt["schemaVersion"] != 1
            or receipt["build"] != expected_build
            or set(artifact) != {"name", "kind", "size", "digest"}
            or artifact["name"] != BINARY_NAME or artifact["kind"] != "go-native-executable"
            or type(artifact["size"]) is not int or artifact["size"] <= 0
            or (bundle / "go.mod").read_bytes() != GO_MODULE):
        raise ReviewFailure("native_bundle_mismatch")
    recorded_id = receipt.pop("receiptId")
    if recorded_id != "splash-native-build-v1:sha256:" + sha256(canonical_json(receipt)):
        raise ReviewFailure("native_bundle_mismatch")

    artifact = dict(receipt["goSource"], source=(bundle / "main.go").read_bytes().decode("utf-8"))
    validate_emission(
        {"schemaVersion": 1, "verification": receipt["verification"], "artifact": artifact},
        review["preservation"]["head"], review["verifierSha256"],
    )


def check_native_target(executable):
    with executable.open("rb") as artifact:
        header = artifact.read(64)
    # The native profile requires an ELF64 little-endian executable for x86-64.
    if len(header) != 64 or header[:7] != b"\x7fELF\x02\x01\x01" or header[7] not in (0, 3):
        raise ReviewFailure("native_target_mismatch")
    elf_type, machine, version = struct.unpack_from("<HHI", header, 16)
    if elf_type not in (2, 3) or machine != 62 or version != 1:
        raise ReviewFailure("native_target_mismatch")


def verify_bundle(bundle, config, candidate, review_objects, controls):
    revision = config["reviewRevision"]
    controls.mkdir()
    try:
        tree = commit_tree(review_objects, revision)
        policy_path, profile_path, integration_path, signers = (
            capture_review_input(review_objects, tree, name, controls)
            for name in ("policy.json", "native-build.json", "integration.json", "allowed_signers")
        )
        policy, policy_digest = load_policy(policy_path)
        profile, profile_digest = load_profile(profile_path)
        ref = integration_branch(integration_path, review_objects)
        if policy["candidateRepository"] != config["candidateRepository"] or ref != config["candidateRef"]:
            raise ReviewFailure("protected_integration_input_mismatch")
        review = validate_review(bundle, policy, policy_digest, candidate, review_objects, tree, controls, signers)
        validate_native(bundle, review, profile)
        link = link_build(bundle, review, policy, profile_digest, config["reviewRepository"], revision,
                          ref, digest_file(signers))
        if (bundle / "integration-receipt.json").read_bytes() != canonical_json(link):
            raise ReviewFailure("integration_receipt_mismatch")
        check_native_target(bundle / BINARY_NAME)
    except (AttributeError, KeyError, RecursionError, TypeError, ValueError) as err:
        raise ReviewFailure("invalid_bundle_evidence") from err
    return link
