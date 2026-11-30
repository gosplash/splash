"""Provision an authenticated reviewer context for a fresh closed pure-VM shadow run."""

import argparse
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
from tempfile import TemporaryDirectory
from urllib.parse import quote

from promotion_evidence import read_object
from protected_build import GO_ENV, digest_file, load_profile as load_go_profile, prepare_go_toolchain
from protected_closed_vm import (
    LEDGER_LIMIT, WORKER_LIMIT, capture_blob, captured_git, digest, exact_tree, load_profile, read_regular,
    run_shadow,
)
from protected_integration import REVIEW_REPOSITORY
from protected_promotion import GitHub
from protected_review import COMMIT_ID, REPOSITORY, ReviewFailure, canonical_json, literal_path, matches


WORKFLOW_PATH = ".github/workflows/closed-vm-shadow.yml"
WORKER_REPOSITORY = "https://github.com/gosplash/splash"
WORKER_FLAGS = ("-trimpath", "-buildvcs=false")
NATIVE_PROFILE = "native-build.json"
PLATFORM = "linux/amd64"
ARCHIVE_LIMIT = 128 * 1024 * 1024
DECIMAL_ID = re.compile(r"[1-9][0-9]{0,18}")


def read_context(env):
    branch, repository = env.get("REVIEW_DEFAULT_BRANCH", ""), env.get("GITHUB_REPOSITORY")
    revision = env.get("GITHUB_SHA")
    ref = "refs/heads/" + branch
    workflow = f"{repository}/{WORKFLOW_PATH}@{ref}"
    if (env.get("GITHUB_EVENT_NAME") != "workflow_dispatch" or env.get("GITHUB_RUN_ATTEMPT") != "1"
            or not branch or env.get("GITHUB_REF") != ref or not matches(REVIEW_REPOSITORY, repository)
            or not matches(DECIMAL_ID, env.get("GITHUB_REPOSITORY_ID")) or not matches(COMMIT_ID, revision)
            or not matches(DECIMAL_ID, env.get("GITHUB_RUN_ID")) or env.get("GITHUB_WORKFLOW_REF") != workflow
            or env.get("GITHUB_WORKFLOW_SHA") != revision):
        raise ReviewFailure("invalid_hosted_context")
    return {"repository": repository, "repositoryId": int(env["GITHUB_REPOSITORY_ID"]),
            "branch": branch, "revision": revision, "workflow": WORKFLOW_PATH,
            "run": {"id": int(env["GITHUB_RUN_ID"]), "attempt": 1}}


def verify_review_context(context, provider):
    route = "repos/" + context["repository"]
    repo = provider.get(route)
    branch = provider.get(route + "/branches/" + quote(context["branch"], safe=""))
    commit = branch.get("commit")
    if (repo.get("id") != context["repositoryId"] or repo.get("full_name") != context["repository"]
            or repo.get("default_branch") != context["branch"] or branch.get("name") != context["branch"]
            or branch.get("protected") is not True or not isinstance(commit, dict)
            or commit.get("sha") != context["revision"]):
        raise ReviewFailure("review_revision_mismatch")


def public_git_env():
    return {"PATH": os.environ["PATH"], "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_TERMINAL_PROMPT": "0", "GIT_NO_LAZY_FETCH": "1"}


def execute(command, reason, *, timeout, env=None, cwd=None):
    try:
        return subprocess.run(
            command, timeout=timeout, env=env, cwd=cwd, check=True,
            stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        ).stdout
    except (OSError, subprocess.SubprocessError) as err:
        raise ReviewFailure(reason) from err


def fetch_public(objects, repository, *selectors, reason):
    if not matches(REPOSITORY, repository):
        raise ReviewFailure(reason)
    env = public_git_env()
    execute(["git", "init", "--quiet", "--bare", "--template=", objects], reason, env=env, timeout=15)
    execute(["git", "--git-dir", objects, "-c", "protocol.allow=never", "-c", "protocol.https.allow=always",
             "-c", "http.followRedirects=false", "fetch", "--quiet", "--no-tags", "--depth=1",
             repository, *selectors], reason, env=env, timeout=120)


def provision_candidate(profile, workspace):
    objects = workspace / "candidate.git"
    ref = profile["candidateRef"]
    fetch_public(objects, profile["candidateRepository"], profile["baselineCommit"], f"{ref}:{ref}",
                 reason="candidate_capture_unavailable")
    return objects


