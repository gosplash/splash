"""Archive aggregate shadow observations and validate an independently pinned archive."""

import argparse
from collections import Counter
import hashlib
from io import BytesIO
import json
import os
from pathlib import Path
import platform
import re
import subprocess
import sys
from zipfile import BadZipFile, ZIP_STORED, ZipFile, ZipInfo

import closed_aggregate_shadow as shadow
import runtime_conformance as conformance

REVISION = re.compile(r"[0-9a-f]{40}")
SHA256 = re.compile(r"[0-9a-f]{64}")
REPORTS = {"proposal.json", "report.json", *(f"{name}-impact.json" for name in shadow.CONTROLS)}
MEMBERS = REPORTS | {"manifest.json"}
PREPARATION_REPORTS = (REPORTS - {"report.json"}) | {"preparation.json"}
MEMBER_LIMIT = 128 * 1024
ARCHIVE_LIMIT = 512 * 1024


def digest(data):
    return hashlib.sha256(data).hexdigest()


def read_bounded(path, limit):
    if not path.is_file():
        raise ValueError(f"{path.name} must be a regular file")
    with path.open("rb") as source:
        data = source.read(limit + 1)
    if len(data) > limit:
        raise ValueError(f"{path.name} exceeds its evidence size limit")
    return data


def read_archive(archive, expected_digest, *, prepare_only=False):
    raw = read_bounded(archive, ARCHIVE_LIMIT)
    if not SHA256.fullmatch(expected_digest) or digest(raw) != expected_digest:
        raise ValueError("archive digest does not match the independent pin")
    inventory = PREPARATION_REPORTS | {"manifest.json"} if prepare_only else MEMBERS
    with ZipFile(BytesIO(raw)) as bundle:
        members = bundle.infolist()
        if len(members) != len(inventory) or set(bundle.namelist()) != inventory:
            raise ValueError("unexpected archive inventory")
        if any(member.compress_type != ZIP_STORED or member.file_size > MEMBER_LIMIT for member in members):
            raise ValueError("unsupported archive member encoding or size")
        return {member.filename: bundle.read(member) for member in members}


def verify_observation(observation, frozen, lane, output, fault):
    required = {"executableSha256"}
    if lane != "vm-source":
        required.add("closedArtifactSha256")
    execution = observation["execution"]
    if "timedOut" in execution:
        raise ValueError("timed-out replay cannot establish the expected observation")
    if set(frozen) != required or any(not SHA256.fullmatch(value) or execution.get(key) != value
                                  for key, value in frozen.items()):
        raise ValueError("observation differs from the frozen execution inputs")
    if execution["stdoutSha256"] != digest(observation["stdout"].encode()):
        raise ValueError("observation stdout digest mismatch")
    status = "passed" if output == shadow.EXPECTED and fault is None else "failed"
    if observation["status"] != status or not shadow.matches_control(observation, lane, output, fault):
        raise ValueError(f"{lane}: observation does not match the independent expectation")


def verify_runtime_inputs(scenario, compiler_digest, consumer_digest):
    measurements = scenario["executionInputs"]
    fields = {"vm-source": {"executableSha256"},
              **dict.fromkeys(("vm-artifact", "vm-go-embedding"), {"executableSha256", "closedArtifactSha256"})}
    if (set(measurements) != set(shadow.LANES) or scenario["preparationErrors"]
            or any(set(values) != fields[lane] or any(not SHA256.fullmatch(value) for value in values.values())
                   for lane, values in measurements.items())
            or any(measurements[lane]["executableSha256"] != compiler_digest
                   for lane in ("vm-source", "vm-artifact"))
            or measurements["vm-go-embedding"]["executableSha256"] != consumer_digest
            or measurements["vm-artifact"]["closedArtifactSha256"]
            != measurements["vm-go-embedding"]["closedArtifactSha256"]):
        raise ValueError("prepared lanes do not share the identified compiler, consumer and artifact")


def verify_eligibility(baseline, control, lane):
    eligibility = shadow.prepared_eligibility(baseline, control, lane)
    if eligibility["decision"] != shadow.expected_decision(control["control"]):
        raise ValueError("replay does not match the expected eligibility for the control")
    return eligibility


