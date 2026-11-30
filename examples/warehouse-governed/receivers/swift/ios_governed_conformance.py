"""Grade governed Warehouse in an already booted iOS arm64 simulator."""

import argparse
import json
import os
from pathlib import Path
import platform
import re
import shutil
import signal
import sqlite3
import subprocess
import sys
from tempfile import TemporaryDirectory
import time
import uuid

PACKAGE = Path(__file__).resolve().parent
REPO = PACKAGE.parents[3]
WAREHOUSE_C_ABI = PACKAGE.parents[1] / "cabi"
sys.path[:0] = [str(REPO / "bindings/swift"), str(WAREHOUSE_C_ABI)]

from ios_simulator_conformance import (
    booted_ios, build_runtime_archive, host_command, interrupt, read_bounded, write_probe_info,
)
from warehouse_conformance import mobile_cases, stage_mobile_fixtures as stage_fixtures, verify_mobile_store

BUNDLE_PREFIX = "dev.gosplash.local.warehouseconformance."
REPORT_LIMIT = 8192



def build_app(stage, app, bundle, *, sdk_name="iphonesimulator"):
    module = stage / "warehouse-module"
    module.mkdir()
    header = WAREHOUSE_C_ABI / "splash_warehouse.h"
    (module / "module.modulemap").write_text(
        f"module SplashWarehouseABI {{ header {json.dumps(str(header), ensure_ascii=False)} export * }}\n",
        encoding="utf-8",
    )
    library = stage / "libsplash_warehouse.a"
    # Go's cgo cache must distinguish the simulator and device variants of GOOS=ios.
    swift = build_runtime_archive(
        stage, library, sdk_name, "splash_warehouse_c_abi", build_package="./examples/warehouse-governed/cabi",
        build_cache=stage / f"go-cache-{sdk_name}",
    )
    executable = app / "WarehouseProbe"
    host_command(
        [*swift, "-I", module, PACKAGE / "testdata/WarehouseIOS.swift", PACKAGE / "testdata/WarehouseSQLite.swift",
         library, "-lsqlite3", "-o", executable], stage, timeout=120,
    )
    expected = {"iphonesimulator": "IOSSIMULATOR", "iphoneos": "IOS"}[sdk_name]
    commands = host_command(["xcrun", "vtool", "-show-build", executable], stage).decode()
    loads = re.findall(r"(?m)^[ \t]+cmd[ \t]+(LC_\w+)[ \t]*$", commands)
    platforms = re.findall(r"(?m)^[ \t]+platform[ \t]+([A-Z]+)[ \t]*$", commands)
    if loads != ["LC_BUILD_VERSION"] or platforms != [expected]:
        raise ValueError(f"linked governed probe does not target {sdk_name}")
    write_probe_info(app, bundle, sdk_name, executable.name, "Splash Warehouse Probe")


def verify_launch(raw, run_id, fixture, mode, expected, *, sdk_name="iphonesimulator"):
    captured = json.loads(raw)
    identity = {"runId": run_id, "fixture": fixture, "mode": mode, "sdk": sdk_name}
    if not isinstance(captured, dict) or any(captured.get(field) != value for field, value in identity.items()):
        raise ValueError("governed iOS evidence does not match the selected launch")
    if "error" in captured:
        raise ValueError(f"governed iOS app reported {captured['error']}")
    if captured.keys() != {*identity, "result"} or json.dumps(captured["result"], sort_keys=True) != json.dumps(
        expected, sort_keys=True,
    ):
        raise ValueError(f"{fixture} {mode} returned {captured.get('result')!r}, expected {expected!r}")
    return captured["result"]


def simulator_probe(device, stage, app, bundle, fixtures, issued):
    env = {key: value for key, value in os.environ.items() if not key.startswith("SIMCTL_CHILD_")}

    def simctl(*args):
        return host_command(["xcrun", "simctl", *args], stage, env=env)

    try:
        simctl("install", device, app)
        directory = Path(simctl("get_app_container", device, bundle, "data").decode().strip()) / "Documents"
        directory.mkdir(exist_ok=True)
        staged = directory / "warehouse"
        shutil.copytree(fixtures, staged)
        pids = set()
        for name, fixture, mode, expected, stock, outcome in mobile_cases():
            run_id = str(uuid.uuid4())
            launch = simctl("launch", "--terminate-running-process", device, bundle, run_id, fixture, mode).decode().strip()
            matched = re.fullmatch(re.escape(bundle) + r": ([1-9][0-9]*)", launch)
            if matched is None or matched[1] in pids:
                raise ValueError(f"expected a fresh simulator process, got {launch!r}")
            pids.add(matched[1])
            result_file = directory / f"warehouse-report-{run_id}.json"
            deadline = time.monotonic() + 30
            while not result_file.is_file():
                if time.monotonic() >= deadline:
                    raise ValueError(f"governed iOS {name} did not publish a report")
                time.sleep(0.1)
            verify_launch(read_bounded(result_file, REPORT_LIMIT), run_id, fixture, mode, expected)
            database = staged / fixture / "stock.sqlite"
            verify_mobile_store(database, fixtures / fixture / database.name, issued, stock, outcome)
            print(f"iOS simulator {name} matched the disposition and SQLite oracle (pid {matched[1]})", flush=True)
    finally:
        # A timed-out install can still have reached the simulator.
        simctl("uninstall", device, bundle)
        print(f"Removed temporary governed simulator app {bundle}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--device", type=uuid.UUID, required=True, help="UUID of an already booted iOS simulator")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, interrupt)
    try:
        if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
            raise ValueError("governed iOS simulator conformance requires a macOS arm64 host")
        device = str(args.device).upper()
        name, runtime = booted_ios(device)
        with TemporaryDirectory(prefix="splash-ios-warehouse-") as temporary:
            stage = Path(temporary).resolve()
            bundle = BUNDLE_PREFIX + uuid.uuid4().hex
            app = stage / "WarehouseProbe.app"
            app.mkdir()
            build_app(stage, app, bundle)
            fixtures = stage / "fixtures"
            issued = stage_fixtures(stage, fixtures)
            host_command(["/usr/bin/codesign", "--sign", "-", app], stage)
            print(f"Running {bundle} on {name} ({runtime}, {device})", flush=True)
            simulator_probe(device, stage, app, bundle, fixtures, issued)
    except KeyboardInterrupt:
        print("Governed iOS conformance interrupted", file=sys.stderr)
        return 130
    except (AssertionError, OSError, ValueError, TypeError, KeyError, sqlite3.Error, subprocess.SubprocessError) as error:
        print(f"Governed iOS conformance failed ({error})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
