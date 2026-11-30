"""Build a native arm64 closed runtime package or grade a fresh extraction."""

import argparse
from contextlib import contextmanager
from dataclasses import dataclass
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
from typing import Callable
from zipfile import BadZipFile, ZIP_DEFLATED, ZIP_STORED, ZipFile, ZipInfo

from kotlin import conformance as jvm

BINDINGS = Path(__file__).resolve().parent
REPO = BINDINGS.parent
FORMAT = "splash-closed-runtime-v1"
MACOS = "darwin-arm64"
LINUX = "linux-arm64"
MANIFEST = "manifest.json"
VERSION = r"[0-9]+(?:\.[0-9]+){1,2}"
MODULE_MAP = b'module CSplashVM [system] { header "splash_vm.h" export * }\n'
COMMON_TOOLCHAIN_FIELDS = ("go", "javaVendor", "javaRuntime", "kotlin")
TOOLCHAIN_FIELDS = {
    MACOS: COMMON_TOOLCHAIN_FIELDS + ("clang", "xcode", "macosSDK", "swift"),
    LINUX: COMMON_TOOLCHAIN_FIELDS + ("cc", "libc"),
}
LIBRARY_COMPATIBILITY = {MACOS: "dylibMinimumMacOS", LINUX: "soRequiredGLIBC"}
MAX_ARCHIVE_BYTES = 64 * 1024 * 1024
COMMON_FILE_LIMITS = {
    "LICENSE": 16 * 1024,
    "include/splash_vm.h": 16 * 1024,
    "kotlin/SplashVM.jar": 4 * 1024 * 1024,
    MANIFEST: 64 * 1024,
}
FILE_LIMITS = {
    MACOS: {
        **COMMON_FILE_LIMITS,
        "include/module.modulemap": 4 * 1024,
        "lib/libsplash_vm.a": 32 * 1024 * 1024,
        "lib/libsplash_vm.dylib": 24 * 1024 * 1024,
        "swift/SplashVM.swift": 64 * 1024,
    },
    LINUX: {**COMMON_FILE_LIMITS, "lib/libsplash_vm.so": 24 * 1024 * 1024},
}


@dataclass(frozen=True)
class RuntimeProfile:
    format: str
    versions: dict
    file_limits: dict
    module_map: bytes
    library_stem: str
    header: str
    binding: str
    build_binding: Callable
    tags: str


CLOSED = RuntimeProfile(
    format=FORMAT,
    versions={"cABI": 1, "closedBytecodeVersion": 1, "closedBytecodeProfile": 1},
    file_limits=FILE_LIMITS,
    module_map=MODULE_MAP,
    library_stem="libsplash_vm",
    header="splash_vm.h",
    binding="SplashVM.jar",
    build_binding=jvm.build_binding,
    tags="splash_c_abi",
)


def command(args, *, env=None, cwd=REPO, timeout=30):
    return subprocess.run(args, check=True, cwd=cwd, env=env, timeout=timeout, stdout=subprocess.PIPE,
                          text=True).stdout.strip()


def digests(files):
    return {name: hashlib.sha256(data).hexdigest() for name, data in files.items()}


def read_member(archive, member):
    with archive.open(member) as source:
        data = source.read(member.file_size + 1)
    if len(data) != member.file_size:
        raise ValueError(f"archive member size mismatch: {member.filename}")
    return data


@contextmanager
def open_package(path, limits):
    with path.open("rb") as file:
        if os.fstat(file.fileno()).st_size > MAX_ARCHIVE_BYTES:
            raise ValueError("archive exceeds the size limit")
        with ZipFile(file) as archive:
            members = archive.infolist()
            if len(members) != len(limits) or {member.orig_filename for member in members} != limits.keys():
                raise ValueError("unexpected archive inventory")
            for member in members:
                if member.create_system != 3 or not stat.S_ISREG(member.external_attr >> 16):
                    raise ValueError(f"archive member is not a regular file: {member.filename}")
                if member.file_size > limits[member.filename]:
                    raise ValueError(f"file exceeds the size limit: {member.filename}")
                if member.compress_type not in (ZIP_STORED, ZIP_DEFLATED):
                    raise ValueError(f"unsupported compression for archive member: {member.filename}")
            yield archive


def validate_digests(manifest, files):
    expected = manifest.get("files")
    if not isinstance(expected, dict) or expected.keys() != files.keys():
        raise ValueError("unexpected manifest inventory")
    for name, digest in digests(files).items():
        if expected[name] != digest:
            raise ValueError(f"package digest mismatch: {name}")


