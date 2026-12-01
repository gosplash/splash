"""Measure source-only selection and fallback on the public closed aggregate fixture."""

import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile
import time

from closed_vm_evidence import output_inside_checkout
import runtime_conformance as conformance

ROOT = {"path": "main.splash", "module": "closed_probe", "name": "main", "kind": "function"}
LANES = ("vm-source", "vm-artifact", "vm-go-embedding")
SOURCES = ("main.splash", "values.splash")
EXPECTED = conformance.embedding.OUTPUT
BASE_LIMIT = len(EXPECTED)
CONTROLS = {
    "outside-capture": ("unaffected", EXPECTED, None),
    "dormant-helper": ("unavailable", EXPECTED, None),
    "imported-arithmetic": ("selected", b"ready\n1\n41\n", None),
    "propagated-result": ("selected", b"ready\n2\n42\n", None),
    "removed-call": ("selected", b"ready\n", b"SPLASH_RUNTIME_LIST_INDEX_OUT_OF_BOUNDS"),
    "tighter-output-budget": ("unaffected", b"ready\n1\n", b"SPLASH_VM_OUTPUT_LIMIT"),
}


EXPECTED_FALLBACKS = {
    "dormant-helper": "source_impact_unavailable",
    "tighter-output-budget": "output_budget_changed",
}


def expected_decision(name):
    if name in EXPECTED_FALLBACKS:
        return "fallback"
    return "required" if CONTROLS[name][0] == "selected" else "eligible"


def source_selection(report):
    try:
        if report["schemaVersion"] != 1 or any(report[side]["verdict"] != "verified" for side in ("base", "candidate")):
            return "unavailable"
        result = report["result"]
        root = result["root"]
        if result["coverage"]["complete"] is not True or root["declaration"] != ROOT:
            return "unavailable"
        sides = [root[side] for side in ("base", "candidate")]
        if any(side["status"] != "matched" or side["complete"] is not True
               or side["membership"] not in ("affected", "not_affected") for side in sides):
            return "unavailable"
        return "selected" if any(side["membership"] == "affected" for side in sides) else "unaffected"
    except (KeyError, TypeError):
        return "unavailable"


def summarize(rows):
    failures = [row for row in rows if row["baselineStatus"] == "passed" and row["candidateStatus"] == "failed"]
    misses = [{"control": row["control"], "lane": row["lane"]}
              for row in failures if row["sourceSelection"] != "selected"]
    recovered = sum(row["sourceSelection"] != "selected" and bool(row["fallback"]) for row in failures)
    raw = len(failures) - len(misses)
    return {
        "pairs": len(rows),
        "rawSelectedPairs": sum(row["sourceSelection"] == "selected" for row in rows),
        "fallbackPairs": sum(bool(row["fallback"]) for row in rows),
        "unscoredPairs": sum(row["baselineStatus"] != "passed" or row["candidateStatus"] == "unavailable" for row in rows),
        "rawFailureRecall": {"selected": raw, "observed": len(failures)} if failures else None,
        "failureRecallWithFallback": {"selected": raw + recovered, "observed": len(failures)} if failures else None,
        "rawMisses": misses,
    }


def changed(source, before, after):
    if source.count(before) != 1:
        raise ValueError(f"aggregate fixture no longer contains exactly one {before!r}")
    return source.replace(before, after)


def control_inputs():
    base = {name: (conformance.embedding.ROOT / name).read_bytes() for name in SOURCES}
    values = base["values.splash"]
    return base, {
        "outside-capture": {**base, "unrelated.splash": b"module unrelated\nfn value() -> Int { return 1 }\n"},
        "dormant-helper": {**base, "values.splash": values + b"\nfn dormant() -> Int { return 9 }\n"},
        "imported-arithmetic": {**base, "values.splash": changed(values, b"n + samples.items[1]", b"n + samples.items[1] - 1")},
        "propagated-result": {**base, "values.splash": changed(values, b"Result.Err(1)", b"Result.Err(2)")},
        "removed-call": {**base, "values.splash": changed(values, b"let n = try first(samples)", b"let n = 0")},
        "tighter-output-budget": base,
    }


