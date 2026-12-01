"""Build a consumer APK from the closed Android AAR and grade it."""

import argparse
import base64
from contextlib import contextmanager
import hashlib
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile
import uuid
import zipfile

from conformance import AndroidEmulator, C_ABI, LIBRARY, MIN_API, android_toolchain, oracle
from package_aar import BRIDGE, JNI, MAX_ARCHIVE, RUNTIME, build_aar, check_libraries, read_aar

APK_SOURCE = Path(__file__).resolve().parent / "apk"
RUNNER = "dev.gosplash.probe.Probe"
MAX_ARTIFACT = 256 * 1024
MAX_RECEIPT = 256 * 1024
LIMITS = {
    "--max-instructions": "instructions",
    "--max-aggregate-slots": "aggregate_slots",
    "--max-frames": "frames",
    "--max-output-bytes": "output_bytes",
}


def decode_receipt(result, nonce):
    raw = result.stdout
    if result.returncode or result.stderr or len(raw) > MAX_RECEIPT:
        raise ValueError(f"Android instrumentation transport failed ({result.returncode}, {result.stderr[:2048]!r})")
    message = re.fullmatch(
        rb"INSTRUMENTATION_RESULT: splash_result=([0-9a-f]{32}):([01]):([A-Za-z0-9+/=]*):([A-Za-z0-9+/=]*)\r?\n"
        rb"INSTRUMENTATION_CODE: -1\r?\n",
        raw,
    )
    if message is None or message[1] != nonce.encode("ascii"):
        raise ValueError(f"Android instrumentation completion receipt is invalid ({raw[:2048]!r})")
    try:
        output, diagnostic = (base64.b64decode(field, validate=True) for field in message.groups()[2:])
    except ValueError as err:
        raise ValueError("Android instrumentation receipt contains invalid base64") from err
    return subprocess.CompletedProcess(result.args, int(message[2]), output, diagnostic)


def run_arguments(options):
    mapped = {}
    options = iter(options)
    for flag in options:
        if flag == "--pre-canceled":
            key, value = "canceled", "true"
        else:
            key, value = LIMITS.get(flag), next(options, "")
            if key is None or not re.fullmatch(r"[0-9]{1,20}", value) or int(value) >= 1 << 64:
                raise ValueError(f"invalid Android probe option {flag!r}")
            if key in ("frames", "output_bytes") and int(value) >= 1 << 63:
                raise ValueError(f"invalid Android probe option {flag!r}")
        if key in mapped:
            raise ValueError(f"repeated Android probe option {flag!r}")
        mapped[key] = value
    return [part for key, value in mapped.items() for part in ("-e", key, value)]


def app_fixture_path(name):
    if re.fullmatch(r"(?:[A-Za-z0-9_-]+/)?[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*", name) is None:
        raise ValueError("expected a file relative to the Android probe's files directory")
    return Path("files") / name


class AndroidAPK:
    def __init__(self, device, package):
        self.device = device
        self.package = package

    def package_command(self, *args):
        result = self.device.run(*args)
        if result.returncode or result.stdout.splitlines()[-1:] != [b"Success"]:
            raise ValueError(f"Android {args[0]} failed ({result.stdout!r}, {result.stderr!r})")

    def is_installed(self):
        command = shlex.join(["/system/bin/pm", "list", "packages", "--user", "0", self.package])
        response = self.device.completed(command, "Android package lookup")
        packages = oracle.successful(response, "Android package lookup").splitlines()
        return f"package:{self.package}".encode("ascii") in packages

    def remove(self):
        if self.is_installed():
            self.package_command("uninstall", "--user", "0", self.package)
            if self.is_installed():
                raise ValueError("Android probe package remains installed")

    @contextmanager
    def installed(self, apk):
        if self.is_installed():
            raise ValueError("Android probe package is already installed")
        try:
            self.package_command("install", "--streaming", "--user", "0", apk)
            yield
        except BaseException as failure:
            try:
                self.remove()
            except (OSError, ValueError, subprocess.TimeoutExpired) as cleanup:
                raise ValueError(f"{failure}. Android package cleanup also failed ({cleanup})") from failure
            raise
        else:
            self.remove()

    def stage_fixture(self, artifact, name, *, limit=MAX_ARTIFACT):
        with artifact.open("rb") as source:
            content = source.read(limit + 1)
        if not 0 < len(content) <= limit:
            raise ValueError("Android APK fixture is outside the C ABI artifact limit")
        target = app_fixture_path(name)
        directory, target = shlex.quote(str(target.parent)), shlex.quote(str(target))
        script = f"mkdir -p {directory} && cat > {target} && cat {target}"
        command = [
            self.device.adb, "-s", self.device.serial, "shell", "-T",
            shlex.join(["run-as", self.package, "/system/bin/sh", "-c", script]),
        ]
        reply = subprocess.run(
            command, cwd=self.device.stage, input=content, capture_output=True, timeout=45,
        )
        if oracle.successful(reply, "Android app fixture transfer") != content:
            raise ValueError("Android app fixture differs from host transfer")

    def instrument(self, mode, *options):
        nonce = uuid.uuid4().hex
        response = self.device.shell(
            "/system/bin/am", "instrument", "--user", "0", "-w", "-r", "-e", "nonce", nonce, "-e", "mode", mode,
            *options, f"{self.package}/{RUNNER}",
        )
        return decode_receipt(response, nonce)

    def embedded(self, command, _cwd):
        _, *options, artifact = command
        self.stage_fixture(artifact, "current.spb")
        return self.instrument("run", *run_arguments(options))