def verify_impact(impact, control):
    name = control["control"]
    if (not isinstance(impact, dict) or type(impact.get("schemaVersion")) is not int or impact["schemaVersion"] != 1
            or type(control.get("impactExitCode")) is not int or control["impactExitCode"] != 0
            or "impactDiagnostic" not in control or control["impactDiagnostic"] is not None):
        raise ValueError(f"{name}: expected a completed impact run")
    for side in ("base", "candidate"):
        capture = impact.get(side)
        if not isinstance(capture, dict) or capture.get("verdict") != "verified":
            raise ValueError(f"{name}: expected a verified {side} impact capture")
        identity = capture.get("identity")
        if (not isinstance(identity, dict) or identity != control.get(side + "Identity")
                or not re.fullmatch(r"splash-source-v1:sha256:[0-9a-f]{64}", identity.get("sourceId", ""))
                or not re.fullmatch(r"splash-analysis-v1:sha256:[0-9a-f]{64}", identity.get("analysisId", ""))):
            raise ValueError(f"{name}: impact capture identity or verdict mismatch")

    selection = shadow.source_selection(impact)
    if selection != shadow.CONTROLS[name][0] or selection != control.get("sourceSelection"):
        raise ValueError(f"{name}: unexpected impact selection")
    if name == "dormant-helper":
        try:
            result = impact["result"]
            root = result["root"]
            widened = (result["coverage"]["complete"] is False and root["declaration"] == shadow.ROOT
                       and all(root[side]["status"] == "matched" and root[side]["membership"] == "widened"
                               and root[side]["complete"] is False for side in ("base", "candidate")))
        except (KeyError, TypeError):
            widened = False
        if not widened:
            raise ValueError(f"{name}: expected conservative root widening")


def verify_proposal(files, compiler_digest):
    proposal = json.loads(files["proposal.json"])
    if (proposal["compilerSha256"] != compiler_digest or proposal["oracleSha256"] != digest(shadow.EXPECTED)
            or proposal["requiresFullReplay"] is not True):
        raise ValueError("unexpected shadow proposal identity")

    baseline = proposal["baseline"]
    consumer_digest = baseline["executionInputs"]["vm-go-embedding"]["executableSha256"]
    verify_runtime_inputs(baseline, compiler_digest, consumer_digest)
    sources, variants = shadow.control_inputs()
    if baseline["outputBytes"] != shadow.BASE_LIMIT:
        raise ValueError("unexpected baseline output budget")
    if baseline["filesSha256"] != {name: digest(data) for name, data in sources.items()}:
        raise ValueError("baseline fixture digest mismatch")
    controls = {control["control"]: control for control in proposal["controls"]}
    if len(proposal["controls"]) != len(shadow.CONTROLS) or set(controls) != set(shadow.CONTROLS):
        raise ValueError("incomplete shadow case inventory")

    for name, control in controls.items():
        verify_runtime_inputs(control, compiler_digest, consumer_digest)
        raw = files[f"{name}-impact.json"]
        verify_impact(json.loads(raw), control)
        output_limit = shadow.BASE_LIMIT - (name == "tighter-output-budget")
        fallback = shadow.EXPECTED_FALLBACKS.get(name)
        expected_files = {path: digest(data) for path, data in variants[name].items()}
        if (digest(raw) != control["impactReportSha256"] or control["outputBytes"] != output_limit
                or control["fallback"] != fallback or control["filesSha256"] != expected_files):
            raise ValueError(f"{name}: staged source or impact evidence mismatch")

        if (set(control["eligibility"]) != set(shadow.LANES)
                or any(control["eligibility"][lane] != verify_eligibility(baseline, control, lane)
                       for lane in shadow.LANES)):
            raise ValueError(f"{name}: unexpected prepared eligibility")
    return proposal, controls


def verify_preparation(files, compiler_digest):
    proposal, _ = verify_proposal(files, compiler_digest)
    expected = shadow.preparation_ledger(proposal, digest(files["proposal.json"]))
    receipt = json.loads(files["preparation.json"])
    if (type(receipt.get("schemaVersion")) is not int or receipt.get("requiresFullReplay") is not True
            or receipt != expected or receipt["unexpected"]):
        raise ValueError("invalid aggregate preparation receipt")
    return proposal, receipt


def verify_ledgers(files, compiler_digest):
    proposal, controls = verify_proposal(files, compiler_digest)
    report = json.loads(files["report.json"])
    if (report["proposalSha256"] != digest(files["proposal.json"])
            or report["schemaVersion"] != 1 or report["mode"] != "shadow" or report["unexpected"]
            or report["requiresFullReplay"] is not True):
        raise ValueError("shadow report and proposal identities do not agree")
    baseline = proposal["baseline"]
    if set(report["baseline"]) != set(shadow.LANES):
        raise ValueError("baseline lane inventory mismatch")
    for lane, observation in report["baseline"].items():
        verify_observation(observation, baseline["executionInputs"][lane], lane, shadow.EXPECTED, None)
    rows = report["rows"]
    pairs = {(row["control"], row["lane"]) for row in rows}
    expected_pairs = {(name, lane) for name in shadow.CONTROLS for lane in shadow.LANES}
    if len(rows) != len(expected_pairs) or pairs != expected_pairs:
        raise ValueError("incomplete shadow case inventory")

    eligibility_counts = Counter()
    for row in rows:
        control, lane = controls[row["control"]], row["lane"]
        _, expected, fault = shadow.CONTROLS[row["control"]]
        frozen = control["executionInputs"][lane]
        verify_observation(row["observation"], frozen, lane, expected, fault)
        eligibility = control["eligibility"][lane]
        confirmed = eligibility["decision"] == "eligible" and row["observation"]["status"] == "passed"
        if (row["sourceSelection"] != control["sourceSelection"] or row["fallback"] != control["fallback"]
                or row["eligibility"] != eligibility
                or row["baselineStatus"] != "passed" or row["candidateStatus"] != row["observation"]["status"]
                or row["confirmedEligibility"] is not confirmed):
            raise ValueError("replay row does not match the frozen proposal")
        eligibility_counts[eligibility["decision"]] += 1
        eligibility_counts["confirmed"] += int(confirmed)
    summary = {**shadow.summarize(rows), "preparedEligibility": dict(eligibility_counts)}
    if report["summary"] != summary:
        raise ValueError("incorrect aggregate shadow summary")
    return proposal, report


