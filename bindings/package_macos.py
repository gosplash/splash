"""Build the macOS arm64 closed runtime package or grade a fresh extraction."""

import argparse
import hashlib
import json
import os
import platform
import re
import stat
import subprocess
import sys
import tempfile
from pathlib import Path
from zipfile import BadZipFile, ZIP_DEFLATED, ZipFile, ZipInfo

from kotlin import conformance as jvm

BINDINGS = Path(__file__).resolve().parent
REPO = BINDINGS.parent
FORMAT = "splash-closed-runtime-v1"
TARGET = "darwin-arm64"
MANIFEST = "manifest.json"
MACOS_VERSION = r"[0-9]+(?:\.[0-9]+){1,2}"
MODULE_MAP = b'module CSplashVM [system] { header "splash_vm.h" export * }\n'
TOOLCHAIN_FIELDS = ("go", "clang", "xcode", "macosSDK", "swift", "javaVendor", "javaRuntime", "kotlin")
MAX_ARCHIVE_BYTES = 64 * 1024 * 1024
FILE_LIMITS = {
    "LICENSE": 16 * 1024,
    "include/module.modulemap": 4 * 1024,
    "include/splash_vm.h": 16 * 1024,
    "kotlin/SplashVM.jar": 4 * 1024 * 1024,
    "lib/libsplash_vm.a": 32 * 1024 * 1024,
    "lib/libsplash_vm.dylib": 24 * 1024 * 1024,
    "swift/SplashVM.swift": 64 * 1024,
    MANIFEST: 64 * 1024,
}
CONFORMANCE = (
    "cmd/splash-cabi/conformance.py",
    "bindings/swift/conformance.py",
    "bindings/kotlin/conformance.py",
)


def command(args, *, env=None, cwd=REPO, timeout=30):
    return subprocess.run(args, check=True, cwd=cwd, env=env, timeout=timeout, stdout=subprocess.PIPE,
                          text=True).stdout.strip()


def digests(files):
    return {name: hashlib.sha256(data).hexdigest() for name, data in files.items()}


def extract_package(path, destination):
    with path.open("rb") as file:
        if os.fstat(file.fileno()).st_size > MAX_ARCHIVE_BYTES:
            raise ValueError("archive exceeds the size limit")
        with ZipFile(file) as archive:
            members = archive.infolist()
            if len(members) != len(FILE_LIMITS) or {member.orig_filename for member in members} != FILE_LIMITS.keys():
                raise ValueError("unexpected archive inventory")
            for member in members:
                if member.create_system != 3 or not stat.S_ISREG(member.external_attr >> 16):
                    raise ValueError(f"archive member is not a regular file: {member.filename}")
                if member.file_size > FILE_LIMITS[member.filename]:
                    raise ValueError(f"file exceeds the size limit: {member.filename}")
            manifest_bytes = archive.read(MANIFEST)
            manifest = json.loads(manifest_bytes)
            if not isinstance(manifest, dict) or manifest.get("format") != FORMAT or manifest.get("target") != TARGET:
                raise ValueError("unsupported package format or target")
            versions = [manifest.get(key) for key in ("cABI", "closedBytecodeVersion", "closedBytecodeProfile")]
            if any(type(version) is not int or version != 1 for version in versions):
                raise ValueError("unsupported ABI or bytecode profile")
            source, tools = manifest.get("source"), manifest.get("toolchains")
            minimum = manifest.get("dylibMinimumMacOS")
            if (
                not isinstance(source, dict) or not isinstance(source.get("revision"), str)
                or re.fullmatch(r"[0-9a-f]{40}", source["revision"]) is None
                or type(source.get("worktreeDirty")) is not bool
                or not isinstance(tools, dict)
                or not all(isinstance(tools.get(name), str) and tools[name].strip() for name in TOOLCHAIN_FIELDS)
                or not isinstance(minimum, str) or re.fullmatch(MACOS_VERSION, minimum) is None
            ):
                raise ValueError("invalid build metadata")
            files = {member.filename: archive.read(member) for member in members if member.filename != MANIFEST}

    expected = manifest.get("files")
    if not isinstance(expected, dict) or expected.keys() != files.keys():
        raise ValueError("unexpected manifest inventory")
    for name, digest in digests(files).items():
        if expected[name] != digest:
            raise ValueError(f"package digest mismatch: {name}")
    if files["include/module.modulemap"] != MODULE_MAP:
        raise ValueError("unexpected Clang module map")

    destination.mkdir()
    for name, data in {**files, MANIFEST: manifest_bytes}.items():
        output = destination / name
        output.parent.mkdir(parents=True, exist_ok=True)
        output.write_bytes(data)
    return destination


