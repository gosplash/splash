"""Independently authenticate, grade, and stage a protected Splash native release."""

import argparse
import os
from pathlib import Path
import re
import select
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory, TemporaryFile
from time import monotonic
from urllib.parse import quote
from uuid import uuid4

from promotion_evidence import MAX_ARCHIVE, read_object, unpack_archive, verify_bundle
from protected_build import BINARY_NAME, digest_file, sha256
from protected_integration import REVIEW_REPOSITORY
from protected_review import COMMIT_ID, REPOSITORY, SHA256, ReviewFailure, canonical_json, git, matches


DIGEST = re.compile(r"sha256:[0-9a-f]{64}")
IMAGE = re.compile(r"[a-z0-9][a-z0-9./_:-]*@sha256:[0-9a-f]{64}")
POLICY_FIELDS = {
    "schemaVersion", "reviewRepository", "reviewRepositoryId", "reviewBranch", "reviewRevision",
    "workflowId", "candidateRepository", "candidateRepositoryId", "candidateRef", "oracleImage",
    "oracleSha256",
}
INTEGRATION_WORKFLOW = ".github/workflows/integration-build.yml"
INTEGRATION_ARTIFACT = "splash-integration-build"
ORACLE_LIMIT = 64 * 1024
ORACLE_TIMEOUT = 10


class GitHub:
    @staticmethod
    def api_command(route):
        return ["gh", "api", "--hostname", "github.com", "--method", "GET",
                "-H", "Cache-Control: no-cache", route]

    def api(self, route, output=subprocess.PIPE):
        completed = subprocess.run(
            self.api_command(route), stdout=output, stderr=subprocess.PIPE, stdin=subprocess.DEVNULL, timeout=60,
        )
        if completed.returncode:
            raise ReviewFailure("github_evidence_unavailable")
        return completed.stdout

    def get(self, route):
        return read_object(self.api(route))

    def download(self, route, destination, *, limit=None):
        with destination.open("xb") as archive:
            if limit is None:
                self.api(route, output=archive)
                return
            deadline = monotonic() + 60
            with subprocess.Popen(self.api_command(route), stdout=subprocess.PIPE,
                                  stderr=subprocess.DEVNULL, stdin=subprocess.DEVNULL) as process:
                try:
                    remaining = limit
                    while select.select([process.stdout], [], [], max(0, deadline - monotonic()))[0]:
                        data = os.read(process.stdout.fileno(), min(remaining + 1, 64 * 1024))
                        if not data:
                            if process.wait(timeout=max(0, deadline - monotonic())):
                                raise ReviewFailure("github_evidence_unavailable")
                            return
                        remaining -= len(data)
                        if remaining < 0:
                            raise ReviewFailure("artifact_archive_mismatch")
                        archive.write(data)
                    raise ReviewFailure("github_evidence_unavailable")
                finally:
                    if process.poll() is None:
                        process.kill()

    def capture_review(self, policy, workspace):
        objects = workspace / "review.git"
        subprocess.run(
            ["git", "init", "--quiet", "--bare", objects],
            capture_output=True, stdin=subprocess.DEVNULL, check=True,
        )
        git(objects, "fetch", "--no-tags", "--depth=1", "https://github.com/" + policy["reviewRepository"],
            "refs/heads/" + policy["reviewBranch"] + ":refs/splash/review")
        head = git(objects, "rev-parse", "--verify", "refs/splash/review").decode("ascii").strip()
        if head != policy["reviewRevision"]:
            raise ReviewFailure("review_revision_mismatch")
        return objects


