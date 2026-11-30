"""Build a native ARM64 Warehouse runtime ZIP or grade its extracted receivers."""

import argparse
import platform
import re
import subprocess
import sys
from pathlib import Path
from tempfile import TemporaryDirectory
from zipfile import BadZipFile

from kotlin import conformance as jvm
from package_runtime import LINUX, MACOS, MANIFEST, REPO, RuntimeProfile, build_package, extract_package

COMMON_LIMITS = {
    "LICENSE": 16 * 1024,
    "include/splash_warehouse.h": 16 * 1024,
    "kotlin/SplashWarehouse.jar": 4 * 1024 * 1024,
    MANIFEST: 64 * 1024,
}
WAREHOUSE = RuntimeProfile(
    format="splash-warehouse-runtime-v1",
    versions={"warehouseCABI": 1, "bytecodeVersion": 1, "bytecodeProfile": 3},
    file_limits={
        MACOS: {
            **COMMON_LIMITS,
            "include/module.modulemap": 4 * 1024,
            "lib/libsplash_warehouse.a": 32 * 1024 * 1024,
            "lib/libsplash_warehouse.dylib": 24 * 1024 * 1024,
        },
        LINUX: {**COMMON_LIMITS, "lib/libsplash_warehouse.so": 24 * 1024 * 1024},
    },
    module_map=b'module SplashWarehouseABI { header "splash_warehouse.h" export * }\n',
    library_stem="libsplash_warehouse",
    header="splash_warehouse.h",
    binding="SplashWarehouse.jar",
    build_binding=jvm.build_warehouse_binding,
    tags="splash_c_abi,splash_warehouse_c_abi",
)


def extract_warehouse(archive, destination, target, expected_sha):
    if re.fullmatch(r"[0-9a-f]{40}", expected_sha) is None:
        raise ValueError("expected SHA must be a full lowercase Git commit")
    return extract_package(archive, destination, target, profile=WAREHOUSE, expected_sha=expected_sha)


def grade_warehouse(archive, java_home, kotlinc, target, expected_sha):
    with TemporaryDirectory(prefix="splash-warehouse-runtime-test-") as temporary:
        package = extract_warehouse(archive, Path(temporary).resolve() / "package", target, expected_sha)
        c_probe = [sys.executable, "-B", REPO / "cmd/splash-cabi/warehouse_conformance.py", "--package-dir", package]
        if target == LINUX:
            c_probe.append("--c-only")
        kotlin_probe = [
            sys.executable, "-B", REPO / "bindings/kotlin/governed_conformance.py", "--package-dir", package,
            "--java-home", java_home, "--kotlinc", kotlinc,
        ]
        for probe in (c_probe, kotlin_probe):
            subprocess.run(probe, cwd=REPO, check=True, timeout=600)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--java-home", required=True, type=Path, help="absolute path to the pinned Temurin JDK")
    parser.add_argument("--kotlinc", required=True, type=Path, help="absolute path to the pinned Kotlin compiler")
    actions = parser.add_subparsers(dest="action", required=True)
    for verb, help_text in (("build", "build a fresh runtime ZIP"), ("test", "grade a trusted runtime ZIP")):
        action = actions.add_parser(verb, help=help_text)
        action.add_argument("archive", type=Path)
        if verb == "test":
            action.add_argument("--expected-sha", required=True, help="independently approved full source commit")
    args = parser.parse_args()
    native_target = jvm.TARGETS.get((platform.system(), platform.machine()))
    if native_target is None:
        parser.error("Warehouse runtime packages target macOS arm64 and Linux arm64")
    target = f"{native_target.goos}-arm64"
    try:
        java_home, kotlinc = jvm.absolute_path(args.java_home), jvm.absolute_path(args.kotlinc)
        if args.action == "build":
            output = args.archive.absolute()
            if output.exists():
                raise ValueError(f"output already exists: {output}")
            build_package(output, java_home, kotlinc, native_target, target, profile=WAREHOUSE)
            print(output)
        else:
            grade_warehouse(args.archive, java_home, kotlinc, target, args.expected_sha)
    except (OSError, ValueError, BadZipFile, RuntimeError, subprocess.SubprocessError) as error:
        parser.exit(1, f"Warehouse runtime package {args.action} failed ({error})\n")


if __name__ == "__main__":
    main()
