"""Build and grade the Kotlin/JVM closed binding on macOS or Linux arm64."""

import argparse
import os
import platform
import shlex
import subprocess
import sys
import tempfile
from dataclasses import dataclass
from pathlib import Path

PACKAGE = Path(__file__).resolve().parent
REPO = PACKAGE.parents[1]
sys.path.insert(0, str(REPO / "examples/warehouse-vm2"))

import embedding_oracle as oracle

JDK = "25.0.5.1+2-LTS"
KOTLIN = "2.4.21"
NATIVE_ACCESS = ["--enable-native-access=ALL-UNNAMED", "--illegal-native-access=deny"]


@dataclass(frozen=True)
class NativeTarget:
    goos: str
    java_os: str
    shared_suffix: str
    cc: tuple[str, ...]
    shared_flags: tuple[str, ...]


TARGETS = {
    ("Darwin", "arm64"): NativeTarget("darwin", "Mac OS X", ".dylib", ("xcrun", "clang"), ("-dynamiclib",)),
    ("Linux", "aarch64"): NativeTarget("linux", "Linux", ".so", ("cc",), ("-shared", "-fPIC")),
}


def absolute_path(path):
    if not path.is_absolute():
        raise ValueError(f"expected an absolute toolchain path, got {path}")
    return path.resolve(strict=True)


def verify_toolchains(java, kotlinc, stage, env, target):
    jdk = oracle.execute([java, "-XshowSettings:properties", "-version"], stage, env={}, timeout=15)
    properties = jdk.stderr.decode(errors="replace")
    props = {
        name.strip(): value.strip()
        for name, separator, value in (line.partition(" = ") for line in properties.splitlines()) if separator
    }
    expected = {
        "java.runtime.version": JDK, "java.vendor": "Eclipse Adoptium", "os.name": target.java_os, "os.arch": "aarch64",
    }
    if jdk.returncode or any(props.get(name) != value for name, value in expected.items()):
        raise ValueError(f"expected arm64 Eclipse Temurin {JDK} for {target.java_os}: {properties}")

    compiler = oracle.execute([kotlinc, "-version"], stage, env=env, timeout=15)
    version = compiler.stdout + compiler.stderr
    version_line = f"kotlinc-jvm {KOTLIN} (JRE {JDK})"
    if compiler.returncode or version_line.encode() not in version:
        raise ValueError(f"expected Kotlin/JVM {KOTLIN}: {version.decode(errors='replace')}")
    return {"javaVendor": props["java.vendor"], "javaRuntime": props["java.runtime.version"], "kotlin": version_line}


def compiler_options(java_home, kotlinc):
    return [kotlinc, "-jdk-home", java_home, "-jvm-target", "25", "-Werror"]


def build_binding(binding, kotlin, env):
    oracle.successful(
        oracle.execute(
            [*kotlin, "-module-name", "SplashVM", PACKAGE / "SplashVM.kt", PACKAGE / "NativeCalls.kt", "-d", binding],
            binding.parent, env=env, timeout=120,
        ), "Kotlin binding build",
    )


def build_warehouse_binding(binding, compiler_args, env):
    subprocess.run(
        [*compiler_args, "-module-name", "SplashWarehouse", PACKAGE / "SplashWarehouse.kt",
         PACKAGE / "WarehouseNativeCalls.kt", "-d", binding],
        cwd=binding.parent, env=env, check=True, timeout=120,
    )