def load_inputs(path, oracle_path):
    policy_bytes = path.read_bytes()
    oracle_bytes = oracle_path.read_bytes()
    try:
        policy = read_object(policy_bytes)
        if (set(policy) != POLICY_FIELDS or type(policy["schemaVersion"]) is not int or policy["schemaVersion"] != 1
                or not matches(REVIEW_REPOSITORY, policy["reviewRepository"])
                or not matches(REPOSITORY, policy["candidateRepository"])
                or not matches(COMMIT_ID, policy["reviewRevision"])
                or not isinstance(policy["reviewBranch"], str) or not policy["reviewBranch"]
                or not isinstance(policy["candidateRef"], str)
                or not policy["candidateRef"].startswith("refs/heads/") or policy["candidateRef"] == "refs/heads/"
                or not matches(IMAGE, policy["oracleImage"])
                or not matches(SHA256, policy["oracleSha256"])
                or any(type(policy[key]) is not int or policy[key] <= 0
                       for key in ("reviewRepositoryId", "candidateRepositoryId", "workflowId"))):
            raise ValueError("invalid promotion policy")
        if policy["reviewRepositoryId"] == policy["candidateRepositoryId"]:
            raise ValueError("review and candidate repositories must be separate")
    except (KeyError, ValueError) as err:
        raise ReviewFailure("invalid_promotion_policy") from err
    if sha256(oracle_bytes) != policy["oracleSha256"]:
        raise ReviewFailure("oracle_digest_mismatch")
    try:
        oracle = read_object(oracle_bytes)
        cases = oracle["cases"]
        if (set(oracle) != {"schemaVersion", "cases"}
                or type(oracle["schemaVersion"]) is not int or oracle["schemaVersion"] != 1
                or not isinstance(cases, list) or not 1 <= len(cases) <= 16):
            raise ValueError("invalid oracle")
        for case in cases:
            if (not isinstance(case, dict) or set(case) != {"args", "stdin", "stdout"}
                    or not isinstance(case["args"], list) or len(case["args"]) > 32
                    or any(not isinstance(arg, str) or "\0" in arg or len(arg.encode("utf-8")) > 4096
                           for arg in case["args"])
                    or any(not isinstance(case[key], str) or len(case[key].encode("utf-8")) > ORACLE_LIMIT
                           for key in ("stdin", "stdout"))):
                raise ValueError("invalid oracle case")
    except (KeyError, ValueError) as err:
        raise ReviewFailure("invalid_oracle") from err
    return policy, sha256(policy_bytes), cases


def current_candidate(provider, policy):
    reviewer = policy["reviewRepository"]
    review_branch = policy["reviewBranch"]
    repo = provider.get("repos/" + reviewer)
    review = provider.get(f"repos/{reviewer}/branches/{quote(review_branch, safe='')}")
    if (repo.get("id") != policy["reviewRepositoryId"] or repo.get("full_name") != reviewer
            or repo.get("default_branch") != review_branch or review.get("name") != review_branch
            or review.get("protected") is not True or review["commit"]["sha"] != policy["reviewRevision"]):
        raise ReviewFailure("review_revision_mismatch")

    target = policy["candidateRepository"].removeprefix("https://github.com/").removesuffix(".git")
    branch = policy["candidateRef"].removeprefix("refs/heads/")
    repo = provider.get("repos/" + target)
    head = provider.get(f"repos/{target}/branches/{quote(branch, safe='')}")
    if (repo.get("id") != policy["candidateRepositoryId"] or repo.get("full_name") != target
            or head.get("name") != branch or not matches(COMMIT_ID, head["commit"]["sha"])):
        raise ReviewFailure("candidate_ref_unavailable")
    return head["commit"]["sha"]


def authenticate_run(provider, policy, run_id, *workflow_paths, exact_first_attempt=False):
    reviewer = policy["reviewRepository"]
    reviewer_id, branch, revision = (policy[key] for key in ("reviewRepositoryId", "reviewBranch", "reviewRevision"))
    route = f"repos/{reviewer}/actions/runs/{run_id}"
    run = provider.get(route + "/attempts/1" if exact_first_attempt else route)
    if (run.get("id") != run_id or run.get("status") != "completed" or run.get("conclusion") != "success"
            or type(run.get("run_attempt")) is not int or run["run_attempt"] != 1
            or run.get("event") != "workflow_dispatch"
            or run.get("workflow_id") != policy["workflowId"] or run.get("path") not in workflow_paths
            or run.get("head_branch") != branch or run.get("head_sha") != revision
            or run["repository"]["id"] != reviewer_id or run["head_repository"]["id"] != reviewer_id):
        raise ReviewFailure("run_metadata_mismatch")
    return run


