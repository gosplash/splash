"""Provision pinned aggregate shadow evidence on a protected reviewer branch."""

import argparse
from io import BytesIO
import os
import re
from pathlib import Path
import stat
import sys
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZIP_DEFLATED, ZIP_STORED, ZipFile
import zlib

from promotion_evidence import read_object
from protected_build import sha256
from protected_closed_vm import capture_blob, exact_tree
from protected_closed_vm_hosted import (
    execute, fetch_public, public_git_env, read_context, stage_worker_source, verify_review_context,
)
from protected_promotion import GitHub, authenticate_run_artifact
from protected_review import COMMIT_ID, SHA256, ReviewFailure, canonical_json, matches, read_regular

WORKFLOW = ".github/workflows/aggregate-shadow-review.yml"
PUBLISHER = "gosplash/splash"
PUBLISHER_ID = 1199033514
PUBLISHER_REF = "master"
PUBLISHER_URL = "https://github.com/" + PUBLISHER
POLICY = "aggregate-shadow-review.json"
ARCHIVE = "splash-aggregate-shadow-evidence.zip"
PREPARATION_ARCHIVE = "splash-aggregate-shadow-preparation.zip"
HEAD_REF = re.compile(r"refs/heads/[A-Za-z0-9][A-Za-z0-9._/-]{0,179}")
SIDES = ("prior", "current")
CONTROLS = ("outside-capture", "dormant-helper", "imported-arithmetic", "propagated-result",
            "removed-call", "tighter-output-budget")
LANES = ("vm-source", "vm-artifact", "vm-go-embedding")
PAIRS = {(control, lane) for control in CONTROLS for lane in LANES}
ARCHIVE_LIMIT = 512 * 1024
WRAPPER_LIMIT = ARCHIVE_LIMIT + 64 * 1024
REPORT_LIMIT = 64 * 1024


def positive_integer(value):
    return type(value) is int and 0 < value < 10**19


def hosted_context(env):
    context = read_context(env, workflow_path=WORKFLOW)
    if context["repositoryId"] == PUBLISHER_ID or context["repository"].lower() == PUBLISHER:
        raise ReviewFailure("independent_reviewer_required")
    return context


def verify_dispatch(context, provider):
    verify_review_context(context, provider)
    run_id = context["run"]["id"]
    run = provider.get(f"repos/{context['repository']}/actions/runs/{run_id}/attempts/1")
    workflow_id = run.get("workflow_id")
    expected = {
        "id": run_id, "run_attempt": 1, "event": "workflow_dispatch",
        "head_branch": context["branch"], "head_sha": context["revision"],
    }
    if (not positive_integer(workflow_id) or any(run.get(key) != value for key, value in expected.items())
            or run.get("path") not in (WORKFLOW, f"{WORKFLOW}@{context['branch']}")
            or any(run[repo]["id"] != context["repositoryId"] for repo in ("repository", "head_repository"))):
        raise ReviewFailure("review_dispatch_mismatch")
    return workflow_id


def load_policy(raw):
    try:
        policy = read_object(raw)
        assessor, artifacts, comparison = (policy[key] for key in ("assessor", "artifactIds", "comparison"))
        fields = {"schemaVersion", "assessor", "artifactIds", "comparison"}
        prospective = policy.get("currentPreparation") is True
        if prospective:
            fields.add("currentPreparation")
        if (set(policy) != fields
                or type(policy["schemaVersion"]) is not int or policy["schemaVersion"] != 1
                or set(assessor) != {"revision", "tree"}
                or any(not matches(COMMIT_ID, assessor[key]) for key in assessor)
                or set(artifacts) != set(SIDES)
                or any(not positive_integer(artifacts[side]) for side in SIDES)
                or artifacts["prior"] == artifacts["current"]
                or set(comparison) != {"schemaVersion", *SIDES}
                or type(comparison["schemaVersion"]) is not int or comparison["schemaVersion"] != 1):
            raise ValueError("invalid policy")
        for side in SIDES:
            pin = comparison[side]
            fields = {"revision", "tree", "archiveSha256", "runId", "attempt"}
            if prospective and side == "current":
                fields.add("sourceRef")
            if (set(pin) != fields
                    or not matches(COMMIT_ID, pin["revision"]) or not matches(COMMIT_ID, pin["tree"])
                    or not matches(SHA256, pin["archiveSha256"])
                    or any(not positive_integer(pin[key]) for key in ("runId", "attempt"))):
                raise ValueError("invalid archive pin")
            if "sourceRef" in pin and not matches(HEAD_REF, pin["sourceRef"]):
                raise ValueError("invalid preparation source ref")
        if any(comparison["prior"][field] == comparison["current"][field]
               for field in ("revision", "runId", "archiveSha256")):
            raise ValueError("duplicate archive pin")
    except (AttributeError, KeyError, TypeError, ValueError, RecursionError) as error:
        raise ReviewFailure("invalid_review_policy") from error
    return policy