def stage(directory, sources):
    directory.mkdir()
    for name, data in sources.items():
        (directory / name).write_bytes(data)


def write_json(path, data):
    with path.open("x", encoding="utf-8") as destination:
        json.dump(data, destination, indent=2)
        destination.write("\n")


def prepare(splash, workspace, output):
    baseline, candidates = control_inputs()
    base = workspace / "base"
    stage(base, baseline)
    base_files = conformance.staged_sources(base)
    runs = []
    for name, candidate in candidates.items():
        directory = workspace / name
        stage(directory, candidate)
        files = conformance.staged_sources(directory)
        limit = BASE_LIMIT - 1 if name == "tighter-output-budget" else BASE_LIMIT
        impact, diagnostic, raw, exit_code = None, None, b"", None
        try:
            result = conformance.embedding.execute(
                [splash, "impact", base / "main.splash", directory / "main.splash", "--json",
                 "--root", ROOT["path"], ROOT["module"], ROOT["name"]],
                workspace,
            )
            raw, exit_code = result.stdout, result.returncode
            if result.stderr:
                diagnostic = result.stderr.decode("utf-8", errors="replace")
            else:
                # Impact can return a nonzero status with incomplete semantic evidence.
                impact = json.loads(raw)
        except (OSError, subprocess.TimeoutExpired, ValueError) as error:
            diagnostic = str(error)
        if conformance.staged_sources(directory) != files or conformance.staged_sources(base) != base_files:
            raise ValueError(f"{name}: staged source changed during proposal")
        raw_report = output / (name + "-impact.json")
        raw_report.write_bytes(raw)
        selection = source_selection(impact)
        fallback = None
        if selection == "unavailable":
            fallback = "source_impact_unavailable"
        elif limit != BASE_LIMIT:
            fallback = "output_budget_changed"
        identities = {}
        if isinstance(impact, dict):
            identities = {side + "Identity": impact[side].get("identity") for side in ("base", "candidate")
                          if isinstance(impact.get(side), dict)}
        runs.append({
            **identities, "control": name, "sourceSelection": selection, "fallback": fallback, "outputBytes": limit,
            "filesSha256": files, "impactReportSha256": conformance.file_sha256(raw_report),
            "impactExitCode": exit_code, "impactDiagnostic": diagnostic,
        })
    return {"baseline": {"filesSha256": base_files, "outputBytes": BASE_LIMIT}, "controls": runs}


def prepare_runtime_inputs(splash, directory, scenario, compiler_digest, consumer_digest, consumer_error):
    files = scenario["filesSha256"]
    if conformance.staged_sources(directory) != files:
        raise ValueError("staged aggregate sources changed before artifact preparation")
    inputs = {"vm-source": {"executableSha256": compiler_digest}}
    errors = {}
    artifact = directory / "application.spb"
    try:
        conformance.embedding.build_closed(splash, directory / ROOT["path"], artifact, directory)
        artifact_digest = conformance.file_sha256(artifact)
    except (OSError, ValueError, subprocess.TimeoutExpired) as error:
        errors["vm-artifact"] = errors["vm-go-embedding"] = str(error)
    else:
        inputs["vm-artifact"] = {"executableSha256": compiler_digest, "closedArtifactSha256": artifact_digest}
        if consumer_digest is not None:
            inputs["vm-go-embedding"] = {"executableSha256": consumer_digest, "closedArtifactSha256": artifact_digest}
    if consumer_error is not None:
        errors["vm-go-embedding"] = consumer_error
    if conformance.staged_sources(directory) != files:
        raise ValueError("staged aggregate sources changed during artifact preparation")
    scenario.update(executionInputs=inputs, preparationErrors=errors)