def build_package(output, java_home, kotlinc):
    host_env = {name: os.environ[name] for name in ("PATH", "HOME", "TMPDIR", "DEVELOPER_DIR") if name in os.environ}
    host_env.update({
        "CGO_ENABLED": "1", "GOOS": "darwin", "GOARCH": "arm64",
        "GOTOOLCHAIN": "local", "GOENV": "off", "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
        "JAVA_HOME": str(java_home),
    })
    host_env["CC"] = command(["xcrun", "--sdk", "macosx", "--find", "clang"], env=host_env)
    host_env["SDKROOT"] = command(["xcrun", "--sdk", "macosx", "--show-sdk-path"], env=host_env)
    source = {"revision": command(["git", "rev-parse", "HEAD"]), "worktreeDirty": bool(command(["git", "status", "--porcelain"]))}
    with tempfile.TemporaryDirectory(prefix="splash-runtime-build-") as temporary:
        stage = Path(temporary)
        tools = jvm.verify_toolchains(java_home / "bin/java", kotlinc, stage, host_env, jvm.TARGETS["Darwin", "arm64"])
        tools.update({
            "go": command(["go", "version"], env=host_env),
            "clang": command([host_env["CC"], "--version"], env=host_env).splitlines()[0],
            "xcode": command(["xcodebuild", "-version"], env=host_env),
            "macosSDK": command(["xcrun", "--sdk", "macosx", "--show-sdk-version"], env=host_env),
            "swift": command(["xcrun", "swiftc", "--version"], env=host_env),
        })
        for mode, suffix in (("c-archive", "a"), ("c-shared", "dylib")):
            command(
                ["go", "build", "-trimpath", "-buildvcs=false", "-tags=splash_c_abi", f"-buildmode={mode}",
                 "-o", stage / f"libsplash_vm.{suffix}", "./cmd/splash-cabi"],
                env=host_env, timeout=120,
            )
        binding = stage / "SplashVM.jar"
        jvm.build_binding(binding, jvm.compiler_options(java_home, kotlinc), host_env)
        dylib = stage / "libsplash_vm.dylib"
        deployment = re.search(
            rf"(?m)^[ \t]+platform MACOS\n[ \t]+minos ({MACOS_VERSION})$",
            command(["xcrun", "vtool", "-show-build", dylib], env=host_env),
        )
        if deployment is None:
            raise ValueError("shared library has no macOS deployment version")
        files = {
            "LICENSE": (REPO / "LICENSE").read_bytes(),
            "include/module.modulemap": MODULE_MAP,
            "include/splash_vm.h": (REPO / "cmd/splash-cabi/splash_vm.h").read_bytes(),
            "kotlin/SplashVM.jar": binding.read_bytes(),
            "lib/libsplash_vm.a": (stage / "libsplash_vm.a").read_bytes(),
            "lib/libsplash_vm.dylib": dylib.read_bytes(),
            "swift/SplashVM.swift": (BINDINGS / "swift/SplashVM.swift").read_bytes(),
        }
    manifest = {
        "format": FORMAT, "target": TARGET, "cABI": 1, "closedBytecodeVersion": 1, "closedBytecodeProfile": 1,
        "source": source, "toolchains": tools, "dylibMinimumMacOS": deployment[1], "files": digests(files),
    }
    files[MANIFEST] = (json.dumps(manifest, sort_keys=True, indent=2) + "\n").encode()
    with tempfile.NamedTemporaryFile(dir=output.parent, prefix=".splash-runtime-") as pending:
        with ZipFile(pending, "w") as archive:
            for name, data in sorted(files.items()):
                if len(data) > FILE_LIMITS[name]:
                    raise ValueError(f"file exceeds the size limit: {name}")
                member = ZipInfo(name)
                member.create_system = 3
                member.external_attr = (stat.S_IFREG | 0o644) << 16
                member.compress_type = ZIP_DEFLATED
                archive.writestr(member, data)
        pending.flush()
        os.link(pending.name, output)


def grade_package(archive, compiler, java_home, kotlinc):
    with tempfile.TemporaryDirectory(prefix="splash-runtime-test-") as temporary:
        package = extract_package(archive, Path(temporary) / "package")
        for script in CONFORMANCE:
            args = [sys.executable, "-B", REPO / script, compiler, "--package-dir", package]
            if script == "bindings/kotlin/conformance.py":
                args.extend(["--java-home", java_home, "--kotlinc", kotlinc])
            subprocess.run(args, cwd=REPO, check=True, timeout=600)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--java-home", type=Path, required=True, help="absolute path to the pinned Temurin JDK")
    parser.add_argument("--kotlinc", type=Path, required=True, help="absolute path to the pinned kotlinc executable")
    actions = parser.add_subparsers(dest="action", required=True)
    build = actions.add_parser("build", help="build a new runtime ZIP archive")
    build.add_argument("archive", type=Path)
    test = actions.add_parser("test", help="check archive integrity and run all three packaged binding oracles")
    test.add_argument("archive", type=Path)
    test.add_argument("splash", type=Path, help="path to the prebuilt Splash CLI")
    args = parser.parse_args()

    try:
        if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
            raise ValueError("closed runtime packaging targets macOS arm64")
        java_home, kotlinc = jvm.absolute_path(args.java_home), jvm.absolute_path(args.kotlinc)
        if args.action == "build":
            output = args.archive.absolute()
            if output.exists():
                raise ValueError(f"output already exists: {output}")
            build_package(output, java_home, kotlinc)
            print(output)
        else:
            grade_package(args.archive, args.splash.resolve(strict=True), java_home, kotlinc)
    except (OSError, ValueError, BadZipFile, RuntimeError, subprocess.SubprocessError) as err:
        print(f"Closed runtime package {args.action} failed ({err})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
