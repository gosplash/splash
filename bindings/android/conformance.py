"""Cross-build and grade the closed C ABI on a selected Android arm64 emulator."""

import argparse
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile

REPO = Path(__file__).resolve().parents[2]
C_ABI = REPO / "cmd/splash-cabi"
MIN_API = 24
LIBRARY = "libsplash_vm.so"
COMPLETION = b"splash-conformance-complete\n"
sys.path.insert(0, str(REPO / "testdata/closed"))
import embedding_oracle as oracle


class AndroidEmulator:
    def __init__(self, adb, serial, stage):
        if not re.fullmatch(r"emulator-[0-9]+", serial):
            raise ValueError("select an Android emulator serial from adb devices")
        self.adb = adb
        self.serial = serial
        self.stage = stage
        self.directory = None
        self.api = None

    def run(self, *args):
        return oracle.execute([self.adb, "-s", self.serial, *args], self.stage, env=os.environ, timeout=45)

    def shell(self, *args):
        return self.shell_command(shlex.join(str(arg) for arg in args))

    def shell_command(self, command):
        return self.run("shell", "-T", "-n", command)

    def completed(self, command, label):
        # Older ADB clients can return exit 0 if the transport drops before the exit packet.
        response = self.shell_command(command + " && printf '%s\\n' splash-conformance-complete")
        if response.returncode:
            return response
        if not response.stdout.endswith(COMPLETION):
            raise ValueError(f"{label} completion receipt is missing (diagnostic {response.stderr!r})")
        return subprocess.CompletedProcess(
            response.args, response.returncode, response.stdout[:-len(COMPLETION)], response.stderr,
        )

    def confirm(self, command, label):
        if oracle.successful(self.completed(command, label), label):
            raise ValueError(f"{label} produced unexpected output")

    def require_supported(self):
        features = oracle.successful(self.run("features"), "ADB device features")
        if b"shell_v2" not in re.split(rb"[,\s]+", features):
            raise ValueError("ADB shell_v2 must preserve separate Android output streams and exit status")
        emulated = oracle.successful(self.shell("/system/bin/getprop", "ro.kernel.qemu"), "emulator property")
        if emulated.strip() != b"1":
            emulated = oracle.successful(self.shell("/system/bin/getprop", "ro.boot.qemu"), "emulator boot property")
        if emulated.strip() != b"1":
            raise ValueError("selected device must be an Android emulator")
        api = oracle.successful(self.shell("/system/bin/getprop", "ro.build.version.sdk"), "Android API").strip()
        if not api.isdigit() or int(api) < MIN_API:
            raise ValueError(f"Android API {MIN_API} or later is required")
        architecture = oracle.successful(self.shell("/system/bin/uname", "-m"), "Android architecture")
        if architecture.strip() != b"aarch64":
            raise ValueError("selected emulator must run Android arm64")
        self.api = int(api)
        return self.api

    def __enter__(self):
        raw = oracle.successful(
            self.shell("/system/bin/mktemp", "-d", "/data/local/tmp/splash-android.XXXXXXXX"),
            "Android temporary directory",
        ).strip()
        if not re.fullmatch(rb"/data/local/tmp/splash-android\.[A-Za-z0-9]{8}", raw):
            raise ValueError("unexpected Android temporary directory")
        self.directory = raw.decode("ascii")
        return self

    def __exit__(self, error_type, error, traceback):
        try:
            self.confirm(f"/system/bin/rm -r -- {shlex.quote(self.directory)}", "Android temporary directory cleanup")
        except (OSError, ValueError, subprocess.TimeoutExpired):
            if error_type is None:
                raise
        finally:
            self.directory = None

    def upload(self, source, name):
        result = self.run("push", source, f"{self.directory}/{name}")
        if result.returncode:
            raise ValueError(f"upload {name} exited {result.returncode} with diagnostic {result.stderr!r}")

    def program_command(self, program, args):
        directory = shlex.quote(self.directory)
        command = shlex.join([f"{self.directory}/{program}", *args])
        return f"cd {directory} && PATH='' LD_LIBRARY_PATH={directory} {command}"

    def run_program(self, program, args, label):
        result = self.completed(self.program_command(program, args), label)
        if self.api in (24, 25):
            # Android 7.x warns about the PIE flag on the executable and then loads it.
            warning = (
                f"WARNING: linker: {self.directory}/{program}: unsupported flags DT_FLAGS_1=0x8000001\n"
            ).encode("ascii")
            result.stderr = result.stderr.removeprefix(warning)
        return result

    def embedded(self, command, _cwd):
        program, *options, artifact = command
        self.upload(artifact, "current.spb")
        return self.run_program(program, [*options, "current.spb"], "Android embedded run")