def authenticate_run_artifact(provider, policy, run_id, artifact_id, artifact_name, max_archive):
    reviewer = policy["reviewRepository"]
    reviewer_id, branch, revision = (policy[key] for key in ("reviewRepositoryId", "reviewBranch", "reviewRevision"))
    artifact_route = f"repos/{reviewer}/actions/artifacts/{artifact_id}"
    artifact = provider.get(artifact_route)
    association = artifact.get("workflow_run")
    if (artifact.get("id") != artifact_id or artifact.get("name") != artifact_name
            or artifact.get("expired") is not False or not matches(DIGEST, artifact.get("digest"))
            or type(artifact.get("size_in_bytes")) is not int or not 0 < artifact["size_in_bytes"] <= max_archive
            or not isinstance(association, dict)
            or any(association.get(key) != value for key, value in (
                ("id", run_id), ("repository_id", reviewer_id), ("head_repository_id", reviewer_id),
                ("head_branch", branch), ("head_sha", revision),
            ))):
        raise ReviewFailure("artifact_metadata_mismatch")
    return artifact_route, artifact


def authenticate_artifact(provider, policy, run_id, artifact_id):
    authenticate_run(provider, policy, run_id, INTEGRATION_WORKFLOW)
    route, artifact = authenticate_run_artifact(provider, policy, run_id, artifact_id, INTEGRATION_ARTIFACT, MAX_ARCHIVE)
    return route, artifact["digest"], artifact["size_in_bytes"]


