"""Assess protected closed-VM applicability using read-only GitHub evidence."""

import argparse
from dataclasses import dataclass
from datetime import datetime
from io import BytesIO
from pathlib import Path
import stat
import subprocess
import sys
from tempfile import TemporaryDirectory
from zipfile import BadZipFile, ZIP_DEFLATED, ZIP_STORED, ZipFile
import zlib

from promotion_evidence import read_object
from protected_build import GO_ENV, load_profile as load_go_profile
from protected_closed_vm import (
    CASE_ID, LEDGER_LIMIT, LIMITS, ORACLE, SOURCE_LIMIT, capture_blob, captured_git, check_ledgers, digest,
    exact_tree, load_profile, read_regular,
)
from protected_closed_vm_hosted import (
    NATIVE_PROFILE, PLATFORM, PREPARATION_ENVELOPE, PREPARATION_MODE, PREPARATION_RECEIPT, PREPARATION_TITLE,
    WORKER_FLAGS, WORKER_PREPARATION, WORKER_REPOSITORY, WORKFLOW_PATH, fetch_public,
    verify_preparation_receipt, verify_receipt_links, verify_review_context,
)
from protected_integration import REVIEW_REPOSITORY
from protected_promotion import DIGEST, GitHub, authenticate_run, authenticate_run_artifact, current_candidate
from protected_review import COMMIT_ID, REPOSITORY, ReviewFailure, canonical_json, matches


ARTIFACT = "splash-closed-vm-shadow"
PREPARATION_ARTIFACT = "splash-closed-vm-preparation"
PREPARATION = "preparation.json"
RECEIPT = "shadow-receipt.json"
LEDGERS = {"proposal.json", "replay.json"}
ARCHIVE_LIMIT = 4 * LEDGER_LIMIT + 64 * 1024
TIMESTAMP = "%Y-%m-%dT%H:%M:%SZ"
POLICY_FIELDS = {
    "schemaVersion", "reviewRepository", "reviewRepositoryId", "reviewBranch", "reviewRevision",
    "workflowId", "candidateRepository", "candidateRepositoryId",
}


@dataclass(frozen=True)
class EvidencePin:
    candidate: str
    run_id: int
    artifact_id: int


@dataclass(frozen=True)
class RunArtifact:
    route: str
    digest: str
    size: int
    number: int
    created: datetime
    started: datetime
    published: datetime
    completed: datetime


def load_policy(path):
    raw = read_regular(path, 4096)
    policy = read_object(raw)
    branch = policy.get("reviewBranch")
    if (set(policy) != POLICY_FIELDS or type(policy["schemaVersion"]) is not int or policy["schemaVersion"] != 1
            or not matches(REVIEW_REPOSITORY, policy["reviewRepository"])
            or not matches(REPOSITORY, policy["candidateRepository"])
            or not matches(COMMIT_ID, policy["reviewRevision"])
            or not isinstance(branch, str) or not 0 < len(branch) <= 240
            or any(type(policy[key]) is not int or not 0 < policy[key] < 10**19
                   for key in ("reviewRepositoryId", "candidateRepositoryId", "workflowId"))
            or policy["reviewRepositoryId"] == policy["candidateRepositoryId"]
            or policy["candidateRepository"].lower().removesuffix(".git")
            == "https://github.com/" + policy["reviewRepository"].lower()):
        raise ReviewFailure("invalid_applicability_policy")
    return policy, digest(raw)