def stage_worker_source(objects, revision, workspace):
    tree = exact_tree(objects, revision)
    archive = workspace / "worker-source.tar"
    execute(["git", "--no-replace-objects", "--git-dir", objects, "archive", "--format=tar",
             "--output", archive, revision], "worker_source_unavailable", env=public_git_env(), timeout=60)
    if archive.stat().st_size > ARCHIVE_LIMIT:
        raise ReviewFailure("worker_archive_too_large")
    source = workspace / "worker-source"
    source.mkdir()
    try:
        with tarfile.open(archive, "r:") as captured:
            for member in captured:
                if not literal_path(member.name):
                    raise ReviewFailure("invalid_worker_archive")
                destination = source / member.name
                if member.isdir():
                    destination.mkdir(parents=True, exist_ok=True)
                elif member.isfile():
                    destination.parent.mkdir(parents=True, exist_ok=True)
                    with captured.extractfile(member) as contents, destination.open("xb") as target:
                        shutil.copyfileobj(contents, target)
                    destination.chmod(member.mode & 0o755)
                else:
                    raise ReviewFailure("invalid_worker_archive")
    except (EOFError, OSError, tarfile.TarError) as err:
        raise ReviewFailure("invalid_worker_archive") from err
    return source, {"sourceTree": tree, "archiveDigest": "sha256:" + digest_file(archive)}


def compile_worker(toolchain, archive, workspace, source):
    go_root = workspace / "toolchain"
    go_root.mkdir()
    go, env = prepare_go_toolchain(toolchain, archive, go_root, source, timeout=15)
    worker = workspace / "splash-linux-amd64"
    execute([go, "build", *WORKER_FLAGS, "-o", worker, "./cmd/splash"],
            "worker_compile_failed", env=env, cwd=source, timeout=180)
    return worker


def provision_worker(profile, toolchain, workspace, record):
    reporter_objects = workspace / "worker.git"
    revision = profile["workerRevision"]
    fetch_public(reporter_objects, WORKER_REPOSITORY, revision, reason="worker_source_unavailable")
    source, manifest = stage_worker_source(reporter_objects, revision, workspace)
    record.update(manifest)
    archive = workspace / "approved-go.tar.gz"
    execute(["curl", "-q", "--fail", "--silent", "--show-error", "--location",
             "--proto", "=https", "--proto-redir", "=https", "--max-filesize", str(ARCHIVE_LIMIT),
             "--output", archive, toolchain["goArchiveUrl"]],
            "go_archive_unavailable", env={"PATH": os.environ["PATH"]}, timeout=90)
    if archive.stat().st_size > ARCHIVE_LIMIT:
        raise ReviewFailure("go_archive_too_large")
    return compile_worker(toolchain, archive, workspace, source)


def provision_image(image):
    execute(["docker", "pull", "--platform", PLATFORM, image], "worker_image_unavailable", timeout=120)
    raw = execute(["docker", "image", "inspect", "--format", "{{json .RepoDigests}}", image],
                  "worker_image_unavailable", timeout=15)
    try:
        observed = json.loads(raw)
        digest_pin = image.split("@", 1)[1]
        if not isinstance(observed, list) or not any(
                isinstance(repo_digest, str) and repo_digest.endswith("@" + digest_pin) for repo_digest in observed):
            raise ValueError("image digest not observed")
    except (IndexError, ValueError) as err:
        raise ReviewFailure("worker_image_digest_mismatch") from err


def capture_receipt(bundle, receipt):
    ledgers = receipt.get("ledgers", {})
    if (set(ledgers) not in (set(), {"proposal.json", "replay.json"})
            or {item.name for item in bundle.iterdir()} != {"shadow-receipt.json", *ledgers}):
        raise ReviewFailure("unexpected_shadow_files")
    files = {name: read_regular(bundle / name, LEDGER_LIMIT) for name in ("shadow-receipt.json", *ledgers)}
    observed = {name: digest(raw) for name, raw in files.items()}
    if (read_object(files["shadow-receipt.json"]) != receipt
            or any(observed[name] != value for name, value in ledgers.items())):
        raise ReviewFailure("shadow_file_digest_mismatch")
    return files, observed


def verify_receipt_links(receipt, preparation, profile):
    review = preparation["review"]
    candidate = preparation["candidate"]
    worker = preparation["inputs"]["worker"]
    if (receipt["review"] != {"repository": review["repository"], "revision": review["revision"],
                             "profileDigest": preparation["profileDigest"], "run": review["run"]}
            or receipt["candidateRepository"] != candidate["repository"] or receipt["candidateRef"] != candidate["ref"]
            or receipt["snapshots"]["base"]["commit"] != candidate["baselineCommit"]
            or receipt["snapshots"]["candidate"]["commit"] != candidate["commit"]
            or receipt["worker"]["measuredDigest"] != worker["actualDigest"]
            or receipt["worker"]["expectedDigest"] != worker["expectedDigest"]
            or receipt["worker"]["revision"] != worker["revision"]
            or receipt["worker"]["image"] != profile["workerImage"]
            or receipt["worker"]["analysisRulesVersion"] != profile["analysisRulesVersion"]
            or receipt["worker"]["platform"] != PLATFORM or receipt["fullReplayRequired"] is not True
            or (worker["actualDigest"] != worker["expectedDigest"]
                and (receipt["worker"]["launchAttempted"] is not False or receipt["decision"] != "fallback"
                     or receipt.get("reason") != "worker_digest_mismatch" or receipt.get("ledgers")))):
        raise ReviewFailure("shadow_preparation_mismatch")


