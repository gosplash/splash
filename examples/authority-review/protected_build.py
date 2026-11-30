"""Build exact verified Splash output with a protected, pinned Go toolchain."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory

from protected_review import (
    ANALYSIS_ID, COMMIT_ID, SHA256, ReviewFailure, canonical_json, check_capture,
    invoke, literal_path, load_policy, matches, review_source_trees, unique_object,
    write_snapshot,
)


GO_VERSION = re.compile(r"go[0-9]+\.[0-9]+(?:\.[0-9]+)?")
SOURCE_ID = re.compile(r"splash-source-v1:sha256:[0-9a-f]{64}")
VERIFICATION_FIELDS = (
    "analysisId", "compilerDigest", "rulesVersion", "scope", "effectCoverage",
)
GO_MODULE = b"module splashbuild\n\ngo 1.22\n"
GO_ENV = {
    "CGO_ENABLED": "0",
    "GO111MODULE": "on",
    "GOAMD64": "v1",
    "GOARCH": "amd64",
    "GOENV": "off",
    "GOOS": "linux",
    "GOPROXY": "off",
    "GOSUMDB": "off",
    "GOTOOLCHAIN": "local",
    "GOWORK": "off",
}
GO_BUILD_FLAGS = ("-trimpath", "-buildvcs=false", "-mod=readonly", "-pgo=off")
BINARY_NAME = "splash-app"


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def digest_file(path, copy=None):
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
            if copy is not None:
                copy.write(chunk)
    return digest.hexdigest()


def load_profile(path):
    try:
        raw = path.read_bytes()
        profile = json.loads(raw, object_pairs_hook=unique_object)
        if (not isinstance(profile, dict)
                or set(profile) != {"schemaVersion", "goVersion", "goArchiveUrl", "goArchiveSha256"}
                or type(profile["schemaVersion"]) is not int or profile["schemaVersion"] != 1
                or not matches(GO_VERSION, profile["goVersion"])
                or not matches(SHA256, profile["goArchiveSha256"])
                or not isinstance(profile["goArchiveUrl"], str)
                or not profile["goArchiveUrl"].startswith("https://")):
            raise ValueError("invalid Go toolchain profile")
    except (OSError, ValueError) as err:
        raise ReviewFailure("invalid_build_profile") from err
    return profile, sha256(raw)


def manifest_identity(prefix, *fields):
    """Encode each UTF-8 field with the Go manifest's unsigned varint length."""
    digest = hashlib.sha256()
    for field in (prefix, *fields):
        data = field.encode("utf-8")
        size = len(data)
        while size >= 128:
            digest.update(bytes(((size & 127) | 128,)))
            size >>= 7
        digest.update(bytes((size,)))
        digest.update(data)
    return prefix + digest.hexdigest()


def validate_emission_verification(verification, checked, verifier_sha256):
    identity = checked["identity"]
    coverage = checked.get("effectCoverage")
    if (not isinstance(verification, dict)
            or set(verification) != {"sourceId", "verificationId", *VERIFICATION_FIELDS}
            or not matches(SOURCE_ID, verification["sourceId"])
            or not matches(ANALYSIS_ID, verification["analysisId"])
            or any(verification[key] != identity.get(key) for key in ("sourceId", "analysisId"))
            or verification["compilerDigest"] != "sha256:" + verifier_sha256
            or not isinstance(verification["rulesVersion"], str) or not verification["rulesVersion"]
            or verification["scope"] != "required-source-policies"
            or verification["effectCoverage"] not in ("complete", "incomplete")
            or not isinstance(coverage, dict) or verification["effectCoverage"] != coverage.get("status")):
        raise ReviewFailure("invalid_emission")
    try:
        verification_id = manifest_identity(
            "splash-verification-v1:sha256:", *(verification[field] for field in VERIFICATION_FIELDS),
        )
    except UnicodeError as err:
        raise ReviewFailure("invalid_emission") from err
    if verification["verificationId"] != verification_id:
        raise ReviewFailure("invalid_emission")
    return verification_id


def validate_emission(report, checked, verifier_sha256):
    verification = report.get("verification")
    artifact = report.get("artifact")
    if (set(report) != {"schemaVersion", "verification", "artifact"}
            or type(report["schemaVersion"]) is not int or report["schemaVersion"] != 1
            or not isinstance(artifact, dict) or set(artifact) != {"source", "kind", "digest", "artifactId"}
            or artifact["kind"] != "go-executable-source" or not isinstance(artifact["source"], str)):
        raise ReviewFailure("invalid_emission")
    verification_id = validate_emission_verification(verification, checked, verifier_sha256)
    try:
        generated = artifact["source"].encode("utf-8")
    except UnicodeError as err:
        raise ReviewFailure("invalid_emission") from err

    source_digest = "sha256:" + sha256(generated)
    artifact_id = manifest_identity(
        "splash-artifact-v1:sha256:", verification_id, artifact["kind"], source_digest,
    )
    if artifact["digest"] != source_digest or artifact["artifactId"] != artifact_id:
        raise ReviewFailure("invalid_emission")
    return generated, {key: artifact[key] for key in ("kind", "digest", "artifactId")}, verification