def check_target(elf):
    if not (
        re.search(r"(?m)^\s*Machine:\s+AArch64\s*$", elf)
        and "[Requesting program interpreter: /system/bin/linker64]" in elf
        and re.search(r"(?m)\(NEEDED\)\s+Shared library: \[libsplash_vm\.so\]", elf)
    ):
        raise ValueError("expected an Android arm64 executable that links libsplash_vm.so")


def android_toolchain(ndk_bin):
    # Keep the target wrapper's original name for Clang's target selection.
    cc = ndk_bin / f"aarch64-linux-android{MIN_API}-clang"
    if not cc.is_file() or not os.access(cc, os.X_OK):
        raise ValueError(f"NDK compiler wrapper is missing: {cc}")
    env = {
        **os.environ, "CGO_ENABLED": "1", "CC": cc.name, "GOOS": "android", "GOARCH": "arm64",
        "PATH": os.pathsep.join([str(ndk_bin), os.environ.get("PATH", os.defpath)]),
        "GOENV": "off", "GOFLAGS": "", "GOWORK": "off", "GOTOOLCHAIN": "local",
        "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    }
    return cc, env


def build_library(ndk_bin, stage):
    cc, env = android_toolchain(ndk_bin)
    oracle.successful(
        oracle.execute(
            ["go", "build", "-trimpath", "-tags=splash_c_abi", "-buildmode=c-shared", "-o", stage / LIBRARY,
             "./cmd/splash-cabi"],
            REPO, env=env, timeout=180,
        ),
        "Android C ABI build",
    )
    return cc, env


def build_probe(ndk_bin, stage):
    # Preserve argv[0] for LLVM distributions where readelf is a readobj alias.
    readelf = ndk_bin / "llvm-readelf"
    if not readelf.is_file():
        raise ValueError(f"NDK ELF inspector is missing: {readelf}")
    cc, env = build_library(ndk_bin, stage)
    for name in ("consumer", "lifecycle"):
        executable = stage / name
        oracle.successful(
            oracle.execute(
                [cc, "-std=c11", "-Wall", "-Wextra", "-Werror", "-pthread", "-I", C_ABI,
                 C_ABI / f"testdata/{name}.c", "-L", stage, "-lsplash_vm", "-o", executable],
                stage, env=env, timeout=60,
            ),
            f"Android {name} link",
        )
        elf = oracle.successful(
            oracle.execute([readelf, "-h", "-l", "-d", "-W", executable], stage),
            f"Android {name} ELF metadata",
        )
        check_target(elf.decode("ascii"))


def grade(compiler, adb, serial, ndk_bin):
    with tempfile.TemporaryDirectory(prefix="splash-android-") as temporary:
        stage = Path(temporary)
        runtime = stage / "empty"
        runtime.mkdir()
        device = AndroidEmulator(adb, serial, stage)
        api = device.require_supported()
        build_probe(ndk_bin, stage)

        source = stage / "ready.splash"
        source.write_text('module ready\nfn main() { println("ready") }\n', encoding="utf-8")
        ready = stage / "ready.spb"
        oracle.build_closed(compiler, source, ready, stage)
        with device:
            for name in (LIBRARY, "consumer", "lifecycle"):
                device.upload(stage / name, name)
            oracle.successful(device.shell("/system/bin/chmod", "700", f"{device.directory}/consumer",
                                           f"{device.directory}/lifecycle"), "make Android probe executable")
            oracle.grade_closed_probe(compiler, "consumer", stage, runtime, run_embedded=device.embedded)
            oracle.grade_governed_admission(compiler, "consumer", stage, runtime, run_embedded=device.embedded)
            oracle.grade_invoice(compiler, "consumer", stage, runtime, run_embedded=device.embedded)
            for name in ("ready.spb", "governed.spb"):
                device.upload(stage / name, name)
            label = "Android C ABI lifecycle"
            if oracle.successful(device.run_program("lifecycle", ["ready.spb", "governed.spb"], label), label):
                raise ValueError(f"{label} produced unexpected output")
    print(f"Android arm64 API {api} passed native C ABI lifecycle and closed VM and invoice checks with an empty runtime PATH")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("splash", type=Path, help="trusted prebuilt host Splash CLI")
    parser.add_argument("--ndk-bin", type=Path, required=True, help="Android NDK LLVM host bin directory")
    parser.add_argument("--adb", type=Path, required=True, help="Android platform-tools adb executable")
    parser.add_argument("--serial", required=True, help="explicit Android arm64 emulator serial")
    args = parser.parse_args()
    try:
        grade(args.splash.resolve(strict=True), args.adb.resolve(strict=True), args.serial,
              args.ndk_bin.resolve(strict=True))
    except (OSError, ValueError, subprocess.TimeoutExpired) as err:
        print(f"Android embedding conformance failed ({err})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
