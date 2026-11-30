"""Build and grade the macOS arm64 Kotlin/JVM closed binding."""

import argparse
import os
import platform
import shlex
import subprocess
import sys
import tempfile
from pathlib import Path

PACKAGE = Path(__file__).resolve().parent
REPO = PACKAGE.parents[1]
sys.path.insert(0, str(REPO / "examples/warehouse-vm2"))

import embedding_oracle as oracle

JDK = "25.0.5.1+2-LTS"
KOTLIN = "2.4.21"
NATIVE_ACCESS = ["--enable-native-access=ALL-UNNAMED", "--illegal-native-access=deny"]


def absolute_path(path):
    if not path.is_absolute():
        raise ValueError(f"expected an absolute toolchain path, got {path}")
    return path.resolve(strict=True)


def verify_toolchains(java, kotlinc, stage, env):
    jdk = oracle.execute([java, "-XshowSettings:properties", "-version"], stage, env={}, timeout=15)
    properties = jdk.stderr.decode(errors="replace")
    props = {
        name.strip(): value.strip()
        for name, separator, value in (line.partition(" = ") for line in properties.splitlines()) if separator
    }
    expected = {
        "java.runtime.version": JDK, "java.vendor": "Eclipse Adoptium", "os.name": "Mac OS X", "os.arch": "aarch64",
    }
    if jdk.returncode or any(props.get(name) != value for name, value in expected.items()):
        raise ValueError(f"expected macOS arm64 Eclipse Temurin {JDK}: {properties}")

    compiler = oracle.execute([kotlinc, "-version"], stage, env=env, timeout=15)
    version = compiler.stdout + compiler.stderr
    if compiler.returncode or f"kotlinc-jvm {KOTLIN} (JRE {JDK})".encode() not in version:
        raise ValueError(f"expected Kotlin/JVM {KOTLIN}: {version.decode(errors='replace')}")


def build_clients(stage, java_home, kotlinc):
    host_env = {
        **os.environ, "JAVA_HOME": str(java_home),
        "CGO_ENABLED": "1", "GOTOOLCHAIN": "local", "GOOS": "darwin", "GOARCH": "arm64",
        "GOENV": "off", "GOFLAGS": "", "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    }
    java = java_home / "bin/java"
    verify_toolchains(java, kotlinc, stage, host_env)

    library = stage / "libsplash_vm.dylib"
    oracle.successful(
        oracle.execute(
            ["go", "build", "-tags=splash_c_abi", "-buildmode=c-shared", "-o", library, "./cmd/splash-cabi"],
            REPO, env=host_env, timeout=120,
        ), "C shared library build",
    )

    clang = ["xcrun", "clang", "-std=c11", "-Wall", "-Wextra", "-Werror", "-I", REPO / "cmd/splash-cabi"]
    for name, flags, target in (
        ("layout", [], "layout"),
        ("wrong_version", ["-dynamiclib"], "wrong_version.dylib"),
        ("load_probe", ["-dynamiclib"], "load_probe.dylib"),
    ):
        oracle.successful(
            oracle.execute(
                [*clang, *flags, PACKAGE / f"testdata/{name}.c", "-o", stage / target],
                stage, env=host_env, timeout=60,
            ), f"C {name} build",
        )
    layout = oracle.successful(oracle.execute([stage / "layout"], stage), "C layout probe")
    (stage / "layout.txt").write_bytes(layout)

    kotlin = [kotlinc, "-jdk-home", java_home, "-jvm-target", "25", "-Werror"]
    binding = stage / "SplashVM.jar"
    oracle.successful(
        oracle.execute(
            [*kotlin, "-module-name", "SplashVM", PACKAGE / "SplashVM.kt", PACKAGE / "NativeCalls.kt", "-d", binding],
            stage, env=host_env, timeout=120,
        ), "Kotlin binding build",
    )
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
    args = parser.parse_args()
    try:
        if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
            raise ValueError("native Kotlin/JVM conformance targets macOS arm64")
        compiler = args.splash.resolve(strict=True)
        java_home, kotlinc = absolute_path(args.java_home), absolute_path(args.kotlinc)
        with tempfile.TemporaryDirectory(prefix="splash-kotlin-conformance-") as temporary:
            stage = Path(temporary)
            runtime = stage / "empty"
            runtime.mkdir()
            build_clients(stage, java_home, kotlinc)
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
                     stage / "wrong_version.dylib", stage / "load_probe.dylib"],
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