def unpack_toolchain(source, workspace, expected_digest):
    captured = workspace / "go.tar.gz"
    with captured.open("xb") as output:
        digest = digest_file(source, copy=output)
    if digest != expected_digest:
        raise ReviewFailure("go_archive_digest_mismatch")

    try:
        with tarfile.open(captured, "r:gz") as archive:
            for member in archive:
                if not literal_path(member.name) or Path(member.name).parts[0] != "go":
                    raise ReviewFailure("invalid_go_archive")
                path = workspace / member.name
                if member.isdir():
                    path.mkdir(parents=True, exist_ok=True)
                elif member.isfile():
                    path.parent.mkdir(parents=True, exist_ok=True)
                    with archive.extractfile(member) as contents, path.open("xb") as output:
                        shutil.copyfileobj(contents, output)
                    path.chmod(member.mode & 0o755)
                else:
                    raise ReviewFailure("invalid_go_archive")
    except (EOFError, OSError, tarfile.TarError) as err:
        raise ReviewFailure("invalid_go_archive") from err
    return workspace / "go"


def prepare_go_toolchain(profile, archive, workspace, source, *, timeout=None):
    go_root = unpack_toolchain(archive, workspace, profile["goArchiveSha256"])
    env = dict(GO_ENV, GOROOT=str(go_root))
    for variable in ("GOCACHE", "GOPATH", "GOTMPDIR", "XDG_CONFIG_HOME"):
        directory = workspace / variable
        directory.mkdir()
        env[variable] = str(directory)
    go = go_root / "bin/go"
    telemetry = subprocess.run(
        [go, "telemetry", "off"], cwd=source, env=env,
        capture_output=True, stdin=subprocess.DEVNULL, timeout=timeout,
    )
    if telemetry.returncode or telemetry.stderr:
        raise ReviewFailure("go_telemetry_configuration_failed")
    version = subprocess.run([go, "version"], cwd=source, env=env, capture_output=True,
                             stdin=subprocess.DEVNULL, timeout=timeout)
    expected = "go version " + profile["goVersion"] + " linux/amd64"
    if version.returncode or version.stdout != (expected + "\n").encode("ascii") or version.stderr:
        raise ReviewFailure("go_toolchain_mismatch")
    return go, env


def compile_native(profile, archive, workspace, bundle):
    go, env = prepare_go_toolchain(profile, archive, workspace, bundle)
    completed = subprocess.run(
        [go, "build", *GO_BUILD_FLAGS, "-o", BINARY_NAME, "."],
        cwd=bundle, env=env, capture_output=True, stdin=subprocess.DEVNULL,
    )
    if completed.returncode:
        raise ReviewFailure("native_compile_failed")
    return {
        "goVersion": profile["goVersion"],
        "goArchiveSha256": profile["goArchiveSha256"],
        "telemetryMode": "off",
        "moduleFileDigest": "sha256:" + sha256(GO_MODULE),
        "environment": GO_ENV,
        "flags": list(GO_BUILD_FLAGS),
    }


def create_build(policy_path, profile_path, objects, candidate, verifier_path, archive, output):
    policy, policy_digest = load_policy(policy_path)
    profile, profile_digest = load_profile(profile_path)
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
    with TemporaryDirectory(prefix=".splash-native-build-", dir=output.parent) as temporary:
        workspace = Path(temporary) / "work"
        workspace.mkdir()
        verifier = workspace / "splash"
        verifier.write_bytes(verifier_bytes)
        verifier.chmod(0o500)
        snapshot = workspace / "source"
        write_snapshot(objects, tree, snapshot, policy["sourceRoot"])
        entry = snapshot / policy["entry"]
        checked = check_capture(verifier, entry, "candidate")
        _, emission = invoke(verifier, "emit", entry, "--json", "--executable",
                             failure_reason="source_emission_failed")
        generated, go_source, verification = validate_emission(emission, checked, verifier_digest)
        bundle = Path(temporary) / "bundle"
        bundle.mkdir()
        (bundle / "main.go").write_bytes(generated)
        (bundle / "go.mod").write_bytes(GO_MODULE)
        build = compile_native(profile, archive, workspace, bundle)
        executable = bundle / BINARY_NAME
        receipt = {
            "schemaVersion": 1,
            "candidateRepository": policy["candidateRepository"],
            "candidateCommit": candidate,
            "baselineCommit": policy["baselineCommit"],
            "entry": policy["entry"],
            "sourcePolicySha256": policy_digest,
            "buildProfileSha256": profile_digest,
            "verification": verification,
            "goSource": go_source,
            "build": build,
            "artifact": {
                "name": BINARY_NAME,
                "kind": "go-native-executable",
                "digest": "sha256:" + digest_file(executable),
                "size": executable.stat().st_size,
            },
        }
        receipt["receiptId"] = "splash-native-build-v1:sha256:" + sha256(canonical_json(receipt))
        (bundle / "build-receipt.json").write_bytes(canonical_json(receipt))
        shutil.rmtree(workspace)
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
    parser.add_argument("--go-archive", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        create_build(
            args.policy, args.profile, args.objects, args.candidate,
            args.verifier, args.go_archive, args.output,
        )
    except ReviewFailure as failure:
        print(f"native build failed: {failure.reason}", file=sys.stderr)
        return 1
    except OSError:
        print("native build failed: build_input_or_output_unavailable", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
