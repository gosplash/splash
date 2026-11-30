"""Grade the governed Kotlin/JVM binding on macOS or Linux arm64."""

import argparse
from contextlib import redirect_stdout
from io import StringIO
import json
import os
from pathlib import Path
import platform
import shlex
import subprocess
import sys
from tempfile import TemporaryDirectory

PACKAGE = Path(__file__).resolve().parent
REPO = PACKAGE.parents[3]
WAREHOUSE_C_ABI = PACKAGE.parents[1] / "cabi"
sys.path[:0] = [str(REPO / "bindings/kotlin"), str(WAREHOUSE_C_ABI)]

from conformance import (
    NATIVE_ACCESS, TARGETS, absolute_path, compiler_options, verify_toolchains,
)
from warehouse_conformance import (
    NO_PATH, executable, issued_order, reservation_store, stage_promotion, verify_durable_host,
)
from test_worker_integration import run_adapter


def reserve_fixture(*, race):
    """Adapt the bounded test-client protocol to the reference SQLite store."""
    if len(sys.argv) != 3 or sys.argv[1] != "reserve":
        raise ValueError("expected reserve and the test database")
    data = sys.stdin.buffer.read(16385)
    rows = data.decode("ascii").splitlines()
    if len(data) > 16384 or len(rows) != 14:
        raise ValueError("invalid bounded Warehouse fixture request")
    digest, issuer, issuance_id, receipt, artifact, principal, invocation, seconds, nanos, scope, *lines = rows
    request = {
        "issuer": bytes.fromhex(issuer).decode("utf-8"),
        "issuanceId": bytes.fromhex(issuance_id).decode("utf-8"),
        "target": {"role": "commit", "receiptSha256": receipt, "artifactSha256": artifact},
        "authorization": {
            "operation": {"name": "inventory.reserve_batch", "version": 1},
            "principal": bytes.fromhex(principal).decode("utf-8"),
            "invocation": bytes.fromhex(invocation).decode("utf-8"),
            "scope": [int(sku) for sku in scope.split(",")],
            "lines": [
                {"sku": int(lines[0]), "quantity": int(lines[1])},
                {"sku": int(lines[2]), "quantity": int(lines[3])},
            ],
            "expiresUnixSeconds": int(seconds),
            "expiresNanoseconds": int(nanos),
        },
    }
    if reservation_store.binding_digest(request) != digest:
        raise ValueError("Kotlin callback request disagrees with the independently computed binding")
    if race:
        sys.stdin = StringIO(json.dumps(request))
        with redirect_stdout(StringIO()) as output:
            run_adapter("race")
        result = json.loads(output.getvalue())
    else:
        result = reservation_store.reserve(Path(sys.argv[2]), request)
    decision = result["result"] or {}
    receipt = decision.get("receipt") or {"id": 0, "lines": [{"sku": 0, "quantity": 0}] * 2}
    print("\n".join(map(str, [
        result["requestDigest"], result["state"], result["consumption"], decision.get("outcome", "-"), receipt["id"],
        *(value for line in receipt["lines"] for value in (line["sku"], line["quantity"])),
    ])))