def build_clients(stage, java_home, kotlinc, target, package=None):
    host_env = {
        **os.environ, "JAVA_HOME": str(java_home),
        "CGO_ENABLED": "1", "GOTOOLCHAIN": "local", "GOOS": target.goos, "GOARCH": "arm64",
        "GOENV": "off", "GOFLAGS": "", "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    }
    java = java_home / "bin/java"
    verify_toolchains(java, kotlinc, stage, host_env, target)

    kotlin = compiler_options(java_home, kotlinc)
    if package is None:
        includes = REPO / "cmd/splash-cabi"
        library = stage / f"libsplash_vm{target.shared_suffix}"
        oracle.successful(
            oracle.execute(
                ["go", "build", "-tags=splash_c_abi", "-buildmode=c-shared", "-o", library, "./cmd/splash-cabi"],
                REPO, env=host_env, timeout=120,
            ), "C shared library build",
        )
        binding = stage / "SplashVM.jar"
        build_binding(binding, kotlin, host_env)
    else:
        includes = package / "include"
        library = package / f"lib/libsplash_vm{target.shared_suffix}"
        binding = package / "kotlin/SplashVM.jar"

    cc = [*target.cc, "-std=c11", "-Wall", "-Wextra", "-Werror", "-I", includes]
    for name, flags, output in (
        ("layout", (), "layout"),
        ("wrong_version", target.shared_flags, f"wrong_version{target.shared_suffix}"),
        ("load_probe", target.shared_flags, f"load_probe{target.shared_suffix}"),
    ):
        oracle.successful(
            oracle.execute(
                [*cc, *flags, PACKAGE / f"testdata/{name}.c", "-o", stage / output],
                stage, env=host_env, timeout=60,
            ), f"C {name} build",
        )
    layout = oracle.successful(oracle.execute([stage / "layout"], stage), "C layout probe")
    (stage / "layout.txt").write_bytes(layout)

    for name, main, extra_options in (
        ("Consumer", "dev.gosplash.vm.reference.ConsumerKt", []),
        ("Lifecycle", "dev.gosplash.vm.LifecycleKt", [f"-Xfriend-paths={binding}"]),
    ):
        jar = stage / f"{name}.jar"
        oracle.successful(
            oracle.execute(
                [*kotlin, *extra_options, "-classpath", binding, "-include-runtime", PACKAGE / f"testdata/{name}.kt",
                 "-d", jar],
                stage, env=host_env, timeout=120,
            ), f"Kotlin {name} build",
        )
        jvm_limits = ["-Xmx64m"] if name == "Consumer" else []
        command = [java, *jvm_limits, *NATIVE_ACCESS, "-cp", f"{jar}{os.pathsep}{binding}", main, library]
        launcher = stage / name.lower()
        launcher.write_text(f'#!/bin/sh\nexec {shlex.join(map(str, command))} "$@"\n', encoding="utf-8")
        launcher.chmod(0o700)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("splash", type=Path, help="path to the prebuilt Splash CLI")
    parser.add_argument("--java-home", required=True, type=Path, help="absolute path to the pinned Temurin JDK")
    parser.add_argument("--kotlinc", required=True, type=Path, help="absolute path to the pinned kotlinc executable")
    parser.add_argument("--package-dir", type=Path, help="path to an extracted runtime package for this host")
    args = parser.parse_args()
    try:
        target = TARGETS.get((platform.system(), platform.machine()))
        if target is None:
            raise ValueError("native Kotlin/JVM conformance targets macOS arm64 and Linux arm64")
        compiler = args.splash.resolve(strict=True)
        package = args.package_dir.resolve(strict=True) if args.package_dir else None
        java_home, kotlinc = absolute_path(args.java_home), absolute_path(args.kotlinc)
        with tempfile.TemporaryDirectory(prefix="splash-kotlin-conformance-") as temporary:
            stage = Path(temporary)
            runtime = stage / "empty"
            runtime.mkdir()
            build_clients(stage, java_home, kotlinc, target, package)
            source = stage / "ready.splash"
            source.write_text('module ready\nfn main() { println("ready") }\n', encoding="utf-8")
            ready = stage / "ready.spb"
            oracle.build_closed(compiler, source, ready, stage)
            oversized = stage / "oversized.spb"
            with oversized.open("wb") as stream:
                stream.truncate(128 * 1024 * 1024)
            oracle.rejected(
                oracle.execute([stage / "consumer", oversized], runtime),
                "Kotlin bounded artifact read", b"", b"closed artifact byte limit",
            )
            oracle.grade_warehouse(compiler, stage / "consumer", stage, runtime)
            oracle.grade_invoice(compiler, stage / "consumer", stage, runtime)
            oracle.successful(
                oracle.execute(
                    [stage / "lifecycle", ready, stage / "governed.spb", stage / "layout.txt",
                     stage / f"wrong_version{target.shared_suffix}", stage / f"load_probe{target.shared_suffix}"],
                    runtime,
                ), "native Kotlin/JVM lifecycle",
            )
            if any(runtime.iterdir()):
                raise ValueError("Kotlin/JVM runtime left files in the empty working directory")
    except (OSError, ValueError, subprocess.TimeoutExpired) as err:
        print(f"Kotlin/JVM embedding conformance failed ({err})", file=sys.stderr)
        return 1
    print("Native Kotlin/JVM lifecycle and both public oracles passed with an empty runtime PATH")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