def checkout_binding(revision):
    def git(*args):
        return subprocess.check_output(["git", *args], cwd=conformance.REPO, text=True, timeout=15).strip()

    if not REVISION.fullmatch(revision) or git("rev-parse", "HEAD") != revision or git("status", "--porcelain"):
        raise ValueError("evidence requires the clean, independently pinned checkout")
    return {"revision": revision, "tree": git("rev-parse", "HEAD^{tree}")}


def package(directory, compiler, archive, revision, *, prepare_only=False):
    source = checkout_binding(revision)
    compiler_digest = conformance.file_sha256(compiler)
    settings = conformance.compiler_build_settings(compiler)
    if settings.get("vcs.revision") != revision or settings.get("vcs.modified") != "false":
        raise ValueError("compiler provenance does not match the clean checkout")
    inventory = PREPARATION_REPORTS if prepare_only else REPORTS
    if {member.name for member in directory.iterdir()} != inventory:
        raise ValueError("incomplete evidence directory")
    files = {name: read_bounded(directory / name, MEMBER_LIMIT) for name in sorted(inventory)}
    validator = verify_preparation if prepare_only else verify_ledgers
    validator(files, compiler_digest)
    manifest = {
        "schemaVersion": 1, "mode": "prepare_only" if prepare_only else "shadow", "source": source, "compilerSha256": compiler_digest,
        "goVersion": subprocess.check_output(["go", "version"], env=conformance.go_environment(), text=True, timeout=15).strip(),
        "pythonVersion": sys.version.split()[0],
        "platform": {"system": sys.platform, "machine": platform.machine(),
                     "runnerImage": os.environ.get("ImageOS"), "runnerImageVersion": os.environ.get("ImageVersion")},
        "filesSha256": {name: digest(data) for name, data in files.items()},
    }
    if conformance.file_sha256(compiler) != compiler_digest or checkout_binding(revision) != source:
        raise ValueError("compiler or checkout changed during packaging")
    files["manifest.json"] = (json.dumps(manifest, indent=2, sort_keys=True) + "\n").encode()
    buffer = BytesIO()
    with ZipFile(buffer, "w") as bundle:
        for name, data in sorted(files.items()):
            bundle.writestr(ZipInfo(name), data)
    if buffer.tell() > ARCHIVE_LIMIT:
        raise ValueError("archive exceeds its evidence size limit")
    with archive.open("xb") as output:
        output.write(buffer.getvalue())
    return manifest


def verify_contents(archive, source, expected_digest, *, prepare_only=False):
    files = read_archive(archive, expected_digest, prepare_only=prepare_only)
    manifest = json.loads(files.pop("manifest.json"))
    mode = "prepare_only" if prepare_only else "shadow"
    if (manifest["schemaVersion"] != 1 or manifest["mode"] != mode or manifest["source"] != source
            or manifest["filesSha256"] != {name: digest(data) for name, data in files.items()}
            or not SHA256.fullmatch(manifest["compilerSha256"])):
        raise ValueError("shadow evidence manifest does not match the archive and checkout")
    validator = verify_preparation if prepare_only else verify_ledgers
    proposal, report = validator(files, manifest["compilerSha256"])
    return manifest, proposal, report


def verify(archive, revision, expected_digest, *, prepare_only=False):
    manifest, _, _ = verify_contents(archive, checkout_binding(revision), expected_digest, prepare_only=prepare_only)
    return manifest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    producer, receiver = (commands.add_parser(name) for name in ("package", "verify"))
    for command in (producer, receiver):
        command.add_argument("--revision", required=True)
        command.add_argument("--archive", type=Path, required=True)
        command.add_argument("--prepare-only", action="store_true")
    producer.add_argument("--reports", type=Path, required=True)
    producer.add_argument("--compiler", type=Path, required=True)
    receiver.add_argument("--archive-sha256", required=True)
    args = parser.parse_args()
    try:
        if args.command == "package":
            manifest = package(args.reports, args.compiler, args.archive, args.revision, prepare_only=args.prepare_only)
        else:
            manifest = verify(args.archive, args.revision, args.archive_sha256, prepare_only=args.prepare_only)
    except (BadZipFile, KeyError, OSError, TypeError, ValueError, subprocess.SubprocessError) as error:
        parser.exit(1, f"aggregate shadow evidence: {error}\n")
    print(json.dumps(manifest, sort_keys=True))


if __name__ == "__main__":
    main()