def run_build(command, stage, label, *, env=None):
    result = oracle.execute(command, stage, timeout=120, env=os.environ if env is None else env)
    if result.returncode:
        raise ValueError(f"{label} failed ({result.stdout[:2048]!r}, {result.stderr[:2048]!r})")


def build_apk(ndk_bin, android_jar, build_tools, java_home, package, stage, *, aar):
    entries = read_aar(aar)
    (stage / LIBRARY).write_bytes(entries[RUNTIME])
    (stage / BRIDGE).write_bytes(entries[JNI])
    classes_jar = stage / "classes.jar"
    classes_jar.write_bytes(entries["classes.jar"])
    check_libraries(ndk_bin, stage)
    cc, native_env = android_toolchain(ndk_bin)
    lifecycle = stage / "lifecycle.o"
    native_flags = ["-std=c11", "-Wall", "-Wextra", "-Werror", "-fPIC", "-pthread", "-I", C_ABI]
    run_build(
        [cc, *native_flags, "-Dmain=splash_probe_lifecycle_main", "-c", C_ABI / "testdata/lifecycle.c",
         "-o", lifecycle],
        stage, "Android APK lifecycle compilation", env=native_env,
    )
    probe = stage / "libsplash_probe.so"
    run_build(
        [cc, *native_flags, "-shared", "-Wl,-z,defs", "-Wl,-z,max-page-size=16384", APK_SOURCE / "probe.c", lifecycle,
         "-L", stage, "-lsplash_vm", "-o", probe],
        stage, "Android APK JNI link", env=native_env,
    )

    return assemble_apk(stage, package, RUNNER, [APK_SOURCE / "Probe.java"],
                        [stage / LIBRARY, stage / BRIDGE, probe], android_jar, build_tools, java_home,
                        class_jars=[classes_jar])


def assemble_apk(stage, package, runner, java_sources, libraries, android_jar, build_tools, java_home, *, class_jars=()):
    def build(command, label, env=None):
        run_build(command, stage, label, env=env)

    java_bin = java_home / "bin"
    sdk_env = {**os.environ, "JAVA_HOME": str(java_home)}
    classes = stage / "classes"
    dex = stage / "dex"
    classes.mkdir()
    dex.mkdir()
    classpath = os.pathsep.join(map(str, (android_jar, *class_jars)))
    build([java_bin / "javac", "--release", "8", "-proc:none", "-cp", classpath, "-d", classes, *java_sources],
          "Android APK Java compilation", sdk_env)
    build([build_tools / "d8", "--min-api", str(MIN_API), "--lib", android_jar, "--output", dex,
           *class_jars, *sorted(classes.rglob("*.class"))], "Android APK DEX build", sdk_env)

    manifest = stage / "AndroidManifest.xml"
    manifest.write_text(f"""<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="{package}">
    <application android:debuggable="true" android:extractNativeLibs="false" android:label="Splash Probe"/>
    <instrumentation android:name="{runner}" android:targetPackage="{package}"/>
</manifest>
""", encoding="utf-8")
    unsigned = stage / "unsigned.apk"
    build([build_tools / "aapt2", "link", "-o", unsigned, "--manifest", manifest, "-I", android_jar,
           "--min-sdk-version", str(MIN_API), "--target-sdk-version", "35"], "Android APK manifest link")
    with zipfile.ZipFile(unsigned, "a", compression=zipfile.ZIP_STORED) as archive:
        archive.write(dex / "classes.dex", "classes.dex")
        for library in libraries:
            archive.write(library, f"lib/arm64-v8a/{library.name}")

    apk = stage / f"{package}.apk"
    align = build_tools / "zipalign"
    build([align, "-P", "16", "-f", "4", unsigned, apk], "Android APK alignment")
    key = stage / "probe.p12"
    build([java_bin / "keytool", "-genkeypair", "-storetype", "PKCS12", "-keystore", key, "-storepass", "splash-probe",
           "-alias", "probe", "-keyalg", "RSA", "-keysize", "2048", "-dname", "CN=Splash Local Probe", "-validity", "2"],
          "Android APK ephemeral debug key", sdk_env)
    signer = [java_bin / "java", "--enable-native-access=ALL-UNNAMED",
              "-jar", build_tools / "lib/apksigner.jar"]
    build([*signer, "sign", "--ks", key, "--ks-pass", "pass:splash-probe", apk], "Android APK signing", sdk_env)
    build([*signer, "verify", apk], "Android APK signature verification", sdk_env)
    build([align, "-c", "-P", "16", "4", apk], "Android APK alignment verification")
    return apk