def check_case(command, stdin, expected):
    with TemporaryFile() as input_file:
        input_file.write(stdin)
        input_file.seek(0)
        with subprocess.Popen(command, stdin=input_file, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as running:
            try:
                deadline = monotonic() + ORACLE_TIMEOUT
                count = 0
                while True:
                    remaining = deadline - monotonic()
                    if remaining <= 0 or not select.select([running.stdout], [], [], remaining)[0]:
                        raise ReviewFailure("oracle_failed")
                    chunk = os.read(running.stdout.fileno(), min(65536, len(expected) - count + 1))
                    if not chunk:
                        break
                    if not expected.startswith(chunk, count):
                        raise ReviewFailure("oracle_failed")
                    count += len(chunk)
                if count != len(expected) or running.wait(timeout=max(0, deadline - monotonic())):
                    raise ReviewFailure("oracle_failed")
            except subprocess.TimeoutExpired as err:
                raise ReviewFailure("oracle_failed") from err
            finally:
                if running.poll() is None:
                    running.kill()


def grade_program(executable, image, cases):
    # Docker's allowlist gives the process only the checked executable and case input.
    for case in cases:
        name = "splash-oracle-" + uuid4().hex
        command = [
            "docker", "create", "--name", name, "--pull", "never", "--platform", "linux/amd64",
            "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
            "--user", "65534:65534", "--cpus", "1", "--memory", "128m", "--memory-swap", "128m",
            "--pids-limit", "32", "--log-driver", "none", "--interactive",
            "--mount", f"type=bind,source={executable},target=/candidate,readonly",
            "--entrypoint", "/candidate", image, *case["args"],
        ]
        passed = False
        try:
            created = subprocess.run(
                command, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                timeout=20,
            )
            if created.returncode:
                raise ReviewFailure("oracle_unavailable")
            check_case(["docker", "start", "--attach", "--interactive", name],
                       case["stdin"].encode("utf-8"), case["stdout"].encode("utf-8"))
            passed = True
        finally:
            try:
                removed = subprocess.run(
                    ["docker", "rm", "--force", name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                    stdin=subprocess.DEVNULL, timeout=10,
                )
                cleaned = removed.returncode == 0
            except (OSError, subprocess.TimeoutExpired):
                cleaned = False
            if passed and not cleaned:
                raise ReviewFailure("oracle_cleanup_failed")


def create_promotion(policy_path, oracle_path, run_id, artifact_id, output, *, provider=None, grader=grade_program):
    if any(type(value) is not int or value <= 0 for value in (run_id, artifact_id)):
        raise ReviewFailure("invalid_evidence_selector")
    if os.path.lexists(output):
        raise ReviewFailure("promotion_output_exists")
    if provider is None:
        provider = GitHub()
    policy, policy_digest, cases = load_inputs(policy_path, oracle_path)
    candidate = current_candidate(provider, policy)
    artifact_route, archive_digest, archive_size = authenticate_artifact(provider, policy, run_id, artifact_id)
    output = output.absolute()
    with TemporaryDirectory(prefix=".splash-promotion-", dir=output.parent) as temporary:
        root = Path(temporary)
        workspace = root / "evidence"
        workspace.mkdir()
        review_objects = provider.capture_review(policy, workspace)
        archive = workspace / "integration.zip"
        provider.download(artifact_route + "/zip", archive)
        if (archive.stat().st_size != archive_size or "sha256:" + digest_file(archive) != archive_digest):
            raise ReviewFailure("artifact_archive_mismatch")
        bundle = workspace / "bundle"
        bundle.mkdir()
        unpack_archive(archive, bundle)
        link = verify_bundle(bundle, policy, candidate, review_objects, workspace / "controls")

        release = root / "release"
        release.mkdir()
        executable = release / BINARY_NAME
        (bundle / BINARY_NAME).rename(executable)
        executable.chmod(0o555)
        grader(executable, policy["oracleImage"], cases)
        if "sha256:" + digest_file(executable) != link["files"][BINARY_NAME]:
            raise ReviewFailure("graded_binary_mismatch")
        if current_candidate(provider, policy) != candidate:
            raise ReviewFailure("candidate_advanced")
        if authenticate_artifact(provider, policy, run_id, artifact_id) != (artifact_route, archive_digest, archive_size):
            raise ReviewFailure("artifact_metadata_mismatch")

        receipt = {
            "schemaVersion": 1, "candidateRepository": policy["candidateRepository"],
            "candidateRepositoryId": policy["candidateRepositoryId"], "candidateRef": policy["candidateRef"],
            "candidateCommit": candidate, "reviewRepository": policy["reviewRepository"],
            "reviewRepositoryId": policy["reviewRepositoryId"], "reviewRevision": policy["reviewRevision"],
            "workflowId": policy["workflowId"], "runId": run_id, "artifactId": artifact_id,
            "archiveDigest": archive_digest, "integrationId": link["integrationId"],
            "reviewVerdict": link["verdict"], "contractId": link["contractId"],
            "promotionPolicySha256": policy_digest, "oracleImage": policy["oracleImage"],
            "oracleSha256": policy["oracleSha256"], "oracleCaseCount": len(cases),
            "artifact": {"name": BINARY_NAME, "kind": "go-native-executable",
                         "digest": link["files"][BINARY_NAME],
                         "size": executable.stat().st_size},
        }
        receipt["promotionId"] = "splash-promotion-v1:sha256:" + sha256(canonical_json(receipt))
        (release / "promotion-receipt.json").write_bytes(canonical_json(receipt))
        shutil.rmtree(workspace)
        if os.path.lexists(output):
            raise ReviewFailure("promotion_output_exists")
        release.rename(output)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--policy", type=Path, required=True)
    parser.add_argument("--oracle", type=Path, required=True)
    parser.add_argument("--run-id", type=int, required=True)
    parser.add_argument("--artifact-id", type=int, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        create_promotion(args.policy, args.oracle, args.run_id, args.artifact_id, args.output)
    except ReviewFailure as failure:
        print(f"promotion failed: {failure.reason}", file=sys.stderr)
        return 1
    except (AttributeError, KeyError, OSError, RecursionError, TypeError, ValueError, subprocess.SubprocessError):
        print("promotion failed: promotion_input_or_provider_unavailable", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
