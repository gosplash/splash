"""Grade the opt-in governed Warehouse C ABI and its macOS Swift consumer."""

import argparse
from contextlib import ExitStack, closing
import json
import os
from pathlib import Path
import platform
import shutil
import sqlite3
import subprocess
import sys
from tempfile import TemporaryDirectory
from unittest.mock import patch


PACKAGE = Path(__file__).resolve().parent
REPO = PACKAGE.parents[1]
DURABLE = REPO / "examples/warehouse-durable-reservation"
sys.path[:0] = [str(REPO / "examples/authority-review"), str(DURABLE)]

import reservation_store
from protected_warehouse_admission_input import main as stage_typed_admission
from test_protected_warehouse_admission_input import WarehouseAdmissionInputTests


ORDER = [{"sku": 2307, "quantity": 3}, {"sku": 1412, "quantity": 4}]
OPENING = {1412: 10, 2307: 9}
CLOSING = {1412: 6, 2307: 6}
NO_PATH = {"PATH": ""}


def executable(command, *, cwd, env=None, timeout=60, input_bytes=None):
    result = subprocess.run(command, cwd=cwd, env=env, input=input_bytes,
                            capture_output=True, check=False, timeout=timeout)
    if result.returncode or result.stderr:
        diagnostic = (result.stdout + result.stderr).decode("utf-8", errors="replace")
        raise ValueError(f"{command[0]} exited with {result.returncode}\n{diagnostic}")
    return result.stdout


def stage_promotion(root):
    with ExitStack() as cleanup:
        fixture = WarehouseAdmissionInputTests("test_typed_order_returns_exact_three_file_snapshot_and_raw_receipt_pin")
        cleanup.callback(fixture.doClassCleanups)
        fixture.setUpClass()
        cleanup.callback(fixture.doCleanups)
        fixture.setUp()
        policy, provider, _ = fixture.promotion_fixture(typed_order=True)
        policy_file = root / "supervisor-policy.json"
        policy_file.write_text(json.dumps(policy), encoding="utf-8")
        admission = root / "admission"
        with patch("protected_warehouse_admission_input.GitHub", return_value=provider):
            stage_typed_admission(["--policy", str(policy_file), "--workflow-id", "71", "--run-id", "81",
                                   "--artifact-id", "91", "--output", str(admission)])
        target = json.loads((admission / "target.json").read_bytes())
        return admission / "envelope.json", target


def cmdbuild(command, *, cwd, env=None, timeout=120):
    # Build tools may issue diagnostics on stderr even when they succeed.
    subprocess.run(command, cwd=cwd, env=env, timeout=timeout, check=True)


def absolute_package_dir(path):
    if not path.is_absolute():
        raise ValueError(f"expected an absolute package directory, got {path}")
    package = path.resolve(strict=True)
    if not package.is_dir():
        raise ValueError(f"expected a package directory, got {package}")
    return package


def require_package_file(package, name):
    path = package / name
    if path.is_symlink() or not path.is_file() or not path.resolve(strict=True).is_relative_to(package):
        raise ValueError(f"expected a regular file in the package at {path}")
    return path


def build_clients(root, *, c_only, package=None):
    mac = platform.system() == "Darwin"
    cc = ["xcrun", "clang"] if mac else ["cc", "-pthread"]
    if package is None:
        env = {**os.environ, "CGO_ENABLED": "1", "GOTOOLCHAIN": "local", "GOENV": "off", "GOFLAGS": "",
               "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off"}
        includes = PACKAGE
        library = root / "libsplash.a"
        cmdbuild(["go", "build", "-trimpath", "-tags=splash_c_abi,splash_warehouse_c_abi",
                  "-buildmode=c-archive", "-o", library, "./cmd/splash-cabi"], cwd=REPO, env=env)
    else:
        includes = require_package_file(package, "include/splash_warehouse.h").parent
        library = require_package_file(package, "lib/libsplash_warehouse.a" if mac else "lib/libsplash_warehouse.so")
        if mac and not c_only:
            require_package_file(package, "include/module.modulemap")
        if not mac:
            cc += ["-Xlinker", "-rpath", "-Xlinker", str(library.parent)]
    c_client = root / "warehouse-c"
    cmdbuild([*cc, "-std=c11", "-Wall", "-Wextra", "-Werror", "-I", includes,
              PACKAGE / "testdata/warehouse.c", library, "-o", c_client], cwd=root)
    if c_only:
        return c_client, None
    if package is None:
        includes = root / "module"
        includes.mkdir()
        shutil.copyfile(PACKAGE / "splash_warehouse.h", includes / "splash_warehouse.h")
        (includes / "module.modulemap").write_text(
            'module SplashWarehouseABI { header "splash_warehouse.h" export * }\n', encoding="ascii",
        )
    swift_client = root / "warehouse-swift"
    cmdbuild(["swiftc", "-warnings-as-errors", "-I", includes, REPO / "bindings/swift/testdata/WarehouseGoverned.swift",
              library, "-o", swift_client], cwd=root)
    return c_client, swift_client


