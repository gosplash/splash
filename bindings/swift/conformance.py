"""Build and grade the native macOS arm64 Swift closed binding."""

import argparse
import json
import os
import platform
import subprocess
import sys
import tempfile
from pathlib import Path

PACKAGE = Path(__file__).resolve().parent
REPO = PACKAGE.parents[1]
sys.path.insert(0, str(REPO / "testdata/closed"))

import embedding_oracle as oracle


def build_clients(stage, package=None):
    host_env = {
        **os.environ, "CGO_ENABLED": "1", "GOTOOLCHAIN": "local", "GOOS": "darwin", "GOARCH": "arm64",
        "GOENV": "off", "GOFLAGS": "", "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    }
    if package is None:
        wrapper = PACKAGE / "SplashVM.swift"
        includes = stage / "include"
        includes.mkdir()
        header = REPO / "cmd/splash-cabi/splash_vm.h"
        (includes / "module.modulemap").write_text(
            f"module CSplashVM [system] {{ header {json.dumps(str(header), ensure_ascii=False)} export * }}\n",
            encoding="utf-8",
        )
        library = stage / "libsplash_vm.a"
        oracle.successful(
            oracle.execute(
                ["go", "build", "-tags=splash_c_abi", "-buildmode=c-archive", "-o", library, "./cmd/splash-cabi"],
                REPO, env=host_env, timeout=120,
            ), "C archive build",
        )
    else:
        includes = package / "include"
        library = package / "lib/libsplash_vm.a"
        wrapper = package / "swift/SplashVM.swift"
    swift = ["xcrun", "swiftc", "-swift-version", "6", "-warnings-as-errors", "-parse-as-library", "-I", includes]
    binding = stage / "SplashVM.o"
    oracle.successful(
        oracle.execute(
            [*swift, "-emit-module", "-emit-module-path", stage / "SplashVM.swiftmodule", "-emit-object",
             "-module-name", "SplashVM", wrapper, "-o", binding],
            stage, env=host_env, timeout=120,
        ), "Swift module build",
    )
    for name in ("lifecycle", "consumer"):
        oracle.successful(
            oracle.execute(
                [*swift, "-I", stage, PACKAGE / f"testdata/{name}.swift", binding, library, "-o", stage / name],
                stage, env=host_env, timeout=120,
            ), f"Swift {name} link",
        )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("splash", type=Path, help="path to the prebuilt Splash CLI")
    parser.add_argument("--package-dir", type=Path, help="path to an extracted macOS arm64 runtime package")
    args = parser.parse_args()
    try:
        if (platform.system(), platform.machine()) != ("Darwin", "arm64"):
            raise ValueError("native Swift conformance targets macOS arm64")
        compiler = args.splash.resolve(strict=True)
        package = args.package_dir.resolve(strict=True) if args.package_dir else None
        with tempfile.TemporaryDirectory(prefix="splash-swift-conformance-") as temporary:
            stage = Path(temporary)
            runtime = stage / "empty"
            runtime.mkdir()
            build_clients(stage, package)
            source = stage / "ready.splash"
            source.write_text('module ready\nfn main() { println("ready") }\n', encoding="utf-8")
            ready = stage / "ready.spb"
            oracle.build_closed(compiler, source, ready, stage)
            oracle.grade_closed_probe(compiler, stage / "consumer", stage, runtime)
            oracle.grade_governed_admission(compiler, stage / "consumer", stage, runtime)
            oracle.grade_invoice(compiler, stage / "consumer", stage, runtime)
            oracle.successful(
                oracle.execute([stage / "lifecycle", ready, stage / "governed.spb"], runtime),
                "native Swift lifecycle",
            )
            if any(runtime.iterdir()):
                raise ValueError("Swift runtime left files in the empty working directory")
    except (OSError, ValueError, subprocess.TimeoutExpired) as err:
        print(f"Swift embedding conformance failed ({err})", file=sys.stderr)
        return 1
    print("Native Swift lifecycle and closed VM and invoice checks passed with an empty runtime PATH")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