def policy_from_revision(revision):
    env = public_git_env()
    objects = Path(os.fsdecode(execute(["git", "rev-parse", "--absolute-git-dir"],
                                       "review_checkout_unavailable", env=env, timeout=15).strip()))
    head = execute(["git", "--no-replace-objects", "--git-dir", objects, "rev-parse", "HEAD"],
                   "review_checkout_unavailable", env=env, timeout=15).decode("ascii").strip()
    if head != revision:
        raise ReviewFailure("review_checkout_mismatch")
    _, data = capture_blob(objects, exact_tree(objects, revision), POLICY, 4096)
    if data is None:
        raise ReviewFailure("review_policy_unavailable")
    return data


def inner_archive(wrapper, expected_digest, archive_name=ARCHIVE):
    try:
        with ZipFile(BytesIO(wrapper)) as bundle:
            members = bundle.infolist()
            if len(members) != 1:
                raise ReviewFailure("invalid_producer_archive_inventory")
            member = members[0]
            kind = stat.S_IFMT(member.external_attr >> 16)
            if (member.filename != archive_name or member.orig_filename != archive_name
                    or kind not in (0, stat.S_IFREG) or member.flag_bits & 1
                    or member.compress_type not in (ZIP_STORED, ZIP_DEFLATED)
                    or not 0 < member.file_size <= ARCHIVE_LIMIT):
                raise ReviewFailure("invalid_producer_archive_member")
            with bundle.open(member) as source:
                data = source.read(ARCHIVE_LIMIT + 1)
            if len(data) != member.file_size or sha256(data) != expected_digest:
                raise ReviewFailure("producer_archive_digest_mismatch")
            return data
    except (BadZipFile, EOFError, OSError, RuntimeError, zlib.error) as error:
        raise ReviewFailure("invalid_producer_archive") from error


def acquire_archive(provider, pin, artifact_id, directory, side, *, prepare_only=False):
    branch = pin["sourceRef"].removeprefix("refs/heads/") if prepare_only else PUBLISHER_REF
    policy = {"reviewRepository": PUBLISHER, "reviewRepositoryId": PUBLISHER_ID,
              "reviewBranch": branch, "reviewRevision": pin["revision"]}
    archive_name = PREPARATION_ARCHIVE if prepare_only else ARCHIVE
    name = f"{archive_name.removesuffix('.zip')}-{pin['attempt']}"
    route, artifact = authenticate_run_artifact(provider, policy, pin["runId"], artifact_id, name, WRAPPER_LIMIT)
    size = artifact["size_in_bytes"]
    path = directory / f"{side}-wrapper.zip"
    provider.download(route + "/zip", path, limit=size)
    wrapper = read_regular(path, size)
    outer_digest = "sha256:" + sha256(wrapper)
    if len(wrapper) != size or outer_digest != artifact["digest"]:
        raise ReviewFailure("producer_wrapper_digest_mismatch")
    return inner_archive(wrapper, pin["archiveSha256"], archive_name), {"id": artifact_id, "wrapperSha256": outer_digest}


def run_assessment(policy, staged, workspace):
    assessor = policy["assessor"]
    objects = workspace / "publisher.git"
    revisions = dict.fromkeys((assessor["revision"], *(policy["comparison"][side]["revision"] for side in SIDES)))
    fetch_public(objects, PUBLISHER_URL, *revisions, reason="producer_git_unavailable")
    if exact_tree(objects, assessor["revision"]) != assessor["tree"]:
        raise ReviewFailure("assessor_tree_mismatch")
    source, _ = stage_worker_source(objects, assessor["revision"], workspace)
    env = {**public_git_env(), "GIT_DIR": str(objects)}
    if "GH_TOKEN" in os.environ:
        env["GH_TOKEN"] = os.environ["GH_TOKEN"]
    mode_arguments = ["--current-preparation"] if policy.get("currentPreparation") else []
    return execute(
        [sys.executable, "-B", "-E", "-s", str(source / "benchmarks/compiler/aggregate_shadow_applicability.py"),
         "--policy", str(staged / "comparison.json"),
         "--prior-archive", str(staged / "prior.zip"), "--current-archive", str(staged / "current.zip"),
         *mode_arguments],
        "aggregate_assessment_failed", cwd=source, env=env, timeout=240,
    )