def run_hosted(review_objects, context, candidate, output, *, provider):
    if not matches(COMMIT_ID, candidate):
        raise ReviewFailure("invalid_candidate_commit")
    if os.path.lexists(output):
        raise ReviewFailure("shadow_output_exists")
    verify_review_context(context, provider)
    revision, reviewer, run = (context[key] for key in ("revision", "repository", "run"))
    preparation = {
        "schemaVersion": 1, "mode": "shadow", "review": context, "candidate": {"commit": candidate},
        "status": "unavailable", "fullReplayRequired": True,
    }
    files = {}
    output = output.absolute()
    with TemporaryDirectory(prefix="splash-hosted-shadow-") as temporary:
        workspace = Path(temporary).resolve()
        try:
            profile, profile_digest = load_profile(review_objects, revision)
            repo_url = profile["candidateRepository"]
            if repo_url.lower().removesuffix(".git") == "https://github.com/" + reviewer.lower():
                raise ReviewFailure("candidate_and_reviewer_must_be_separate")
            preparation["candidate"].update(repository=repo_url, ref=profile["candidateRef"],
                                            baselineCommit=profile["baselineCommit"])
            preparation["profileDigest"] = profile_digest
            _, contents = capture_blob(review_objects, exact_tree(review_objects, revision), NATIVE_PROFILE, 4096)
            if contents is None:
                raise ReviewFailure("go_profile_unavailable")
            config = workspace / NATIVE_PROFILE
            config.write_bytes(contents)
            toolchain, toolchain_digest = load_go_profile(config)
            worker_record = {
                "repository": WORKER_REPOSITORY, "revision": profile["workerRevision"],
                "expectedDigest": profile["workerDigest"], "platform": PLATFORM,
                "environment": GO_ENV, "flags": list(WORKER_FLAGS), "analysisRulesVersion": profile["analysisRulesVersion"],
            }
            image_record = {"reference": profile["workerImage"], "platform": PLATFORM, "verified": False}
            preparation["inputs"] = {
                "worker": worker_record, "image": image_record,
                "toolchain": {"version": toolchain["goVersion"], "profileDigest": "sha256:" + toolchain_digest,
                              "archiveUrl": toolchain["goArchiveUrl"],
                              "archiveDigest": "sha256:" + toolchain["goArchiveSha256"]},
            }
            objects = provision_candidate(profile, workspace)
            ref = profile["candidateRef"]
            tip = captured_git(objects, "show-ref", "--verify", "--hash", ref).decode("ascii").strip()
            if tip != candidate:
                raise ReviewFailure("candidate_commit_mismatch")
            worker = provision_worker(profile, toolchain, workspace, worker_record)
            worker_record["actualDigest"] = digest(read_regular(worker, WORKER_LIMIT))
            if worker_record["actualDigest"] == profile["workerDigest"]:
                provision_image(profile["workerImage"])
                image_record["verified"] = True
            bundle = workspace / "local-evidence"
            receipt = run_shadow(review_objects, revision, reviewer, objects, candidate, worker, bundle, run=run)
            verify_receipt_links(receipt, preparation, profile)
            files, preparation["files"] = capture_receipt(bundle, receipt)
            if not image_record["verified"]:
                preparation["reason"] = "worker_digest_mismatch"
            else:
                preparation["status"] = "ready"
        except ReviewFailure as err:
            preparation["reason"] = err.reason
        except (KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as err:
            preparation["reason"] = "preparation_unavailable"
            preparation["errorKind"] = type(err).__name__

        with TemporaryDirectory(prefix=".splash-hosted-shadow-", dir=output.parent) as publish:
            stage = Path(publish) / "bundle"
            stage.mkdir()
            for name, raw in files.items():
                (stage / name).write_bytes(raw)
            (stage / "preparation.json").write_bytes(canonical_json(preparation))
            verify_review_context(context, provider)
            if os.path.lexists(output):
                raise ReviewFailure("shadow_output_exists")
            stage.rename(output)
    return preparation


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate", required=True)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    try:
        context = read_context(os.environ)
        observed = execute(["git", "rev-parse", "HEAD", "--absolute-git-dir"],
                           "invalid_review_checkout", timeout=10).decode("utf-8").splitlines()
        if len(observed) != 2 or observed[0] != context["revision"]:
            raise ReviewFailure("invalid_review_checkout")
        run_hosted(Path(observed[1]), context, args.candidate, args.output, provider=GitHub())
    except (OSError, UnicodeError, ValueError, ReviewFailure) as err:
        parser.exit(1, f"hosted closed VM shadow: {err}\n")


if __name__ == "__main__":
    main()