def extract_files(destination, files):
    destination.mkdir()
    for name, data in files.items():
        output = destination / name
        output.parent.mkdir(parents=True, exist_ok=True)
        output.write_bytes(data)
    return destination


def write_archive(output, files, limits):
    if files.keys() != limits.keys():
        raise ValueError("unexpected archive inventory")
    with tempfile.NamedTemporaryFile(dir=output.parent, prefix=".splash-runtime-") as pending:
        with ZipFile(pending, "w") as archive:
            for name, data in sorted(files.items()):
                if len(data) > limits[name]:
                    raise ValueError(f"file exceeds the size limit: {name}")
                member = ZipInfo(name)
                member.create_system = 3
                member.external_attr = (stat.S_IFREG | 0o644) << 16
                member.compress_type = ZIP_DEFLATED
                archive.writestr(member, data)
        pending.flush()
        os.link(pending.name, output)


def extract_package(path, destination, target=MACOS, *, profile=CLOSED, expected_sha=None):
    with open_package(path, profile.file_limits[target]) as archive:
        manifest_bytes = read_member(archive, archive.getinfo(MANIFEST))
        manifest = json.loads(manifest_bytes)
        if not isinstance(manifest, dict) or manifest.get("format") != profile.format or manifest.get("target") != target:
            raise ValueError("unsupported package format or target")
        if any(type(manifest.get(key)) is not int or manifest[key] != expected
               for key, expected in profile.versions.items()):
            raise ValueError("unsupported ABI or bytecode profile")
        source, tools = manifest.get("source"), manifest.get("toolchains")
        minimum = manifest.get(LIBRARY_COMPATIBILITY[target])
        if (
            not isinstance(source, dict) or not isinstance(source.get("revision"), str)
            or re.fullmatch(r"[0-9a-f]{40}", source["revision"]) is None
            or type(source.get("worktreeDirty")) is not bool
            or not isinstance(tools, dict)
            or not all(isinstance(tools.get(name), str) and tools[name].strip() for name in TOOLCHAIN_FIELDS[target])
            or not isinstance(minimum, str) or re.fullmatch(VERSION, minimum) is None
        ):
            raise ValueError("invalid build metadata")
        if expected_sha is not None and source != {"revision": expected_sha, "worktreeDirty": False}:
            raise ValueError("package does not match the clean approved source")
        files = {member.filename: read_member(archive, member) for member in archive.infolist() if member.filename != MANIFEST}

    validate_digests(manifest, files)
    if target == MACOS and files["include/module.modulemap"] != profile.module_map:
        raise ValueError("unexpected Clang module map")
    return extract_files(destination, {**files, MANIFEST: manifest_bytes})


def minimum_macos(library, env):
    deployment = re.search(
        rf"(?m)^[ \t]+platform MACOS\n[ \t]+minos ({VERSION})$",
        command(["xcrun", "vtool", "-show-build", library], env=env),
    )
    if deployment is None:
        raise ValueError("shared library has no macOS deployment version")
    return deployment[1]


def required_glibc(library, env):
    versions = command(["readelf", "--version-info", "--wide", library], env=env)
    required = re.findall(rf"Name: GLIBC_({VERSION})\s", versions.partition("Version needs section")[2])
    if not required:
        raise ValueError("shared library has no numeric GLIBC version requirement")
    return max(required, key=lambda value: tuple(map(int, value.split("."))))


