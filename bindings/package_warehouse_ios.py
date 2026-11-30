"""Build an ARM64 Warehouse XCFramework ZIP or grade a fresh extraction."""

import argparse
import json
import os
from pathlib import Path
import platform
import plistlib
import re
import subprocess
import sys
from tempfile import TemporaryDirectory
from uuid import UUID
from xml.parsers.expat import ExpatError
from zipfile import BadZipFile

from package_runtime import (
    MANIFEST, REPO, VERSION, command, digests, extract_files, open_package, read_member, validate_digests, write_archive,
)
from swift.ios_simulator_conformance import build_runtime_archive, read_bounded

FORMAT = "splash-warehouse-ios-xcframework-v1"
TARGET = "ios-arm64"
VERSIONS = {"warehouseCABI": 1, "bytecodeVersion": 1, "bytecodeProfile": 3}
MINIMUM_IOS = "15.0"
TOOLCHAINS = ("go", "xcode", "iphoneosSDK", "iphonesimulatorSDK")
FRAMEWORK = "SplashWarehouse.xcframework"
SLICES = {"iphoneos": "ios-arm64", "iphonesimulator": "ios-arm64-simulator"}
INFO_PLIST = f"{FRAMEWORK}/Info.plist"
LIBRARY = "libsplash_warehouse.a"
HEADER = "splash_warehouse.h"
MODULE_MAP = b'module SplashWarehouseABI { header "splash_warehouse.h" export * }\n'
TAGS = "splash_c_abi,splash_warehouse_c_abi"
FILE_LIMITS = {
    "LICENSE": 16 * 1024,
    MANIFEST: 64 * 1024,
    INFO_PLIST: 16 * 1024,
}
for identifier in SLICES.values():
    prefix = f"{FRAMEWORK}/{identifier}"
    FILE_LIMITS.update({
        f"{prefix}/{LIBRARY}": 32 * 1024 * 1024,
        f"{prefix}/Headers/{HEADER}": 16 * 1024,
        f"{prefix}/Headers/module.modulemap": 4 * 1024,
    })


class UniqueKeys(dict):
    def __init__(self, pairs=()):
        super().__init__()
        for key, value in pairs:
            self[key] = value

    def __setitem__(self, key, value):
        if key in self:
            raise ValueError(f"duplicate package metadata key: {key}")
        super().__setitem__(key, value)


def validate_revision(revision):
    if not isinstance(revision, str) or re.fullmatch(r"[0-9a-f]{40}", revision) is None:
        raise ValueError("expected SHA must be a full lowercase Git commit")


def approved_source(revision):
    validate_revision(revision)
    return {"revision": revision, "worktreeDirty": False}


def verify_manifest(manifest, expected):
    if not isinstance(manifest, dict) or set(manifest) != {
        "format", "target", *VERSIONS, "minimumIOS", "source", "toolchains", "files",
    }:
        raise ValueError("unexpected governed iOS manifest fields")
    if manifest["format"] != FORMAT or manifest["target"] != TARGET:
        raise ValueError("unsupported package format or target")
    if any(type(manifest[key]) is not int or manifest[key] != version for key, version in VERSIONS.items()):
        raise ValueError("unsupported Warehouse ABI or bytecode profile")
    if manifest["minimumIOS"] != MINIMUM_IOS:
        raise ValueError("unexpected minimum iOS version")
    source = manifest["source"]
    if source != expected or type(source["worktreeDirty"]) is not bool:
        raise ValueError("package does not match the clean approved source")
    tools = manifest["toolchains"]
    if (not isinstance(tools, dict) or set(tools) != set(TOOLCHAINS)
            or any(not isinstance(tools[key], str) or not tools[key].strip() for key in TOOLCHAINS)
            or any(re.fullmatch(VERSION, tools[f"{sdk}SDK"]) is None for sdk in SLICES)):
        raise ValueError("invalid governed iOS toolchain metadata")


def verify_framework(files):
    try:
        info = plistlib.loads(files[INFO_PLIST], dict_type=UniqueKeys)
    except (ExpatError, ValueError) as error:
        raise ValueError("invalid XCFramework Info.plist") from error
    if (not isinstance(info, dict)
            or set(info) != {"CFBundlePackageType", "XCFrameworkFormatVersion", "AvailableLibraries"}
            or info["CFBundlePackageType"] != "XFWK" or info["XCFrameworkFormatVersion"] != "1.0"):
        raise ValueError("unexpected XCFramework metadata")
    common = {
        "BinaryPath": LIBRARY,
        "HeadersPath": "Headers",
        "LibraryPath": LIBRARY,
        "SupportedArchitectures": ["arm64"],
        "SupportedPlatform": "ios",
    }
    expected = (
        {**common, "LibraryIdentifier": SLICES["iphoneos"]},
        {**common, "LibraryIdentifier": SLICES["iphonesimulator"], "SupportedPlatformVariant": "simulator"},
    )
    libraries = info["AvailableLibraries"]
    if not isinstance(libraries, list) or len(libraries) != len(expected) or any(
        entry not in libraries for entry in expected
    ):
        raise ValueError("unexpected XCFramework slices")
    header = (REPO / "cmd/splash-cabi" / HEADER).read_bytes()
    for identifier in SLICES.values():
        directory = f"{FRAMEWORK}/{identifier}"
        if not files[f"{directory}/{LIBRARY}"].startswith(b"!<arch>\n"):
            raise ValueError(f"expected a static archive in {identifier}")
        if files[f"{directory}/Headers/{HEADER}"] != header:
            raise ValueError(f"unexpected Warehouse header in {identifier}")
        if files[f"{directory}/Headers/module.modulemap"] != MODULE_MAP:
            raise ValueError(f"unexpected Clang module map in {identifier}")