def run_artifact(provider, policy, pin, *, preparation=False):
    title = PREPARATION_TITLE if preparation else "Closed VM shadow"
    artifact_name = PREPARATION_ARTIFACT if preparation else ARTIFACT
    try:
        workflow_ref = WORKFLOW_PATH + "@" + policy["reviewBranch"]
        run = authenticate_run(provider, policy, pin.run_id, WORKFLOW_PATH, workflow_ref)
        number = run["run_number"]
        created, started, completed = (datetime.strptime(run[key], TIMESTAMP)
                                       for key in ("created_at", "run_started_at", "updated_at"))
        if (run["display_title"] != f"{title} · {pin.candidate}"
                or type(number) is not int or number <= 0 or not created <= started <= completed):
            raise ReviewFailure("run_metadata_mismatch")
    except (KeyError, TypeError, ValueError) as err:
        raise ReviewFailure("run_metadata_mismatch") from err

    try:
        route, artifact = authenticate_run_artifact(provider, policy, pin.run_id, pin.artifact_id, artifact_name, ARCHIVE_LIMIT)
        published = datetime.strptime(artifact["created_at"], TIMESTAMP)
        if not started <= published <= completed:
            raise ReviewFailure("artifact_metadata_mismatch")
    except (KeyError, TypeError, ValueError) as err:
        raise ReviewFailure("artifact_metadata_mismatch") from err
    return RunArtifact(route, artifact["digest"], artifact["size_in_bytes"], number, created, started,
                       published, completed)


def download_bundle(provider, artifact, directory, *, preparation=False):
    kind = "preparation" if preparation else "shadow"
    if preparation:
        inventory = (
            {PREPARATION_ENVELOPE},
            {PREPARATION_ENVELOPE, PREPARATION_RECEIPT},
            {PREPARATION_ENVELOPE, PREPARATION_RECEIPT, WORKER_PREPARATION},
        )
    else:
        inventory = ({PREPARATION}, {PREPARATION, RECEIPT}, {PREPARATION, RECEIPT, *LEDGERS})
    directory.mkdir()
    path = directory / "artifact.zip"
    provider.download(artifact.route + "/zip", path, limit=artifact.size)
    try:
        raw = read_regular(path, artifact.size)
    except (OSError, ValueError) as err:
        raise ReviewFailure("artifact_archive_mismatch") from err
    if len(raw) != artifact.size or digest(raw) != artifact.digest:
        raise ReviewFailure("artifact_archive_mismatch")
    try:
        with ZipFile(BytesIO(raw)) as archive:
            members = archive.infolist()
            names = {member.filename for member in members}
            if len(names) != len(members) or names not in inventory:
                raise ReviewFailure(f"invalid_{kind}_inventory")
            for member in members:
                file_kind = stat.S_IFMT(member.external_attr >> 16)
                if (member.filename != member.orig_filename or member.is_dir()
                        or file_kind not in (0, stat.S_IFREG) or member.flag_bits & 1
                        or member.compress_type not in (ZIP_STORED, ZIP_DEFLATED)
                        or not 0 < member.file_size <= LEDGER_LIMIT):
                    raise ReviewFailure(f"invalid_{kind}_member")
            files = {}
            for member in members:
                with archive.open(member) as source:
                    data = source.read(LEDGER_LIMIT + 1)
                if len(data) != member.file_size:
                    raise ReviewFailure(f"invalid_{kind}_member")
                (directory / member.filename).write_bytes(data)
                files[member.filename] = digest(data)
            return files
    except (BadZipFile, EOFError, OSError, RuntimeError, zlib.error) as err:
        raise ReviewFailure(f"invalid_{kind}_archive") from err


def verify_environment(envelope, controls, *, allow_worker_mismatch=False):
    profile, _, toolchain, worker_tree = controls
    worker = envelope["inputs"]["worker"]
    archive_digest = worker.get("archiveDigest")
    actual_digest = worker["actualDigest"]
    image_verified = actual_digest == profile["workerDigest"]
    expected_worker = {
        "repository": WORKER_REPOSITORY, "revision": profile["workerRevision"], "sourceTree": worker_tree,
        "archiveDigest": archive_digest, "expectedDigest": profile["workerDigest"], "actualDigest": actual_digest,
        "platform": PLATFORM, "environment": GO_ENV, "flags": list(WORKER_FLAGS),
        "analysisRulesVersion": profile["analysisRulesVersion"],
    }
    expected_image = {"reference": profile["workerImage"], "platform": PLATFORM, "verified": image_verified}
    if (not matches(DIGEST, archive_digest) or not matches(DIGEST, actual_digest)
            or (not image_verified and not allow_worker_mismatch) or worker != expected_worker
            or envelope["inputs"]["image"] != expected_image
            or envelope["inputs"]["image"]["verified"] is not image_verified
            or envelope["inputs"]["toolchain"] != toolchain):
        raise ValueError("worker environment mismatch")
    return archive_digest


