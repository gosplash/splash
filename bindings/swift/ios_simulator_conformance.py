"""Grade the closed Swift VM on an already booted iOS arm64 simulator."""

import argparse
import base64
import hashlib
import importlib.util
import json
import os
import platform
import plistlib
import signal
import subprocess
import sys
import tempfile
import time
import uuid
from pathlib import Path

PACKAGE = Path(__file__).resolve().parent
REPO = PACKAGE.parents[1]
sys.path.insert(0, str(REPO / "examples/warehouse-vm2"))

import embedding_oracle as oracle

PROBE_TARGETS = {
    "iphonesimulator": ("arm64-apple-ios15.0-simulator", "iPhoneSimulator", "iOS simulator"),
    "iphoneos": ("arm64-apple-ios15.0", "iPhoneOS", "iPhoneOS probe"),
}
RESULT_LIMIT = 1024 * 1024
BUNDLE_PREFIX = "dev.gosplash.local.simconformance."


def host_command(argv, cwd, *, env=None, timeout=30):
    label = " ".join(map(str, argv[:3]))
    return oracle.successful(oracle.execute(argv, cwd, env=env or os.environ, timeout=timeout), label)


def booted_ios(device):
    devices = json.loads(host_command(["xcrun", "simctl", "list", "devices", "booted", "-j"], REPO))["devices"]
    for runtime, entries in devices.items():
        if runtime.startswith("com.apple.CoreSimulator.SimRuntime.iOS-"):
            for entry in entries:
                if entry["udid"] == device and entry["state"] == "Booted" and entry["isAvailable"]:
                    return entry["name"], runtime.removeprefix("com.apple.CoreSimulator.SimRuntime.")
    raise ValueError("requested device must be an available, already booted iOS simulator")