def grade(compiler, adb, serial, ndk_bin, android_jar, build_tools, java_home, aar=None):
    with tempfile.TemporaryDirectory(prefix="splash-android-apk-") as temporary:
        stage = Path(temporary)
        runtime = stage / "empty"
        runtime.mkdir()
        device = AndroidEmulator(adb, serial, stage)
        api = device.require_supported()
        app = AndroidAPK(device, f"dev.gosplash.probe.p{uuid.uuid4().hex}")
        receiver_archive = stage / "closed.aar"
        if aar is None:
            aar_digest = build_aar(ndk_bin, java_home, receiver_archive)
        else:
            with aar.open("rb") as exported:
                content = exported.read(MAX_ARCHIVE + 1)
            if len(content) > MAX_ARCHIVE:
                raise ValueError("Android AAR has invalid archive size")
            receiver_archive.write_bytes(content)
            aar_digest = hashlib.sha256(content).hexdigest()
        apk = build_apk(ndk_bin, android_jar, build_tools, java_home, app.package, stage, aar=receiver_archive)
        digest = hashlib.sha256(apk.read_bytes()).hexdigest()
        source = stage / "ready.splash"
        source.write_text('module ready\nfn main() { println("ready") }\n', encoding="utf-8")
        ready = stage / "ready.spb"
        oracle.build_closed(compiler, source, ready, stage)
        with app.installed(apk):
            oracle.grade_closed_probe(compiler, "consumer", stage, runtime, run_embedded=app.embedded)
            oracle.grade_governed_admission(compiler, "consumer", stage, runtime, run_embedded=app.embedded)
            oracle.grade_invoice(compiler, "consumer", stage, runtime, run_embedded=app.embedded)
            app.stage_fixture(ready, "ready.spb")
            app.stage_fixture(stage / "governed.spb", "governed.spb")
            output = oracle.successful(app.instrument("lifecycle"), "Android APK C ABI lifecycle")
            if output:
                raise ValueError("Android APK C ABI lifecycle produced unexpected output")
    print(f"Android arm64 API {api} passed APK/JNI lifecycle and closed VM and invoice checks "
          f"(AAR SHA-256 {aar_digest}, APK SHA-256 {digest})")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("splash", type=Path, help="trusted prebuilt host Splash CLI")
    for option in ("adb", "ndk-bin", "android-jar", "build-tools", "java-home"):
        parser.add_argument(f"--{option}", type=Path, required=True)
    parser.add_argument("--aar", type=Path, help="use an independently built closed arm64 AAR")
    parser.add_argument("--serial", required=True, help="explicit Android arm64 emulator serial")
    args = parser.parse_args()
    try:
        grade(args.splash.resolve(strict=True), args.adb.resolve(strict=True), args.serial,
              args.ndk_bin.resolve(strict=True), args.android_jar.resolve(strict=True),
              args.build_tools.resolve(strict=True), args.java_home.resolve(strict=True),
              args.aar.resolve(strict=True) if args.aar else None)
    except (OSError, ValueError, subprocess.TimeoutExpired, zipfile.BadZipFile) as err:
        print(f"Android APK conformance failed ({err})", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