def prepared_eligibility(baseline, candidate, lane):
    reasons = []
    selection = candidate["sourceSelection"]
    if selection not in ("selected", "unaffected"):
        reasons.append("source_impact_unavailable")
    if baseline["outputBytes"] != candidate["outputBytes"]:
        reasons.append("output_budget_changed")
    before, after = (scenario["executionInputs"].get(lane, {}) for scenario in (baseline, candidate))
    required = ("executableSha256",) if lane == "vm-source" else ("executableSha256", "closedArtifactSha256")
    if any(not all(measurement.get(key) for key in required) for measurement in (before, after)):
        reasons.append("execution_inputs_unavailable")
    elif before["executableSha256"] != after["executableSha256"]:
        reasons.append("executable_changed")
    if reasons:
        return {"decision": "fallback", "reasons": reasons}
    if selection == "selected":
        return {"decision": "required", "reasons": ["source_root_affected"]}

    identities = (candidate.get("baseIdentity"), candidate.get("candidateIdentity"))
    if any(not isinstance(identity, dict) or not all(identity.get(key) for key in ("sourceId", "analysisId"))
           for identity in identities):
        reasons.append("capture_identity_unavailable")
    elif identities[0] != identities[1]:
        reasons.append("capture_identity_changed")
    for name in SOURCES:
        digest = baseline["filesSha256"].get(name)
        if not digest or digest != candidate["filesSha256"].get(name):
            reasons.append("captured_source_bytes_changed")
            break
    if before.get("closedArtifactSha256") != after.get("closedArtifactSha256"):
        reasons.append("closed_artifact_changed")
    if reasons:
        return {"decision": "fallback", "reasons": reasons}
    return {"decision": "eligible", "reasons": ["matching_measured_inputs"]}


def lane_fault(lane, fault):
    if lane == "vm-artifact" and fault == b"SPLASH_VM_OUTPUT_LIMIT":
        return b"SPLASH_VM_OUTPUT_ERROR: portable VM output limit exceeded"
    return fault


def matches_control(observation, lane, expected_output, fault):
    exit_code = observation.get("execution", {}).get("exitCode")
    stderr = observation.get("stderr", "")
    diagnostic = lane_fault(lane, fault)
    return (observation.get("stdout") == expected_output.decode()
            and (exit_code == 0 and not stderr if diagnostic is None
                 else exit_code == 1 and diagnostic.decode() in stderr))


def replay(splash, consumer, directory, scenario, expected_fault):
    fingerprint = scenario["filesSha256"]
    if conformance.staged_sources(directory) != fingerprint:
        raise ValueError("staged aggregate sources changed before replay")
    artifact = directory / "application.spb"
    runtime = directory / "execution"
    runtime.mkdir()
    rows = {}
    for lane in LANES:
        if lane in scenario["preparationErrors"]:
            rows[lane] = {"status": "unavailable", "reason": scenario["preparationErrors"][lane]}
            continue
        flags = ["--max-output-bytes", str(scenario["outputBytes"])]
        path = directory / "main.splash" if lane == "vm-source" else artifact
        command = [consumer, *flags, path] if lane == "vm-go-embedding" else [splash, "run", path, "--backend", "vm", *flags]
        result = {}
        try:
            observed = conformance.observe_command(
                command, runtime, result, artifact=None if lane == "vm-source" else artifact, label=lane,
                expected_inputs=scenario["executionInputs"][lane],
            )
        except (OSError, ValueError, subprocess.TimeoutExpired) as error:
            rows[lane] = {**result, "status": "unavailable", "reason": str(error)}
            continue
        fault = lane_fault(lane, expected_fault)
        if observed.returncode == 0 and not observed.stderr:
            status = "passed" if observed.stdout == EXPECTED else "failed"
        elif observed.returncode == 1 and fault and fault in observed.stderr:
            status = "failed"
        else:
            status = "unavailable"
        rows[lane] = {**result, "status": status, "stdout": observed.stdout.decode("utf-8", errors="replace"),
                      "stderr": observed.stderr.decode("utf-8", errors="replace")}
    if conformance.staged_sources(directory) != fingerprint:
        raise ValueError("staged aggregate sources changed during replay")
    if any(runtime.iterdir()):
        raise ValueError("closed execution changed its empty working directory")
    return rows