def verify_observation(directory, files, context, pin, controls, snapshots, lineage):
    profile, profile_digest, toolchain, _ = controls
    preparation = read_object(read_regular(directory / PREPARATION, LEDGER_LIMIT))
    expected_context = {**context, "run": {"id": pin.run_id, "attempt": 1}}
    if (type(preparation["schemaVersion"]) is not int or preparation["schemaVersion"] != 1
            or preparation["mode"] != "shadow"
            or canonical_json(preparation["review"]) != canonical_json(expected_context)
            or preparation["candidate"]["commit"] != pin.candidate or preparation["fullReplayRequired"] is not True):
        raise ReviewFailure("shadow_preparation_mismatch")
    attached = {name: value for name, value in files.items() if name != PREPARATION}
    if preparation.get("files", {}) != attached:
        raise ReviewFailure("shadow_file_digest_mismatch")
    if preparation["status"] == "unavailable":
        if isinstance(preparation.get("reason"), str):
            lineage["observationReason"] = preparation["reason"]
        raise ReviewFailure("shadow_unavailable")
    expected_candidate = {
        "commit": pin.candidate, "repository": profile["candidateRepository"], "ref": profile["candidateRef"],
        "baselineCommit": profile["baselineCommit"],
    }
    if (preparation["status"] != "ready" or "reason" in preparation or RECEIPT not in files
            or preparation["candidate"] != expected_candidate or preparation["profileDigest"] != profile_digest):
        raise ReviewFailure("shadow_preparation_mismatch")

    receipt = read_object(read_regular(directory / RECEIPT, LEDGER_LIMIT))
    verify_receipt_links(receipt, preparation, profile)
    if canonical_json(receipt["snapshots"]) != canonical_json(snapshots):
        raise ReviewFailure("shadow_snapshot_mismatch")

    try:
        archive_digest = verify_environment(preparation, controls)
        if receipt["worker"]["launchAttempted"] is not True:
            raise ValueError("worker launch not attested")
    except ValueError as err:
        raise ReviewFailure("shadow_environment_mismatch") from err

    limits_digest = digest(canonical_json(profile["limits"]))
    if (type(receipt["schemaVersion"]) is not int or receipt["schemaVersion"] != 1
            or receipt["caseId"] != CASE_ID or receipt["mode"] != "shadow" or receipt["oracleDigest"] != digest(ORACLE)
            or receipt["limits"] != profile["limits"] or receipt["limitsDigest"] != limits_digest
            or receipt["mandatory"] is not profile["mandatory"] or receipt["additionalSuites"] != "normal_ci_required"):
        raise ReviewFailure("shadow_receipt_mismatch")
    if receipt["evidenceStatus"] == "unavailable" and set(attached) == {RECEIPT}:
        reason = receipt.get("reason")
        unavailable = {"status": "unavailable", "literalGrade": "unavailable"}
        if (receipt["decision"] != "fallback" or receipt["confirmedUnaffected"] is not False
                or not isinstance(reason, str) or not reason or receipt.get("ledgers", {})
                or receipt["replayOutcomes"] != {"base": unavailable, "candidate": unavailable}):
            raise ReviewFailure("shadow_receipt_mismatch")
        lineage.update(proposalDecision="fallback", replayReason=reason)
        raise ReviewFailure("shadow_unavailable")
    if set(attached) != {RECEIPT, *LEDGERS}:
        raise ReviewFailure("shadow_ledgers_missing")
    try:
        matched, data = check_ledgers(directory, snapshots, profile, limits_digest)
    except (KeyError, OSError, TypeError, ValueError, RecursionError) as err:
        raise ReviewFailure("invalid_worker_evidence") from err
    if (any(receipt.get(key) != value for key, value in matched.items())
            or receipt["confirmedUnaffected"] is not matched["confirmedUnaffected"] or "reason" in receipt):
        raise ReviewFailure("shadow_receipt_mismatch")
    proposal = read_object(data["proposal.json"])
    if proposal["measurement"]["goVersion"] != toolchain["version"]:
        raise ReviewFailure("shadow_environment_mismatch")

    prepared = proposal["candidate"]
    outcome = matched["replayOutcomes"]["candidate"]
    lineage.update(
        snapshot=snapshots["candidate"], preparedSnapshotDigest=prepared["snapshotDigest"],
        admission=prepared["admission"], proposalDecision=matched["decision"],
        replayStatus=outcome["status"], literalGrade=outcome["literalGrade"],
        inputs=prepared["inputs"], identity=prepared["identity"],
        ledgers=matched["ledgers"], environment=proposal["measurement"], workerArchiveDigest=archive_digest,
    )
    for key in ("bytecodeDigest", "outputDigest"):
        if key in outcome:
            lineage[key] = outcome[key]
    if "reason" in outcome:
        lineage["replayReason"] = outcome["reason"]
    return proposal["base"], matched["replayOutcomes"]["base"]