def build_receiver(root, java_home, kotlinc, target):
    env = {
        **os.environ, "JAVA_HOME": str(java_home), "CGO_ENABLED": "1", "GOTOOLCHAIN": "local",
        "GOOS": target.goos, "GOARCH": "arm64", "GOENV": "off", "GOFLAGS": "", "GOWORK": "off",
        "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    }
    governed_library = root / f"libsplash_warehouse{target.shared_suffix}"
    binding = root / "SplashWarehouse.jar"
    closed = root / f"libsplash_closed{target.shared_suffix}"

    java = java_home / "bin/java"
    verify_toolchains(java, kotlinc, root, env, target)
    for library, tags, build_package in (
        (governed_library, "splash_warehouse_c_abi", "./examples/warehouse-governed/cabi"),
        (closed, "splash_c_abi", "./cmd/splash-cabi"),
    ):
        command = ["go", "build", "-trimpath", f"-tags={tags}", "-buildmode=c-shared", "-o", library, build_package]
        subprocess.run(command, cwd=REPO, env=env, check=True, timeout=120)
    probe = root / "warehouse-layout"
    cc = [*target.cc, "-std=c11", "-Wall", "-Wextra", "-Werror", "-I", WAREHOUSE_C_ABI]
    subprocess.run([*cc, PACKAGE / "testdata/warehouse_layout.c", "-o", probe], cwd=root, check=True, timeout=60)
    layout = root / "warehouse-layout.txt"
    layout.write_bytes(executable([probe], cwd=root))
    wrong_version = root / f"wrong-warehouse-version{target.shared_suffix}"
    source = root / "wrong-version.c"
    source.write_text('#include "splash_warehouse.h"\nuint32_t splash_warehouse_v1_abi_version(void) { return 2; }\n',
                      encoding="ascii")
    subprocess.run([*cc, *target.shared_flags, source, "-o", wrong_version], cwd=root, check=True, timeout=60)
    kotlin = compiler_options(java_home, kotlinc)
    subprocess.run(
        [*kotlin, "-module-name", "SplashWarehouse", PACKAGE / "SplashWarehouse.kt",
         PACKAGE / "WarehouseNativeCalls.kt", "-d", binding],
        cwd=root, env=env, check=True, timeout=120,
    )
    client = root / "consumer.jar"
    subprocess.run([*kotlin, f"-Xfriend-paths={binding}", "-classpath", binding, "-include-runtime",
                    PACKAGE / "testdata/WarehouseConsumer.kt", "-d", client], cwd=root, env=env, check=True, timeout=120)
    command = [java, *NATIVE_ACCESS, "-Xmx64m", "-cp", f"{client}{os.pathsep}{binding}",
               "dev.gosplash.warehouse.WarehouseConsumerKt"]
    controls = [["--layout", governed_library, layout], ["--closed", closed], ["--wrong-version", wrong_version]]
    for args in controls:
        output = executable([*command, *args], cwd=root, env=NO_PATH)
        if output:
            print(output.decode("utf-8").strip())
    executable([java, "-Dos.arch=amd64", *command[1:], "--unsupported-host", governed_library], cwd=root, env=NO_PATH)
    launcher = root / "consumer"
    launcher.write_text(f'#!/bin/sh\nexec {shlex.join(map(str, [*command, governed_library]))} "$@"\n', encoding="utf-8")
    launcher.chmod(0o700)
    return launcher


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--java-home", required=True, type=Path, help="absolute path to the pinned Temurin JDK")
    parser.add_argument("--kotlinc", required=True, type=Path, help="absolute path to the pinned Kotlin compiler")
    args = parser.parse_args(argv)
    target = TARGETS.get((platform.system(), platform.machine()))
    if target is None:
        parser.error("governed Kotlin/JVM conformance requires macOS or Linux arm64")
    try:
        with TemporaryDirectory(prefix="splash-kotlin-warehouse-") as temporary:
            root = Path(temporary).resolve()
            client = build_receiver(root, absolute_path(args.java_home), absolute_path(args.kotlinc), target)
            envelope, target_pins = stage_promotion(root)
            issued = issued_order(target_pins)
            digest = reservation_store.binding_digest(issued)
            runtime = root / "runtime"
            runtime.mkdir()
            adapter, race_adapter = [root / f"store-{mode}.py" for mode in ("single", "race")]
            for script, race in ((adapter, False), (race_adapter, True)):
                script.write_text(
                    f"import sys\nsys.path.insert(0, {str(PACKAGE)!r})\n"
                    f"from governed_conformance import reserve_fixture\nreserve_fixture(race={race!r})\n",
                    encoding="utf-8",
                )
            guard = executable(
                [client, envelope, target_pins["receiptSha256"], target_pins["artifactSha256"], digest,
                 Path(sys.executable).resolve(), adapter, root / "absent.sqlite", "guards"],
                cwd=runtime, env=NO_PATH,
            )
            print(guard.decode("utf-8").strip())
            if (root / "absent.sqlite").exists():
                raise ValueError("a denied Kotlin invocation created stock")
            verify_durable_host(root, runtime, client, envelope, issued, digest,
                                label="Kotlin/JVM", adapter=adapter, race_adapter=race_adapter)
            if any(runtime.iterdir()):
                raise ValueError("the Kotlin runtime left files in its empty working directory")
    except (AssertionError, OSError, ValueError, subprocess.SubprocessError) as error:
        parser.exit(1, f"Governed Kotlin/JVM conformance failed ({error})\n")


if __name__ == "__main__":
    main()
