"""Replay the earlier end-to-end authority comparison fixtures."""

import argparse
import hashlib
import json
from pathlib import Path
import random
import statistics
import subprocess
import tempfile
import time


GATES = {
    "no approvals": 0,
    "parallel bypass": 1,
    "shared gates": 12,
    "late bypass": 2,
    "reordered gates": 400,
}
FUNCTIONS = 1000
ROOTS = 40


def write_capture(entry, fixture, side):
    entry.parent.mkdir(parents=True)
    late = fixture == "late bypass"
    order = list(range(GATES[fixture]))
    if fixture == "reordered gates" and side == "head":
        order[:2] = [1, 0]
    with entry.open("w", encoding="utf-8") as source:
        source.write(f"module warehouse\n// {side}\n")
        for index in range(FUNCTIONS):
            body = f"work_{index + 1}()" if index < FUNCTIONS - 1 else ""
            if late and index == FUNCTIONS - 1:
                body = "gate_0() gate_1()"
            source.write(f"fn work_{index}() needs DB.write {{ {body} }}\n")
        if late:
            source.write("fn reserve() needs DB.write {}\n")
        for position, index in enumerate(order):
            body = f"gate_{order[position + 1]}()" if position + 1 < len(order) else "work_0()"
            if late:
                body = "reserve()" if index == 0 or side == "head" else ""
            source.write(f"approve fn gate_{index}() needs DB.write {{ {body} }}\n")
        for index in range(ROOTS):
            if fixture == "parallel bypass":
                body = "work_0() gate_0()"
            elif fixture in ("no approvals", "late bypass"):
                body = "work_0()"
            else:
                body = f"gate_{order[0]}()"
            source.write(f"agent fn root_{index}() needs DB.write {{ {body} }}\n")


def measure(binary, entries):
    started = time.perf_counter_ns()
    run = subprocess.run(
        [binary, "authority", "diff", *entries, "--json", "--semantic"],
        capture_output=True,
        check=True,
    )
    elapsed = time.perf_counter_ns() - started
    assert not run.stderr, run.stderr
    report = json.loads(run.stdout)
    assert all(report[side]["verdict"] == "verified" for side in ("base", "head"))
    return elapsed, run.stdout, report["comparison"]


def grade_paths(fixture, before, after):
    wanted = set()
    for root in (f"root_{index}" for index in range(ROOTS)):
        if fixture == "late bypass":
            wanted.add((root, "reserve", "gate_0", "removed"))
        elif fixture == "reordered gates":
            wanted.add((root, "gate_0", "gate_1", "added"))
            wanted.add((root, "gate_1", "gate_0", "removed"))
    for paths in (before, after):
        assert paths["complete"] is True
        assert paths["status"] == ("changed" if wanted else "unchanged")
        rows = paths["changes"]
        assert len(rows) == len(wanted)
        assert {
            (row["root"]["name"], row["target"]["name"], row["approval"]["name"], row["kind"])
            for row in rows
        } == wanted
    for prior, current in zip(before["changes"], after["changes"]):
        current = current.copy()
        assert current.pop("bypassStatus") == "available"
        assert "bypass" in current
        assert prior == current


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for label in ("published", "before", "after"):
        parser.add_argument(label, type=Path)
    parser.add_argument("--samples", type=int, default=9)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    if args.samples < 1:
        parser.error("--samples must be positive")
    binaries = {label: getattr(args, label).resolve() for label in ("published", "before", "after")}
    seed = 95
    rng = random.Random(seed)
    data = {
        "samplesPerCell": args.samples,
        "seed": seed,
        "cache": "fresh processes after one priming run per binary and fixture",
        "binaries": {
            label: {
                "sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
                "buildInfo": subprocess.check_output(["go", "version", "-m", binary], text=True),
            }
            for label, binary in binaries.items()
        },
        "captures": {},
        "samples": [],
    }
    with tempfile.TemporaryDirectory() as directory:
        for fixture in GATES:
            entries = [Path(directory) / fixture / side / "main.splash" for side in ("base", "head")]
            for side, entry in zip(("base", "head"), entries):
                write_capture(entry, fixture, side)
            data["captures"][fixture] = [hashlib.sha256(entry.read_bytes()).hexdigest() for entry in entries]
            first_digest = {}
            for sample in range(-1, args.samples):
                order = list(binaries)
                rng.shuffle(order)
                comparisons = {}
                for label in order:
                    elapsed, raw, comparisons[label] = measure(binaries[label], entries)
                    digest = hashlib.sha256(raw).hexdigest()
                    assert digest == first_digest.setdefault(label, digest)
                    if sample >= 0:
                        data["samples"].append({
                            "fixture": fixture, "binary": label, "sample": sample,
                            "ns": elapsed, "bytes": len(raw),
                        })
                before = comparisons["before"].pop("requiredApprovalPaths")
                after = comparisons["after"].pop("requiredApprovalPaths")
                grade_paths(fixture, before, after)
                assert comparisons["published"] == comparisons["before"] == comparisons["after"]
            for label in binaries:
                samples = [row for row in data["samples"] if row["fixture"] == fixture and row["binary"] == label]
                values = [row["ns"] / 1e6 for row in samples]
                print(f"{fixture:16} {label:10} {statistics.median(values):6.2f} ms "
                      f"({min(values):.2f}–{max(values):.2f}) {samples[0]['bytes']:,} B")
    args.output.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
