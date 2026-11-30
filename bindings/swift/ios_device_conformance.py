"""Prepare the iPhoneOS app and grade results copied from its container."""

import argparse
from pathlib import Path
import platform
import re
import subprocess
import sys
import tempfile
import uuid

from ios_simulator_conformance import (
    RESULT_LIMIT, build_app, host_command, invoice_grader, read_bounded, stage_fixtures, verify_result,
)


def prepare(compiler, bundle, output, grader, invoice_cases):
    if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
        raise ValueError("building the device probe requires a macOS arm64 host")
    if not re.fullmatch(r"[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+", bundle):
        raise ValueError("expected a reverse-DNS bundle identifier")
    output = output.absolute()
    if output.exists():
        raise ValueError("output directory already exists")
    with tempfile.TemporaryDirectory(prefix="splash-iphoneos-", dir=output.parent) as temporary:
        stage = Path(temporary)
        app = stage / "VMProbe.app"
        app.mkdir()
        build_app(stage, app, bundle, sdk_name="iphoneos")
        target = host_command(["xcrun", "vtool", "-show-build", app / "VMProbe"], stage).decode()
        if not re.search(r"(?m)^\s+platform IOS\s*$", target):
            raise ValueError("linked probe does not target iPhoneOS")
        stage_fixtures(compiler, app, stage, grader, invoice_cases)
        output.mkdir()
        app.rename(output / app.name)
    print(output / app.name)


def grade(compiler, result, run_id, grader, invoice_cases):
    raw = read_bounded(result, RESULT_LIMIT)
    with tempfile.TemporaryDirectory(prefix="splash-iphoneos-grade-") as temporary:
        stage = Path(temporary)
        app = stage / "fixtures"
        app.mkdir()
        expected = stage_fixtures(compiler, app, stage, grader, invoice_cases)
        verify_result(raw, expected, grader, invoice_cases, sdk_name="iphoneos", run_id=run_id)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("splash", type=Path, help="trusted prebuilt Splash CLI")
    commands = parser.add_subparsers(dest="command", required=True)
    build = commands.add_parser("prepare", help="build a device app for development signing")
    build.add_argument("--bundle-id", required=True, help="bundle identifier covered by your development profile")
    build.add_argument("--output", type=Path, required=True, help="new directory for the app bundle")
    check = commands.add_parser("grade", help="grade a result file copied from the app container")
    check.add_argument("result", type=Path)
    check.add_argument("--run-id", type=uuid.UUID, required=True, help="UUID supplied to this device launch")
    args = parser.parse_args()
    try:
        compiler = args.splash.resolve(strict=True)
        grader, invoice_cases = invoice_grader()
        if args.command == "prepare":
            prepare(compiler, args.bundle_id, args.output, grader, invoice_cases)
        else:
            grade(compiler, args.result, str(args.run_id), grader, invoice_cases)
    except (OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired) as err:
        print(f"iPhoneOS conformance failed ({err})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