def check_report(report, comparison, comparison_sha, *, current_preparation=False):
    rows = report.get("rows")
    mode = "prospective" if current_preparation else "shadow"
    if (type(report.get("schemaVersion")) is not int or report["schemaVersion"] != 1 or report.get("mode") != mode
            or report.get("fullReplayRequired") is not True or report.get("ordinaryFullCIRequired") is not True
            or report.get("policySha256") != comparison_sha
            or any(report.get(side) != comparison[side] for side in SIDES)
            or not isinstance(rows, list) or len(rows) != len(PAIRS)
            or {(row["control"], row["lane"]) for row in rows} != PAIRS
            or any(row["status"] not in ("applicable", "fresh_replay_required") for row in rows)
            or (current_preparation and any(row.get("currentObservation") != "not_run" for row in rows))):
        raise ReviewFailure("aggregate_assessment_mismatch")


def verify_staged(staged, expected):
    try:
        if staged.is_symlink() or {member.name for member in staged.iterdir()} != set(expected):
            raise ValueError("unexpected staged inventory")
        if any(read_regular(staged / name, len(data)) != data for name, data in expected.items()):
            raise ValueError("changed staged input")
    except (OSError, ValueError) as error:
        raise ReviewFailure("staged_evidence_mismatch") from error


def publish(context, provider, output):
    workflow_id = verify_dispatch(context, provider)
    raw_policy = policy_from_revision(context["revision"])
    policy = load_policy(raw_policy)
    raw_comparison = canonical_json(policy["comparison"])
    prospective = policy.get("currentPreparation") is True
    artifacts = {}
    inputs = {POLICY: raw_policy, "comparison.json": raw_comparison}
    with TemporaryDirectory(prefix=".aggregate-review-", dir=output.parent) as scratch:
        workspace = Path(scratch)
        staged = workspace / "evidence"
        staged.mkdir()
        for side in SIDES:
            data, artifacts[side] = acquire_archive(provider, policy["comparison"][side],
                                                   policy["artifactIds"][side], workspace, side,
                                                   prepare_only=prospective and side == "current")
            inputs[f"{side}.zip"] = data
        for name, data in inputs.items():
            (staged / name).write_bytes(data)
        report = run_assessment(policy, staged, workspace)
        if len(report) > REPORT_LIMIT:
            raise ReviewFailure("aggregate_assessment_oversized")
        check_report(read_object(report), policy["comparison"], sha256(raw_comparison),
                     current_preparation=prospective)
        verify_staged(staged, inputs)
        (staged / "assessment.json").write_bytes(report)
        receipt = {
            "schemaVersion": 1, "mode": "prospective" if prospective else "shadow",
            "review": {**context, "workflowId": workflow_id},
            "assessor": policy["assessor"], "producerArtifacts": artifacts,
            "filesSha256": {name: sha256(data) for name, data in {**inputs, "assessment.json": report}.items()},
            "fullReplayRequired": True, "ordinaryFullCIRequired": True,
        }
        (staged / "review-receipt.json").write_bytes(canonical_json(receipt))
        if verify_dispatch(context, provider) != workflow_id:
            raise ReviewFailure("review_dispatch_mismatch")
        if output.exists() or output.is_symlink():
            raise ReviewFailure("review_output_exists")
        staged.rename(output)
        return receipt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    try:
        output = args.output.parent.resolve(strict=True) / args.output.name
        publish(hosted_context(os.environ), GitHub(), output)
    except ReviewFailure as error:
        parser.exit(1, f"protected aggregate shadow: {error.reason}\n")
    except (KeyError, OSError, TypeError, ValueError, RecursionError):
        parser.exit(1, "protected aggregate shadow: review evidence unavailable\n")


if __name__ == "__main__":
    main()