def issued_order(target):
    return {
        "issuer": "warehouse-supervisor",
        "issuanceId": "order-1",
        "target": target,
        "authorization": {
            "operation": {"name": "inventory.reserve_batch", "version": 1},
            "lines": ORDER,
            "scope": [1412, 2307],
            "principal": "warehouse-operator",
            "invocation": "commit-order-1",
            "expiresUnixSeconds": 2_000_000_000,
            "expiresNanoseconds": 0,
        },
    }


def verify_store(database, issued, stock, outcome):
    receipt_id = 1 if outcome == "committed" else None
    with closing(sqlite3.connect(database.as_uri() + "?mode=ro", uri=True)) as db:
        observed = dict(db.execute("SELECT sku, quantity FROM stock"))
        rows = db.execute("SELECT outcome, receipt_id, receipt_lines FROM decisions").fetchall()
    expected_lines = ORDER if receipt_id else None
    if (observed != stock or len(rows) != 1 or rows[0][:2] != (outcome, receipt_id)
            or (json.loads(rows[0][2]) if rows[0][2] else None) != expected_lines):
        raise ValueError("durable stock or exactly-once decision does not match the oracle")
    reconciled = reservation_store.reconcile(database, issued["issuer"], issued["issuanceId"])
    expected_receipt = {"id": receipt_id, "lines": ORDER} if receipt_id else None
    if (reconciled["requestDigest"] != reservation_store.binding_digest(issued)
            or reconciled["result"] != {"outcome": outcome, "receipt": expected_receipt}):
        raise ValueError("the persisted result does not reconcile to the independently issued request")


def report(status, state, consumption, *, receipt=0, rejection=0, code=""):
    lines = [[row["sku"], row["quantity"]] for row in ORDER] if receipt else [[0, 0], [0, 0]]
    return {"status": status, "state": state, "consumption": consumption, "rejection": rejection,
            "receipt": receipt, "callbackCount": 1, "code": code, "lines": lines}


SHORTAGE = {1412: 3, 2307: 9}


def stage_mobile_fixtures(stage, fixtures):
    # Use the same captured profile-3 artifact and separate pin in every launch.
    envelope, pins = stage_promotion(stage)
    issued = issued_order(pins)
    auth = issued["authorization"]
    invocation = {
        "receiptPin": pins["receiptSha256"],
        "order": ORDER,
        "grant": {"role": "commit", "principal": auth["principal"], "invocation": auth["invocation"],
                  "scope": list(reversed(auth["scope"]))},
        "issued": issued,
        "expectedDigest": reservation_store.binding_digest(issued),
    }
    for name, stock in (("normal", OPENING), ("shortage", SHORTAGE), ("lost", OPENING), ("post-fault", OPENING)):
        case = fixtures / name
        case.mkdir(parents=True)
        shutil.copyfile(envelope, case / "envelope.json")
        (case / "invocation.json").write_text(json.dumps(invocation), encoding="utf-8")
        database = case / "stock.sqlite"
        reservation_store.create(database, stock)
        reservation_store.register_issuer(database, issued["issuer"])
        reservation_store.issue(database, issued)
    print(f"Profile-3 bytecode {pins['artifactSha256']} · admission receipt {pins['receiptSha256']}")
    return issued


def ledger_snapshot(path):
    with closing(sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)) as database:
        return tuple(database.iterdump())


def mobile_cases():
    bad_pin = {**report(2, 0, 0), "callbackCount": 0}
    committed = report(0, 1, 1, receipt=1)
    denied = report(4, 0, 0, code="SPLASH_VM_HOST_OPERATION_DENIED")
    shortage = report(0, 2, 1, rejection=1)
    lost = report(4, 3, 2, code="SPLASH_VM_HOST_UNAVAILABLE")
    post_fault = report(4, 1, 1, receipt=1, code="SPLASH_VM_OUTPUT_LIMIT")
    return (
        ("wrong-pin", "normal", "wrong-pin", bad_pin, OPENING, None),
        ("committed", "normal", "commit", committed, CLOSING, "committed"),
        ("restart", "normal", "commit", denied, CLOSING, "committed"),
        ("shortage", "shortage", "commit", shortage, SHORTAGE, "insufficient_stock"),
        ("lost", "lost", "lost", lost, CLOSING, "committed"),
        ("post-fault", "post-fault", "post-fault", post_fault, CLOSING, "committed"),
    )


