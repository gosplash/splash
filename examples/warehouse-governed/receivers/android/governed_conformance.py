"""Build a governed Warehouse APK and grade its private SQLite ledgers."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shlex
import sqlite3
import subprocess
import sys
from tempfile import TemporaryDirectory
import uuid
import zipfile

PACKAGE = Path(__file__).resolve().parent
REPO = PACKAGE.parents[3]
WAREHOUSE_C_ABI = PACKAGE.parents[1] / "cabi"
sys.path[:0] = [str(REPO / "bindings/android"), str(WAREHOUSE_C_ABI)]

from apk_conformance import AndroidAPK, app_fixture_path, assemble_apk, decode_receipt, run_build
from conformance import AndroidEmulator, android_toolchain, oracle
from package_aar import verify_elf
from warehouse_conformance import mobile_cases, stage_mobile_fixtures, verify_mobile_store

SOURCES = PACKAGE / "governed"
RUNNER = "dev.gosplash.governed.Probe"
RUNTIME = "libsplash_warehouse.so"
JNI = "libsplash_warehouse_probe.so"
FILE_LIMITS = {"envelope.json": 1024 * 1024, "invocation.json": 64 * 1024, "stock.sqlite": 16 * 1024 * 1024}


def build_apk(ndk_bin, android_jar, build_tools, java_home, package, stage):
    cc, env = android_toolchain(ndk_bin)
    runtime, bridge = stage / RUNTIME, stage / JNI
    subprocess.run(
        ["go", "build", "-trimpath", "-tags=splash_warehouse_c_abi", "-buildmode=c-shared",
         "-o", runtime, "./examples/warehouse-governed/cabi"], cwd=REPO, env=env, check=True, timeout=180,
    )
    run_build(
        [cc, "-std=c11", "-Wall", "-Wextra", "-Werror", "-fPIC", "-pthread", "-I", WAREHOUSE_C_ABI, "-shared",
         "-Wl,-z,defs", "-Wl,-z,max-page-size=16384", SOURCES / "probe.c", "-L", stage,
         "-lsplash_warehouse", "-o", bridge], stage, "governed JNI bridge", env=env,
    )
    for library in (runtime, bridge):
        elf = oracle.successful(
            oracle.execute([ndk_bin / "llvm-readelf", "-h", "-l", "-d", "-n", "-W", library], stage, env=os.environ),
            f"inspect {library.name}",
        ).decode("ascii")
        verify_elf(elf, bridge=False)
        if library == bridge and f"Shared library: [{RUNTIME}]" not in elf:
            raise ValueError("governed JNI bridge has the wrong native dependency")
    return assemble_apk(stage, package, RUNNER, [SOURCES / "Probe.java", SOURCES / "WarehouseSQLite.java"],
                        [runtime, bridge], android_jar, build_tools, java_home)


def verify_launch(raw, nonce, fixture, mode, expected):
    result = json.loads(raw)
    identity = {"nonce": nonce, "fixture": fixture, "mode": mode}
    if (not isinstance(result, dict) or result.keys() != {*identity, "pid", "result"}
            or any(result[key] != value for key, value in identity.items())):
        raise ValueError("governed Android evidence does not match the selected launch")
    if type(result["pid"]) is not int or result["pid"] <= 0:
        raise ValueError("governed Android report requires a positive process ID")
    if json.dumps(result["result"], sort_keys=True) != json.dumps(expected, sort_keys=True):
        raise ValueError(f"{fixture} {mode} returned {result['result']!r}, expected {expected!r}")
    return result["pid"]


def snapshot_database(device, package, name):
    label = "Android SQLite snapshot"
    # API 24's head lacks byte-count mode. Read one extra block to detect oversize ledgers.
    block_size = 64 * 1024
    count = FILE_LIMITS["stock.sqlite"] // block_size + 1
    read = shlex.join(["/system/bin/dd", f"if={app_fixture_path(name)}", f"bs={block_size}", f"count={count}"])
    command = shlex.join(["run-as", package, "/system/bin/sh", "-c", f"exec {read} 2>/dev/null"])
    content = oracle.successful(device.completed(command, label), label)
    if not 0 < len(content) <= FILE_LIMITS["stock.sqlite"]:
        raise ValueError("Android SQLite snapshot is outside the size limit")
    return content


def grade_target(device, apk, package, fixtures, issued):
    api = device.require_supported()
    app = AndroidAPK(device, package)
    pids = set()
    with app.installed(apk):
        for fixture in sorted(fixtures.iterdir()):
            for file, limit in FILE_LIMITS.items():
                app.stage_fixture(fixture / file, f"{fixture.name}/{file}", limit=limit)
        for name, fixture, mode, expected, stock, outcome in mobile_cases():
            device.confirm(shlex.join(["/system/bin/am", "force-stop", "--user", "0", package]),
                           "stop temporary governed app")
            nonce = uuid.uuid4().hex
            response = device.shell(
                "/system/bin/am", "instrument", "--user", "0", "-w", "-r", "-e", "nonce", nonce,
                "-e", "fixture", fixture, "-e", "mode", mode, f"{package}/{RUNNER}",
            )
            result = oracle.successful(decode_receipt(response, nonce), "governed Android launch")
            pid = verify_launch(result, nonce, fixture, mode, expected)
            if pid in pids:
                raise ValueError("expected a fresh Android process for every launch")
            pids.add(pid)
            database = device.stage / f"{name}.sqlite"
            database.write_bytes(snapshot_database(device, package, f"{fixture}/stock.sqlite"))
            verify_mobile_store(database, fixtures / fixture / "stock.sqlite", issued, stock, outcome)
            print(f"Android arm64 API {api} {name} matched the disposition and SQLite oracle (pid {pid})", flush=True)
    print(f"Removed temporary governed Android app from API {api}")


def grade(adb, serials, ndk_bin, android_jar, build_tools, java_home):
    with TemporaryDirectory(prefix="splash-governed-android-") as temporary:
        stage = Path(temporary).resolve()
        package = f"dev.gosplash.probe.w{uuid.uuid4().hex}"
        apk = build_apk(ndk_bin, android_jar, build_tools, java_home, package, stage)
        print(f"Governed APK SHA-256 {hashlib.sha256(apk.read_bytes()).hexdigest()}", flush=True)
        fixtures = stage / "fixtures"
        issued = stage_mobile_fixtures(stage, fixtures)
        for serial in serials:
            target = stage / serial
            device = AndroidEmulator(adb, serial, target)
            target.mkdir()
            grade_target(device, apk, package, fixtures, issued)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ("adb", "ndk-bin", "android-jar", "build-tools", "java-home"):
        parser.add_argument(f"--{option}", type=Path, required=True)
    parser.add_argument("--serial", action="append", required=True, help="explicit arm64 emulator serial (repeatable)")
    args = parser.parse_args()
    try:
        if len(args.serial) != len(set(args.serial)):
            raise ValueError("select each Android emulator once")
        grade(args.adb.resolve(strict=True), args.serial, args.ndk_bin.resolve(strict=True),
              args.android_jar.resolve(strict=True), args.build_tools.resolve(strict=True),
              args.java_home.resolve(strict=True))
    except (AssertionError, OSError, ValueError, KeyError, sqlite3.Error, subprocess.SubprocessError,
            zipfile.BadZipFile) as error:
        print(f"Governed Android conformance failed ({error})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