def build_package(output, java_home, kotlinc, native_target, target, *, profile=CLOSED):
    host_env = {name: os.environ[name] for name in ("PATH", "HOME", "TMPDIR", "DEVELOPER_DIR") if name in os.environ}
    host_env.update({
        "CGO_ENABLED": "1", "GOOS": native_target.goos, "GOARCH": "arm64", "LC_ALL": "C",
        "GOTOOLCHAIN": "local", "GOENV": "off", "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
        "JAVA_HOME": str(java_home),
    })
    if target == MACOS:
        host_env["CC"] = command(["xcrun", "--sdk", "macosx", "--find", "clang"], env=host_env)
        host_env["SDKROOT"] = command(["xcrun", "--sdk", "macosx", "--show-sdk-path"], env=host_env)
    else:
        host_env["CC"] = "cc"
    source = {"revision": command(["git", "rev-parse", "HEAD"]), "worktreeDirty": bool(command(["git", "status", "--porcelain"]))}
    with tempfile.TemporaryDirectory(prefix="splash-runtime-build-") as temporary:
        stage = Path(temporary)
        tools = jvm.verify_toolchains(java_home / "bin/java", kotlinc, stage, host_env, native_target)
        tools["go"] = command(["go", "version"], env=host_env)
        cc_version = command([host_env["CC"], "--version"], env=host_env).splitlines()[0]
        shared = stage / f"{profile.library_stem}{native_target.shared_suffix}"
        libraries = [("c-shared", shared)]
        if target == MACOS:
            tools.update({
                "clang": cc_version,
                "xcode": command(["xcodebuild", "-version"], env=host_env),
                "macosSDK": command(["xcrun", "--sdk", "macosx", "--show-sdk-version"], env=host_env),
                "swift": command(["xcrun", "swiftc", "--version"], env=host_env),
            })
            libraries.insert(0, ("c-archive", stage / f"{profile.library_stem}.a"))
        else:
            tools.update({"cc": cc_version, "libc": command(["getconf", "GNU_LIBC_VERSION"], env=host_env)})
        for mode, library in libraries:
            command(
                ["go", "build", "-trimpath", "-buildvcs=false", f"-tags={profile.tags}", f"-buildmode={mode}",
                 "-o", library, "./cmd/splash-cabi"],
                env=host_env, timeout=120,
            )
        binding = stage / profile.binding
        profile.build_binding(binding, jvm.compiler_options(java_home, kotlinc), host_env)
        compatibility = minimum_macos(shared, host_env) if target == MACOS else required_glibc(shared, host_env)
        files = {
            "LICENSE": (REPO / "LICENSE").read_bytes(),
            f"include/{profile.header}": (REPO / "cmd/splash-cabi" / profile.header).read_bytes(),
            f"kotlin/{profile.binding}": binding.read_bytes(),
            **{f"lib/{library.name}": library.read_bytes() for _, library in libraries},
        }
        if target == MACOS:
            files["include/module.modulemap"] = profile.module_map
        if "swift/SplashVM.swift" in profile.file_limits[target]:
            files["swift/SplashVM.swift"] = (BINDINGS / "swift/SplashVM.swift").read_bytes()
    manifest = {
        "format": profile.format, "target": target, **profile.versions,
        "source": source, "toolchains": tools, LIBRARY_COMPATIBILITY[target]: compatibility, "files": digests(files),
    }
    files[MANIFEST] = (json.dumps(manifest, sort_keys=True, indent=2) + "\n").encode()
    write_archive(output, files, profile.file_limits[target])


def grade_package(archive, compiler, java_home, kotlinc, target):
    with tempfile.TemporaryDirectory(prefix="splash-runtime-test-") as temporary:
        package = extract_package(archive, Path(temporary) / "package", target)
        scripts = ["cmd/splash-cabi/conformance.py"]
        if target == MACOS:
            scripts.append("bindings/swift/conformance.py")
        scripts.append("bindings/kotlin/conformance.py")
        for script in scripts:
            args = [sys.executable, "-B", REPO / script, compiler, "--package-dir", package]
            if script == "bindings/kotlin/conformance.py":
                args.extend(["--java-home", java_home, "--kotlinc", kotlinc])
            subprocess.run(args, cwd=REPO, check=True, timeout=600)


def main(required_target=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--java-home", type=Path, required=True, help="absolute path to the pinned Temurin JDK")
    parser.add_argument("--kotlinc", type=Path, required=True, help="absolute path to the pinned kotlinc executable")
    actions = parser.add_subparsers(dest="action", required=True)
    build = actions.add_parser("build", help="build a new runtime ZIP archive")
    build.add_argument("archive", type=Path)
    test = actions.add_parser("test", help="check archive integrity and run the packaged receiver oracles")
    test.add_argument("archive", type=Path)
    test.add_argument("splash", type=Path, help="path to the prebuilt Splash CLI")
    args = parser.parse_args()

    try:
        native_target = jvm.TARGETS.get((platform.system(), platform.machine()))
        if native_target is None:
            raise ValueError("closed runtime packaging targets macOS arm64 and Linux arm64")
        target = f"{native_target.goos}-arm64"
        if required_target is not None and target != required_target:
            raise ValueError("closed runtime packaging targets macOS arm64")
        java_home, kotlinc = jvm.absolute_path(args.java_home), jvm.absolute_path(args.kotlinc)
        if args.action == "build":
            output = args.archive.absolute()
            if output.exists():
                raise ValueError(f"output already exists: {output}")
            build_package(output, java_home, kotlinc, native_target, target)
            print(output)
        else:
            grade_package(args.archive, args.splash.resolve(strict=True), java_home, kotlinc, target)
    except (OSError, ValueError, BadZipFile, RuntimeError, subprocess.SubprocessError) as err:
        print(f"Closed runtime package {args.action} failed ({err})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