def preparation_ledger(proposal, proposal_digest):
    decisions = dict.fromkeys(("eligible", "required", "fallback"), 0)
    unexpected = []
    for control in proposal["controls"]:
        name = control["control"]
        for lane, eligibility in control["eligibility"].items():
            decisions[eligibility["decision"]] += 1
            if (eligibility["decision"] != expected_decision(name)
                    or control["sourceSelection"] != CONTROLS[name][0]
                    or control["fallback"] != EXPECTED_FALLBACKS.get(name)):
                unexpected.append({"control": name, "lane": lane})
    return {"schemaVersion": 1, "mode": "prepare_only", "replayStatus": "not_run", "requiresFullReplay": True,
            "proposalSha256": proposal_digest, "summary": {"pairs": sum(decisions.values()),
                                                          "preparedEligibility": decisions},
            "unexpected": unexpected}


def verify_frozen(splash, output, measured, proposal, proposal_digest):
    if (conformance.file_sha256(output / "proposal.json") != proposal_digest
            or conformance.file_sha256(splash) != measured):
        raise ValueError("frozen proposal or compiler changed")
    for control in proposal["controls"]:
        raw_report = output / (control["control"] + "-impact.json")
        if conformance.file_sha256(raw_report) != control["impactReportSha256"]:
            raise ValueError("impact report changed after preparation")


def verify_prepared_runtime_inputs(workspace, proposal, consumer, consumer_digest):
    if consumer_digest is not None and conformance.file_sha256(consumer) != consumer_digest:
        raise ValueError("prepared Go consumer changed")
    for scenario in (proposal["baseline"], *proposal["controls"]):
        directory = workspace / scenario.get("control", "base")
        if conformance.staged_sources(directory) != scenario["filesSha256"]:
            raise ValueError(f"{directory.name}: prepared sources changed")
        artifact_digest = scenario["executionInputs"].get("vm-artifact", {}).get("closedArtifactSha256")
        if artifact_digest is not None and conformance.file_sha256(directory / "application.spb") != artifact_digest:
            raise ValueError(f"{directory.name}: prepared artifact changed")