def verify_current_preparation(directory, files, context, pin, controls, snapshots, lineage, *, workflow_id):
    profile, profile_digest, _, _ = controls
    raw = read_regular(directory / PREPARATION_ENVELOPE, LEDGER_LIMIT)
    if digest(raw) != files[PREPARATION_ENVELOPE]:
        raise ReviewFailure("preparation_file_digest_mismatch")
    envelope = read_object(raw)
    expected_context = {**context, "run": {"id": pin.run_id, "attempt": 1}}
    expected_dispatch = {"mode": PREPARATION_MODE, "title": f"{PREPARATION_TITLE} · {pin.candidate}",
                         "workflowId": workflow_id}
    attached = {name: value for name, value in files.items() if name != PREPARATION_ENVELOPE}
    status = envelope["status"]
    fields = {"schemaVersion", "mode", "review", "dispatch", "candidate", "status", "fullReplayRequired"}
    expected_candidate = {
        "commit": pin.candidate, "repository": profile["candidateRepository"], "ref": profile["candidateRef"],
        "baselineCommit": profile["baselineCommit"],
    }
    if (type(envelope["schemaVersion"]) is not int or envelope["schemaVersion"] != 1
            or envelope["mode"] != PREPARATION_MODE or envelope["fullReplayRequired"] is not True
            or canonical_json(envelope["review"]) != canonical_json(expected_context)
            or canonical_json(envelope["dispatch"]) != canonical_json(expected_dispatch)
            or envelope["candidate"]["commit"] != pin.candidate
            or envelope.get("profileDigest", profile_digest) != profile_digest
            or status not in ("ready", "fallback", "unavailable")):
        raise ReviewFailure("preparation_envelope_mismatch")
    if envelope.get("files", {}) != attached:
        raise ReviewFailure("preparation_file_digest_mismatch")

    if status == "unavailable":
        reason = envelope.get("reason")
        if not isinstance(reason, str) or not reason:
            raise ReviewFailure("preparation_envelope_mismatch")
        if not attached:
            if (not set(envelope) <= fields | {"reason", "errorKind", "profileDigest", "inputs"}
                    or envelope["candidate"] not in ({"commit": pin.candidate}, expected_candidate)):
                raise ReviewFailure("preparation_envelope_mismatch")
            lineage["preparationReason"] = reason
            return None

    fields |= {"profileDigest", "inputs", "files"}
    if status != "ready":
        fields.add("reasons" if status == "fallback" else "reason")
    if (set(envelope) != fields or envelope["candidate"] != expected_candidate
            or envelope["profileDigest"] != profile_digest or PREPARATION_RECEIPT not in attached):
        raise ReviewFailure("preparation_envelope_mismatch")
    try:
        archive_digest = verify_environment(envelope, controls, allow_worker_mismatch=status == "unavailable")
    except ValueError as err:
        raise ReviewFailure("preparation_environment_mismatch") from err

    captured = {name: read_regular(directory / name, LEDGER_LIMIT) for name in attached}
    if {name: digest(data) for name, data in captured.items()} != attached:
        raise ReviewFailure("preparation_file_digest_mismatch")
    receipt = read_object(captured[PREPARATION_RECEIPT])
    report = verify_preparation_receipt(receipt, envelope, profile, snapshots, captured)
    if receipt["status"] != status or (status == "unavailable" and receipt["reason"] != envelope["reason"]):
        raise ReviewFailure("preparation_envelope_mismatch")
    if status == "unavailable":
        lineage["preparationReason"] = receipt["reason"]
        return None
    if status == "fallback":
        if receipt["reasons"] != envelope["reasons"]:
            raise ReviewFailure("preparation_envelope_mismatch")
        lineage["preparationReasons"] = receipt["reasons"]
    prepared = report["candidate"]
    lineage.update(
        preparationStatus=status, snapshot=snapshots["candidate"], preparedSnapshotDigest=prepared["snapshotDigest"],
        admission=prepared["admission"], inputs=prepared["inputs"], identity=prepared["identity"],
        environment=report["measurement"], workerArchiveDigest=archive_digest,
        workerPreparationDigest=receipt["workerPreparationDigest"],
    )
    if "bytecodeDigest" in prepared:
        lineage["bytecodeDigest"] = prepared["bytecodeDigest"]
    return report["base"]