def build_runtime_archive(stage, library, sdk_name, tags, *, build_package="./cmd/splash-cabi", build_cache=None):
    target, _, _ = PROBE_TARGETS[sdk_name]
    sdk = host_command(["xcrun", "--sdk", sdk_name, "--show-sdk-path"], stage).decode().strip()
    cc = stage / "clang-ios"
    cc.write_text(
        '#!/bin/sh\n'
        f'exec /usr/bin/xcrun --sdk {sdk_name} clang -target {target} '
        '-isysroot "$SPLASH_IOS_SDK" "$@"\n',
        encoding="utf-8",
    )
    cc.chmod(0o700)
    env = {
        **os.environ, "CGO_ENABLED": "1", "GOOS": "ios", "GOARCH": "arm64", "CC": str(cc),
        "SPLASH_IOS_SDK": sdk, "GOTOOLCHAIN": "local", "GOENV": "off", "GOFLAGS": "",
        "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    }
    if build_cache is not None:
        env["GOCACHE"] = str(build_cache)
    host_command(
        ["go", "build", f"-tags={tags}", "-buildmode=c-archive", "-o", library, build_package],
        REPO, env=env, timeout=120,
    )
    return [
        "xcrun", "--sdk", sdk_name, "swiftc", "-sdk", sdk, "-target", target,
        "-swift-version", "6", "-warnings-as-errors", "-parse-as-library",
    ]


def write_probe_info(app, bundle, sdk_name, executable, name):
    _, platform_name, _ = PROBE_TARGETS[sdk_name]
    info = {
        "CFBundleIdentifier": bundle, "CFBundleExecutable": executable, "CFBundleName": name,
        "CFBundleDisplayName": name, "CFBundlePackageType": "APPL", "CFBundleVersion": "1",
        "CFBundleShortVersionString": "1.0", "CFBundleSupportedPlatforms": [platform_name],
        "DTPlatformName": sdk_name, "MinimumOSVersion": "15.0", "UIDeviceFamily": [1, 2],
        "UIApplicationSceneManifest": {"UIApplicationSupportsMultipleScenes": False}, "UILaunchScreen": {},
    }
    (app / "Info.plist").write_bytes(plistlib.dumps(info))


def build_app(stage, app, bundle, *, sdk_name="iphonesimulator"):
    module = stage / "module"
    module.mkdir()
    header = REPO / "cmd/splash-cabi/splash_vm.h"
    (module / "module.modulemap").write_text(
        f"module CSplashVM [system] {{ header {json.dumps(str(header), ensure_ascii=False)} export * }}\n",
        encoding="utf-8",
    )
    library = stage / "libsplash_vm.a"
    swift = [*build_runtime_archive(stage, library, sdk_name, "splash_c_abi"), "-I", module]
    binding = stage / "SplashVM.o"
    host_command(
        [*swift, "-emit-module", "-emit-module-path", stage / "SplashVM.swiftmodule", "-emit-object",
         "-module-name", "SplashVM", PACKAGE / "SplashVM.swift", "-o", binding],
        stage, timeout=120,
    )
    host_command(
        [*swift, "-I", stage, PACKAGE / "testdata/ios_simulator.swift", binding, library, "-o", app / "VMProbe"],
        stage, timeout=120,
    )
    write_probe_info(app, bundle, sdk_name, "VMProbe", "Splash VM Probe")


def invoice_grader():
    spec = importlib.util.spec_from_file_location("reference_invoice_grader", oracle.INVOICE / "grade.py")
    grader = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(grader)
    return grader, grader.read_cases(oracle.INVOICE / "oracle/cases.json")


def stage_fixtures(compiler, app, stage, grader, invoice_cases):
    cases, expected = [], {}

    def add(name, file, output, *, status=0, code=None, detail=None, **limits):
        cases.append({"name": name, "file": file, **limits})
        expected[name] = (output, status, code, detail)

    entry = oracle.ROOT / "main.splash"
    artifact = app / "warehouse.spb"
    limits = {"instructions": oracle.warehouse.INSTRUCTIONS, "aggregateSlots": oracle.warehouse.AGGREGATE_SLOTS,
              "outputBytes": oracle.OUTPUT_BYTES}
    flags = ["--max-instructions", str(limits["instructions"]), "--max-aggregate-slots", str(limits["aggregateSlots"])]
    oracle.build_closed(compiler, entry, artifact, stage)
    warehouse = oracle.successful(oracle.execute([compiler, "run", entry, "--backend", "vm", *flags], stage), "Warehouse source")
    portable = oracle.successful(oracle.execute([compiler, "run", artifact, "--backend", "vm", *flags], stage), "Warehouse portable")
    if warehouse != portable or len(warehouse) != oracle.OUTPUT_BYTES:
        raise ValueError("Warehouse source and portable output differ at the expected limits")
    add("warehouse", artifact.name, warehouse, **limits)
    for key, code, output in (
        ("instructions", "SPLASH_VM_INSTRUCTION_LIMIT", warehouse),
        ("aggregateSlots", "SPLASH_VM_AGGREGATE_SLOT_LIMIT", warehouse.removesuffix(b"end\n")),
        ("outputBytes", "SPLASH_VM_OUTPUT_LIMIT", warehouse.removesuffix(b"end\n")),
    ):
        add(f"warehouse-{key}", artifact.name, output, status=8, code=code, **{**limits, key: limits[key] - 1})
    add("warehouse-canceled", artifact.name, b"", status=7, detail="context canceled", preCanceled=True, **limits)

    governed = app / "governed.spb"
    emission = oracle.successful(oracle.execute([
        compiler, "emit-governed-vm", REPO / "testdata/governed/commit.splash",
    ], stage), "governed fixture build")
    governed.write_bytes(base64.b64decode(json.loads(emission)["artifact"]["bytes"], validate=True))
    add("governed-unsupported", governed.name, b"", status=2, detail="unsupported closed bytecode profile")

    for name, source in (
        ("reference", "oracle/testdata/splash/invoice.splash"),
        ("edited", "oracle/testdata/edited/splash/invoice.splash"),
        ("rounding", "task/testdata/splash/invoice.splash"),
    ):
        with tempfile.TemporaryDirectory(dir=stage) as temp:
            work = Path(temp)
            _, command = grader.stage_candidate("splash-vm", oracle.INVOICE / source, invoice_cases, compiler, work)
            artifact = app / f"invoice-{name}.spb"
            oracle.build_closed(compiler, grader.SPLASH_DRIVER, artifact, work)
            reference = oracle.successful(oracle.execute(command, work), f"invoice {name} source")
            portable = oracle.successful(oracle.execute([compiler, "run", artifact, "--backend", "vm"], stage),
                                         f"invoice {name} portable")
            if portable != reference:
                raise ValueError(f"invoice {name} source and portable output differ")
            add(f"invoice-{name}", artifact.name, reference)
    (app / "cases.json").write_text(json.dumps(cases), encoding="utf-8")
    return expected


def read_bounded(path, limit):
    with path.open("rb") as stream:
        data = stream.read(limit + 1)
    if len(data) > limit:
        raise ValueError(f"{path.name} exceeds the evidence size limit")
    return data


def simulator_probe(device, app, bundle, stage):
    env = {key: value for key, value in os.environ.items() if not key.startswith("SIMCTL_CHILD_")}

    def simctl(operation, value, *arguments):
        return host_command(["xcrun", "simctl", operation, device, value, *arguments], stage, env=env)

    try:
        simctl("install", app)
        simctl("launch", bundle)
        directory = Path(simctl("get_app_container", bundle, "data").decode().strip()) / "Documents"
        result, failure = directory / "result.json", directory / "failure.txt"
        deadline = time.monotonic() + 30
        while time.monotonic() < deadline:
            if failure.is_file():
                raise ValueError(f"simulator probe failed ({read_bounded(failure, 4096).decode(errors='replace')})")
            if result.is_file():
                return read_bounded(result, RESULT_LIMIT)
            time.sleep(0.1)
        raise ValueError("simulator probe did not publish a result within 30 seconds")
    finally:
        # Attempt removal even if install timed out after submitting to CoreSimulator.
        try:
            simctl("uninstall", bundle)
        except (OSError, ValueError, subprocess.TimeoutExpired) as cleanup:
            prior = cleanup.__context__
            prefix = f"{prior}. " if prior is not None else ""
            raise ValueError(f"{prefix}could not uninstall temporary app {bundle} from {device} ({cleanup})") from cleanup
        print(f"Removed temporary simulator app {bundle}")


def verify_result(raw, expected, grader, invoice_cases, *, sdk_name="iphonesimulator", run_id=None):
    _, _, label = PROBE_TARGETS[sdk_name]
    rows = json.loads(raw)
    if not isinstance(rows, list) or len(rows) != len(expected):
        raise ValueError(f"incorrect {label} evidence count")
    outputs = {}
    for row in rows:
        if not isinstance(row, dict) or row.get("target") != sdk_name:
            raise ValueError(f"evidence target does not match {label}")
        if run_id is not None and row.get("runID") != run_id:
            raise ValueError(f"evidence run ID does not match the current {label} launch")
        name = row["name"]
        if name not in expected or name in outputs:
            raise ValueError(f"unexpected or repeated {label} evidence name")
        reference, status, code, detail = expected[name]
        output = base64.b64decode(row["output"], validate=True)
        if type(row["status"]) is not int or (row["status"], row.get("code"), output) != (status, code, reference):
            raise ValueError(f"{label} {name} returned incorrect output or typed status")
        if detail and detail not in row.get("detail", ""):
            raise ValueError(f"{label} {name} returned the wrong diagnostic")
        outputs[name] = output

    warehouse = outputs["warehouse"]
    fixture = json.loads((oracle.ROOT / "fixture.json").read_text())
    want = json.loads((oracle.ROOT / "expected.json").read_text())
    oracle.warehouse.validate_fixture(fixture)
    report = oracle.warehouse.decode_report(warehouse)
    oracle.warehouse.check_conservation(fixture, report)
    if report != want:
        raise ValueError(f"{label} Warehouse differs from the literal order expectations")
    print(f"{label} passed all {len(report['orders'])} Warehouse orders, exact limits, and cancellation")
    print(f"{label} refused the governed artifact in the closed runtime")
    print(f"Warehouse SHA-256 {hashlib.sha256(warehouse).hexdigest()} ({len(warehouse)} bytes)")
    for name in ("reference", "edited", "rounding"):
        mismatch = grader.output_mismatch(outputs[f"invoice-{name}"].decode("ascii").splitlines(), invoice_cases)
        if name == "rounding":
            if not mismatch or not mismatch.startswith("half-cent rounds up:"):
                raise ValueError("invoice rounding control did not fail independent grading")
        elif mismatch is not None:
            raise ValueError(f"{label} invoice {name} differs from the independent oracle ({mismatch})")
        status = "rejected as expected" if name == "rounding" else "passed"
        print(f"{label} invoice {name} {status} ({len(invoice_cases)} public cases)")


def interrupt(*_):
    raise KeyboardInterrupt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("splash", type=Path, help="prebuilt native Splash CLI")
    parser.add_argument("--device", type=uuid.UUID, required=True, help="UUID of an already booted iOS simulator")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, interrupt)
    try:
        if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
            raise ValueError("simulator conformance requires a macOS arm64 host")
        device = str(args.device).upper()
        name, runtime = booted_ios(device)
        compiler = args.splash.resolve(strict=True)
        grader, invoice_cases = invoice_grader()
        with tempfile.TemporaryDirectory(prefix="splash-ios-simulator-") as temporary:
            stage = Path(temporary)
            bundle = BUNDLE_PREFIX + uuid.uuid4().hex
            app = stage / "VMProbe.app"
            app.mkdir()
            build_app(stage, app, bundle)
            expected = stage_fixtures(compiler, app, stage, grader, invoice_cases)
            host_command(["/usr/bin/codesign", "--sign", "-", app], stage)
            print(f"Running {bundle} on {name} ({runtime}, {device})", flush=True)
            raw = simulator_probe(device, app, bundle, stage)
            verify_result(raw, expected, grader, invoice_cases)
    except KeyboardInterrupt:
        print("iOS simulator conformance interrupted", file=sys.stderr)
        return 130
    except (OSError, ValueError, TypeError, KeyError, subprocess.TimeoutExpired) as err:
        print(f"iOS simulator conformance failed ({err})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