def run(splash, output, *, prepare_only=False, preparation_output=None):
    measured = conformance.file_sha256(splash)
    with tempfile.TemporaryDirectory(prefix="splash-aggregate-shadow-") as temporary:
        workspace = Path(temporary)
        start = time.perf_counter_ns()
        proposal = prepare(splash, workspace, output)
        proposal_ns = time.perf_counter_ns() - start
        start = time.perf_counter_ns()
        consumer, consumer_digest, consumer_error = None, None, None
        try:
            consumer = conformance.embedding.build_consumer(workspace)
            consumer_digest = conformance.file_sha256(consumer)
        except (OSError, ValueError, subprocess.TimeoutExpired) as error:
            consumer_error = str(error)
        baseline = proposal["baseline"]
        for scenario in (baseline, *proposal["controls"]):
            directory = workspace / scenario.get("control", "base")
            prepare_runtime_inputs(splash, directory, scenario, measured, consumer_digest, consumer_error)
        for control in proposal["controls"]:
            control["eligibility"] = {lane: prepared_eligibility(baseline, control, lane) for lane in LANES}
        preparation_ns = time.perf_counter_ns() - start
        proposal.update(compilerSha256=measured, oracleSha256=hashlib.sha256(EXPECTED).hexdigest(), requiresFullReplay=True)
        proposal_path = output / "proposal.json"
        write_json(proposal_path, proposal)
        proposal_digest = conformance.file_sha256(proposal_path)
        if prepare_only or preparation_output is not None:
            verify_frozen(splash, output, measured, proposal, proposal_digest)
            verify_prepared_runtime_inputs(workspace, proposal, consumer, consumer_digest)
            receipt = preparation_ledger(proposal, proposal_digest)
            destination = output if prepare_only else preparation_output
            if preparation_output is not None:
                staged = {"proposal.json": proposal_digest,
                          **{control["control"] + "-impact.json": control["impactReportSha256"]
                             for control in proposal["controls"]}}
                for name, expected in staged.items():
                    data = (output / name).read_bytes()
                    if hashlib.sha256(data).hexdigest() != expected:
                        raise ValueError("frozen input changed while retaining preparation")
                    with (destination / name).open("xb") as copy:
                        copy.write(data)
            write_json(destination / "preparation.json", receipt)
            if prepare_only:
                return receipt

        start = time.perf_counter_ns()
        base = replay(splash, consumer, workspace / "base", baseline, None)
        rows, unexpected = [], []
        for control in proposal["controls"]:
            name, selection, fallback = (control[key] for key in ("control", "sourceSelection", "fallback"))
            expected_selection, expected_output, fault = CONTROLS[name]
            candidate = replay(splash, consumer, workspace / name, control, fault)
            for lane, seen in candidate.items():
                eligibility = control["eligibility"][lane]
                confirmed = (eligibility["decision"] == "eligible" and base[lane]["status"] == "passed"
                             and seen["status"] == "passed")
                rows.append({"control": name, "lane": lane, "sourceSelection": selection, "fallback": fallback,
                             "baselineStatus": base[lane]["status"], "candidateStatus": seen["status"], "observation": seen,
                             "eligibility": eligibility, "confirmedEligibility": confirmed})
                expected_status = "passed" if expected_output == EXPECTED and fault is None else "failed"
                if (selection != expected_selection or fallback != EXPECTED_FALLBACKS.get(name)
                        or base[lane]["status"] != "passed" or seen["status"] != expected_status
                        or not matches_control(seen, lane, expected_output, fault)
                        or eligibility["decision"] != expected_decision(name)):
                    unexpected.append({"control": name, "lane": lane})
        replay_ns = time.perf_counter_ns() - start
        verify_frozen(splash, output, measured, proposal, proposal_digest)
        counts = dict.fromkeys(("eligible", "required", "fallback"), 0)
        for row in rows:
            counts[row["eligibility"]["decision"]] += 1
        counts["confirmed"] = sum(row["confirmedEligibility"] for row in rows)
        summary = summarize(rows)
        summary["preparedEligibility"] = counts
        report = {"schemaVersion": 1, "mode": "shadow", "requiresFullReplay": True, "proposalSha256": proposal_digest,
                  "timingNs": {"proposal": proposal_ns, "preparation": preparation_ns, "fullReplay": replay_ns,
                               "fullReplayIncludingConsumerBuild": preparation_ns + replay_ns},
                  "baseline": base, "summary": summary, "unexpected": unexpected, "rows": rows}
        write_json(output / "report.json", report)
        return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--splash", required=True, type=Path, help="trusted prebuilt Splash CLI")
    parser.add_argument("--output", required=True, type=Path, help="new directory outside the checkout")
    preparation = parser.add_mutually_exclusive_group()
    preparation.add_argument("--prepare-only", action="store_true", help="freeze inputs without launching any runtime lane")
    preparation.add_argument("--preparation-output", type=Path, help="new directory to retain preparation before replay")
    args = parser.parse_args()
    try:
        splash, output = args.splash.resolve(strict=True), args.output.resolve()
        if not splash.is_file() or output_inside_checkout(output, conformance.REPO):
            raise ValueError("use a regular Splash executable and an output directory outside the checkout")
        preparation_output = args.preparation_output.resolve() if args.preparation_output is not None else None
        if preparation_output is not None and (output_inside_checkout(preparation_output, conformance.REPO)
                or preparation_output == output or output in preparation_output.parents or preparation_output in output.parents):
            raise ValueError("use a separate preparation directory outside the checkout")
        output.mkdir()
        if preparation_output is not None:
            preparation_output.mkdir()
        report = run(splash, output, prepare_only=args.prepare_only, preparation_output=preparation_output)
    except (KeyError, OSError, subprocess.SubprocessError, TypeError, ValueError) as error:
        parser.exit(1, f"closed aggregate shadow: {error}\n")
    print(json.dumps(report["summary"], sort_keys=True))
    return 1 if report["unexpected"] else 0


if __name__ == "__main__":
    raise SystemExit(main())