def assess(policy_path, prior, current, *, provider=None, current_preparation=False):
    case = {
        "caseId": CASE_ID,
        **{side: {"commit": pin.candidate, "runId": pin.run_id, "artifactId": pin.artifact_id,
                  "replayStatus": "unavailable", "literalGrade": "unavailable"}
           for side, pin in (("prior", prior), ("current", current))},
    }
    report = {
        "schemaVersion": 1, "mode": "shadow", "status": "fresh_replay_required",
        "ordinaryFullCIRequired": True, "cases": [case],
    }
    if current_preparation:
        report.update(mode="prospective", fullReplayRequired=True)
        case["current"].pop("replayStatus")
        case["current"].pop("literalGrade")
        case["current"]["preparationStatus"] = "unavailable"
    try:
        if (prior.candidate == current.candidate or prior.run_id == current.run_id
                or prior.artifact_id == current.artifact_id
                or any(not matches(COMMIT_ID, pin.candidate)
                       or any(type(value) is not int or not 0 < value < 10**19 for value in (pin.run_id, pin.artifact_id))
                       for pin in (prior, current))):
            raise ReviewFailure("invalid_evidence_selector")
        try:
            policy, policy_digest = load_policy(policy_path)
        except (KeyError, OSError, TypeError, ValueError, RecursionError) as err:
            raise ReviewFailure("invalid_applicability_policy") from err

        provider = GitHub() if provider is None else provider
        context = {
            "repository": policy["reviewRepository"], "repositoryId": policy["reviewRepositoryId"],
            "branch": policy["reviewBranch"], "revision": policy["reviewRevision"], "workflow": WORKFLOW_PATH,
        }
        verify_review_context(context, provider)
        with TemporaryDirectory(prefix="splash-shadow-applicability-") as scratch:
            workspace = Path(scratch)
            review_objects = provider.capture_review(policy, workspace)
            revision = policy["reviewRevision"]
            profile, profile_digest = load_profile(review_objects, revision)
            if policy["candidateRepository"] != profile["candidateRepository"]:
                raise ReviewFailure("candidate_repository_mismatch")
            policy["candidateRef"] = profile["candidateRef"]
            if current_candidate(provider, policy) != current.candidate:
                raise ReviewFailure("candidate_commit_mismatch")

            report.update(
                policyDigest=policy_digest, review={**context, "workflowId": policy["workflowId"]},
                candidateRepository=policy["candidateRepository"], candidateRepositoryId=policy["candidateRepositoryId"],
                candidateRef=policy["candidateRef"], shadowProfileDigest=profile_digest,
            )
            _, native = capture_blob(review_objects, exact_tree(review_objects, revision), NATIVE_PROFILE, 4096)
            if native is None:
                raise ReviewFailure("go_profile_unavailable")
            toolchain_path = workspace / NATIVE_PROFILE
            toolchain_path.write_bytes(native)
            go, go_digest = load_go_profile(toolchain_path)
            toolchain = {
                "version": go["goVersion"], "profileDigest": "sha256:" + go_digest,
                "archiveUrl": go["goArchiveUrl"], "archiveDigest": "sha256:" + go["goArchiveSha256"],
            }

            objects = workspace / "candidate.git"
            ref = policy["candidateRef"]
            baseline = profile["baselineCommit"]
            fetch_public(objects, policy["candidateRepository"], baseline, prior.candidate, current.candidate,
                         f"{ref}:{ref}", reason="candidate_capture_unavailable")
            tip = captured_git(objects, "show-ref", "--verify", "--hash", ref).decode("ascii").strip()
            if tip != current.candidate:
                raise ReviewFailure("candidate_commit_mismatch")
            snapshots = {}
            for commit in (baseline, prior.candidate, current.candidate):
                tree = exact_tree(objects, commit)
                source, _ = capture_blob(objects, tree, profile["sourcePath"], SOURCE_LIMIT)
                snapshots[commit] = {"commit": commit, "tree": tree, "source": source}

            worker_objects = workspace / "worker.git"
            fetch_public(worker_objects, WORKER_REPOSITORY, profile["workerRevision"], reason="worker_source_unavailable")
            worker_tree = exact_tree(worker_objects, profile["workerRevision"])
            case.update(baseline=snapshots[baseline], oracleDigest=digest(ORACLE),
                        limitsDigest=digest(canonical_json(profile["limits"])), toolchain=toolchain,
                        worker={"revision": profile["workerRevision"], "sourceTree": worker_tree,
                                "digest": profile["workerDigest"], "image": profile["workerImage"],
                                "platform": PLATFORM, "analysisRulesVersion": profile["analysisRulesVersion"]})

            controls = (profile, profile_digest, toolchain, worker_tree)
            artifacts, bases = {}, {}
            pinned = (("prior", prior), ("current", current))
            for side, pin in pinned:
                prepared_current = current_preparation and side == "current"
                try:
                    artifact = run_artifact(provider, policy, pin, preparation=prepared_current)
                    artifacts[side] = artifact
                    case[side].update(
                        archiveDigest=artifact.digest, runNumber=artifact.number,
                        runDispatchedAt=artifact.created.strftime(TIMESTAMP),
                        runStartedAt=artifact.started.strftime(TIMESTAMP),
                        artifactPublishedAt=artifact.published.strftime(TIMESTAMP),
                        runCompletedAt=artifact.completed.strftime(TIMESTAMP),
                    )
                    directory = workspace / side
                    files = download_bundle(provider, artifact, directory, preparation=prepared_current)
                    case[side]["files"] = files
                    sides = {"base": snapshots[baseline], "candidate": snapshots[pin.candidate]}
                    if prepared_current:
                        bases[side] = verify_current_preparation(
                            directory, files, context, pin, controls, sides, case[side], workflow_id=policy["workflowId"],
                        )
                    else:
                        bases[side] = verify_observation(directory, files, context, pin, controls, sides, case[side])
                        if current_preparation:
                            case[side]["baselineReplay"] = bases[side][1]
                except ReviewFailure as err:
                    case[side]["verificationReason"] = err.reason
                except (KeyError, OSError, TypeError, ValueError, RecursionError, subprocess.SubprocessError):
                    reason = "preparation_evidence_unavailable" if prepared_current else "shadow_evidence_unavailable"
                    case[side]["verificationReason"] = reason

            for side, pin in pinned:
                if side in artifacts:
                    try:
                        still_current = run_artifact(provider, policy, pin,
                                                     preparation=current_preparation and side == "current")
                    except ReviewFailure as err:
                        raise ReviewFailure(f"{side}_{err.reason}") from err
                    if still_current != artifacts[side]:
                        raise ReviewFailure(f"{side}_artifact_metadata_changed")
            if current_candidate(provider, policy) != current.candidate:
                raise ReviewFailure("candidate_advanced")

            if profile["mandatory"]:
                raise ReviewFailure("mandatory_obligation")
            if profile["limits"] != LIMITS:
                raise ReviewFailure("unsupported_execution_limits")
            for side, _ in pinned:
                observation = case[side]
                if "verificationReason" in observation:
                    raise ReviewFailure(f"{side}_{observation['verificationReason']}")
                if current_preparation and side == "current":
                    if observation["preparationStatus"] != "ready":
                        raise ReviewFailure(f"current_preparation_{observation['preparationStatus']}")
                    continue
                if observation["admission"] != "admitted" or observation["replayStatus"] != "passed":
                    raise ReviewFailure(f"{side}_literal_not_passed")
                if current_preparation and observation["baselineReplay"]["status"] != "passed":
                    raise ReviewFailure("prior_baseline_literal_not_passed")
                if observation["proposalDecision"] == "fallback":
                    raise ReviewFailure(f"{side}_shadow_fallback")

            before, after = artifacts["prior"], artifacts["current"]
            if before.number >= after.number or before.completed >= after.created:
                raise ReviewFailure("run_order_mismatch")
            if current_preparation:
                if bases["prior"][0] != bases["current"]:
                    raise ReviewFailure("baseline_evidence_changed")
            elif bases["prior"] != bases["current"]:
                raise ReviewFailure("baseline_evidence_changed")
            before, after = case["prior"], case["current"]
            if any(before[key] != after[key] for key in ("environment", "workerArchiveDigest")):
                raise ReviewFailure("shadow_environment_mismatch")
            candidate_fields = ("inputs", "identity", "preparedSnapshotDigest", "bytecodeDigest")
            if not current_preparation:
                candidate_fields += ("outputDigest",)
            if any(before[key] != after[key] for key in candidate_fields):
                raise ReviewFailure("candidate_closed_inputs_changed")
    except ReviewFailure as err:
        report["reason"] = err.reason
    except (KeyError, OSError, TypeError, ValueError, RecursionError, subprocess.SubprocessError):
        report["reason"] = "applicability_evidence_unavailable"
    else:
        reason = ("identical_closed_inputs_and_prior_passing_literal" if current_preparation
                  else "identical_closed_inputs_and_passing_literal")
        report.update(status="applicable", reason=reason)
    case.update(status=report["status"], reason=report["reason"])
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--policy", type=Path, required=True)
    parser.add_argument("--current-preparation", action="store_true",
                        help="verify a current preparation artifact against a prior shadow replay")
    for side in ("prior", "current"):
        parser.add_argument(f"--{side}-candidate", required=True)
        parser.add_argument(f"--{side}-run-id", type=int, required=True)
        parser.add_argument(f"--{side}-artifact-id", type=int, required=True)
    args = parser.parse_args()
    prior = EvidencePin(args.prior_candidate, args.prior_run_id, args.prior_artifact_id)
    current = EvidencePin(args.current_candidate, args.current_run_id, args.current_artifact_id)
    report = assess(args.policy, prior, current, current_preparation=args.current_preparation)
    sys.stdout.buffer.write(canonical_json(report))


if __name__ == "__main__":
    main()