def verify_mobile_store(database, original, issued, stock, outcome):
    if outcome is None:
        if database.read_bytes() != original.read_bytes() or ledger_snapshot(database) != ledger_snapshot(original):
            raise ValueError("rejection before dispatch changed SQLite state")
    else:
        verify_store(database, issued, stock, outcome)


def verify_durable_host(root, runtime, client, envelope, issued, digest, *, label, adapter, race_adapter):
    target = issued["target"]
    args = [client, envelope, target["receiptSha256"], target["artifactSha256"], digest,
            Path(sys.executable).resolve(), adapter]
    committed = report(0, 1, 1, receipt=1)
    denied = report(4, 0, 0, code="SPLASH_VM_HOST_OPERATION_DENIED")
    fail_after_commit = report(4, 1, 1, receipt=1, code="SPLASH_VM_OUTPUT_LIMIT")
    lost = report(4, 3, 2, code="SPLASH_VM_HOST_UNAVAILABLE")
    shortage = report(0, 2, 1, rejection=1)
    for name, mode, stock, remaining, outcome, expected in (
        ("race", "commit", OPENING, CLOSING, "committed", committed),
        ("lost", "lost", OPENING, CLOSING, "committed", lost),
        ("post-fault", "post-fault", OPENING, CLOSING, "committed", fail_after_commit),
        ("shortage", "commit", {1412: 3, 2307: 9}, {1412: 3, 2307: 9}, "insufficient_stock", shortage),
    ):
        database = root / f"{name}.sqlite"
        reservation_store.create(database, stock)
        reservation_store.register_issuer(database, issued["issuer"])
        reservation_store.issue(database, issued)
        command = [*args, database, mode]
        if name == "race":
            processes = []
            try:
                race_command = [*args[:-1], race_adapter, database, mode]
                for _ in range(2):
                    processes.append(subprocess.Popen(race_command, cwd=runtime, env=NO_PATH,
                                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE))
                replies = []
                for process in processes:
                    stdout, stderr = process.communicate(timeout=30)
                    if process.returncode or stderr:
                        raise ValueError(f"{label} worker failed: {stderr.decode('utf-8', errors='replace')}")
                    replies.append(json.loads(stdout))
                if len(list(root.glob("arrived-*"))) != 2:
                    raise ValueError(f"both {label} workers must reach the store barrier")
                if replies.count(committed) != 1 or replies.count(denied) != 1:
                    raise ValueError(f"{label} workers returned {replies!r}, expected one commit and one denial")
            finally:
                for process in processes:
                    if process.poll() is None:
                        process.kill()
                        process.communicate()
            expected = denied
        actual = json.loads(executable(command, cwd=runtime, env=NO_PATH, timeout=30))
        if actual != expected:
            raise ValueError(f"{name}: expected {expected!r}, got {actual!r}")
        verify_store(database, issued, remaining, outcome)
        print(f"{label} {name} matched the durable disposition and SQLite oracle")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--c-only", action="store_true", help="run the direct C host without the macOS Swift client")
    parser.add_argument("--package-dir", type=Path, help="absolute path to the extracted governed runtime package")
    args = parser.parse_args(argv)
    host = (platform.system(), platform.machine())
    if not args.c_only and host != ("Darwin", "arm64"):
        parser.error("Swift governed conformance requires macOS arm64")
    try:
        package = absolute_package_dir(args.package_dir) if args.package_dir is not None else None
        if package is not None and host not in (("Darwin", "arm64"), ("Linux", "aarch64")):
            raise ValueError("governed runtime packages require macOS or Linux arm64")
        with TemporaryDirectory(prefix="splash-warehouse-ffi-") as temporary:
            root = Path(temporary).resolve()
            c_client, swift_client = build_clients(root, c_only=args.c_only, package=package)
            envelope, target = stage_promotion(root)
            issued = issued_order(target)
            digest = reservation_store.binding_digest(issued)
            runtime = root / "runtime"
            runtime.mkdir()
            stdout = executable([c_client, envelope, target["receiptSha256"], target["artifactSha256"], digest],
                                cwd=runtime, env=NO_PATH)
            print(stdout.decode("utf-8").strip())
            if swift_client is not None:
                race_adapter = root / "race_adapter.py"
                race_adapter.write_text(
                    f"import sys\nsys.path.insert(0, {str(DURABLE)!r})\n"
                    "from test_worker_integration import run_adapter\nrun_adapter('race')\n",
                    encoding="utf-8",
                )
                verify_durable_host(root, runtime, swift_client, envelope, issued, digest, label="Swift",
                                    adapter=DURABLE / "reservation_store.py", race_adapter=race_adapter)
            if any(runtime.iterdir()):
                raise ValueError("the empty runtime directory acquired files during replay")
    except (AssertionError, OSError, ValueError, subprocess.SubprocessError) as error:
        parser.exit(1, f"Governed Warehouse conformance failed ({error})\n")


if __name__ == "__main__":
    main()