def extract_warehouse_ios(archive, destination, expected_sha):
    expected = approved_source(expected_sha)
    with open_package(archive, FILE_LIMITS) as package:
        manifest_bytes = read_member(package, package.getinfo(MANIFEST))
        manifest = json.loads(manifest_bytes, object_pairs_hook=UniqueKeys)
        verify_manifest(manifest, expected)
        files = {
            name: read_member(package, package.getinfo(name))
            for name in FILE_LIMITS if name != MANIFEST
        }
    validate_digests(manifest, files)
    verify_framework(files)
    extract_files(destination, {**files, MANIFEST: manifest_bytes})
    return destination


def clean_source():
    if command(["git", "status", "--porcelain", "--untracked-files=all"]):
        raise ValueError("build requires a clean source checkout")
    return approved_source(command(["git", "rev-parse", "HEAD"]))


def read_framework(stage):
    root = stage / FRAMEWORK
    expected = {stage / name for name in FILE_LIMITS if name.startswith(f"{FRAMEWORK}/")}
    directories = {path.parent for path in expected} | {root / identifier for identifier in SLICES.values()}
    nodes = set(root.rglob("*"))
    if (nodes != (expected | (directories - {root}))
            or any(path.is_symlink() for path in nodes)
            or any(not path.is_file() for path in expected)):
        raise ValueError("unexpected xcodebuild XCFramework inventory")
    files = {path.relative_to(stage).as_posix(): path for path in expected}
    return {name: read_bounded(path, FILE_LIMITS[name]) for name, path in files.items()}


def build_warehouse_ios(output):
    if output.exists():
        raise ValueError(f"output already exists: {output}")
    source = clean_source()
    env = {**os.environ, "GOTOOLCHAIN": "local", "GOENV": "off", "GOFLAGS": "", "GOWORK": "off"}
    tools = {
        "go": command(["go", "version"], env=env),
        "xcode": command(["xcodebuild", "-version"]),
        **{f"{sdk}SDK": command(["xcrun", "--sdk", sdk, "--show-sdk-version"]) for sdk in SLICES},
    }
    with TemporaryDirectory(prefix="splash-warehouse-xcframework-") as temporary:
        stage = Path(temporary).resolve()
        headers = stage / "Headers"
        headers.mkdir()
        (headers / HEADER).write_bytes((REPO / "cmd/splash-cabi" / HEADER).read_bytes())
        (headers / "module.modulemap").write_bytes(MODULE_MAP)
        arguments = ["xcodebuild", "-create-xcframework"]
        for sdk in SLICES:
            directory = stage / sdk
            directory.mkdir()
            library = directory / LIBRARY
            build_runtime_archive(directory, library, sdk, TAGS, build_cache=directory / "go-cache")
            arguments.extend(["-library", library, "-headers", headers])
        command([*arguments, "-output", stage / FRAMEWORK], cwd=stage, timeout=120)
        files = {"LICENSE": (REPO / "LICENSE").read_bytes(), **read_framework(stage)}
        verify_framework(files)
    if clean_source() != source:
        raise ValueError("source revision changed during the build")
    manifest = {
        "format": FORMAT, "target": TARGET, **VERSIONS, "minimumIOS": MINIMUM_IOS,
        "source": source, "toolchains": tools, "files": digests(files),
    }
    verify_manifest(manifest, source)
    files[MANIFEST] = (json.dumps(manifest, indent=2, sort_keys=True) + "\n").encode("utf-8")
    write_archive(output, files, FILE_LIMITS)


def grade_warehouse_ios(archive, expected_sha, device):
    with TemporaryDirectory(prefix="splash-warehouse-xcframework-test-") as temporary:
        root = extract_warehouse_ios(archive, Path(temporary).resolve() / "package", expected_sha)
        subprocess.run(
            [sys.executable, "-B", REPO / "bindings/swift/ios_governed_conformance.py", "--xcframework",
             root / FRAMEWORK, "--device", str(device)],
            # Allow both Swift receiver builds plus the simulator replay.
            cwd=REPO, check=True, timeout=900,
        )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    build = actions.add_parser("build", help="build a new Warehouse XCFramework ZIP")
    build.add_argument("archive", type=Path)
    test = actions.add_parser("test", help="verify and grade a fresh XCFramework extraction")
    test.add_argument("archive", type=Path)
    test.add_argument("--expected-sha", required=True, help="independently approved full source commit")
    test.add_argument("--device", required=True, type=UUID, help="UUID of an already booted iOS simulator")
    args = parser.parse_args()
    try:
        if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
            raise ValueError("Warehouse iOS packages require a macOS arm64 host")
        if args.action == "build":
            output = args.archive.absolute()
            build_warehouse_ios(output)
            print(output)
        else:
            grade_warehouse_ios(args.archive, args.expected_sha, args.device)
    except (AssertionError, OSError, ValueError, BadZipFile, RuntimeError, subprocess.SubprocessError) as error:
        parser.exit(1, f"Warehouse iOS package {args.action} failed ({error})\n")


if __name__ == "__main__":
    main()
