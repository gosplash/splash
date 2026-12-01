"""Build and independently grade the closed C ABI on macOS arm64 or from a Linux arm64 runtime package."""

import argparse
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


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("splash", type=Path, help="path to the prebuilt Splash CLI")
    parser.add_argument("--package-dir", type=Path, help="path to an extracted runtime package for this host")
    args = parser.parse_args()
    try:
        host = (platform.system(), platform.machine())
        linux = host == ("Linux", "aarch64")
        if host != ("Darwin", "arm64") and not (linux and args.package_dir):
            raise ValueError("native C conformance requires macOS arm64 or a Linux arm64 runtime package")
        compiler = args.splash.resolve(strict=True)
        package = args.package_dir.resolve(strict=True) if args.package_dir else None
        with tempfile.TemporaryDirectory(prefix="splash-cabi-conformance-") as temporary:
            stage = Path(temporary)
            runtime = stage / "empty"
            runtime.mkdir()
            host_env = {
                **os.environ, "CGO_ENABLED": "1", "GOTOOLCHAIN": "local",
                "GOOS": "linux" if linux else "darwin", "GOARCH": "arm64",
                "GOENV": "off", "GOFLAGS": "", "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off",
            }
            if package is None:
                includes = PACKAGE
                library = stage / "libsplash_vm.a"
                oracle.successful(
                    oracle.execute(
                        ["go", "build", "-tags=splash_c_abi", "-buildmode=c-archive", "-o", library, "./cmd/splash-cabi"],
                        REPO, env=host_env, timeout=120,
                    ), "C archive build",
                )
            else:
                includes = package / "include"
                library = package / ("lib/libsplash_vm.so" if linux else "lib/libsplash_vm.a")
            cc = ["cc", "-pthread", f"-Wl,-rpath,{library.parent}"] if linux else ["xcrun", "clang"]
            for name in ("lifecycle", "consumer"):
                oracle.successful(
                    oracle.execute(
                        [*cc, "-std=c11", "-Wall", "-Wextra", "-Werror", "-I", includes,
                         PACKAGE / f"testdata/{name}.c", library, "-o", stage / name],
                        stage, env=host_env, timeout=60,
                    ), f"C {name} link",
                )
            source = stage / "ready.splash"
            source.write_text('module ready\nfn main() { println("ready") }\n', encoding="utf-8")
            closed = stage / "ready.spb"
            oracle.build_closed(compiler, source, closed, stage)
            oracle.grade_closed_probe(compiler, stage / "consumer", stage, runtime)
            oracle.grade_governed_admission(compiler, stage / "consumer", stage, runtime)
            oracle.grade_invoice(compiler, stage / "consumer", stage, runtime)
            oracle.successful(
                oracle.execute([stage / "lifecycle", closed, stage / "governed.spb"], runtime),
                "native C lifecycle",
            )
            if any(runtime.iterdir()):
                raise ValueError("native runtime left files in the empty working directory")
    except (OSError, ValueError, subprocess.TimeoutExpired) as err:
        print(f"C embedding conformance failed ({err})", file=sys.stderr)
        return 1
    print("Native C ABI lifecycle and closed VM and invoice checks passed with an empty runtime PATH")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
