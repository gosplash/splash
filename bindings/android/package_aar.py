"""Build an Android arm64 AAR for the closed Splash VM."""

import argparse
import hashlib
import io
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import zipfile

from conformance import C_ABI, LIBRARY, MIN_API, build_library, oracle

SOURCE = Path(__file__).resolve().parent / "library"
BRIDGE = "libsplash_android.so"
RUNTIME = f"jni/arm64-v8a/{LIBRARY}"
JNI = f"jni/arm64-v8a/{BRIDGE}"
AAR_MANIFEST = f"""<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="dev.gosplash.android">
  <uses-sdk android:minSdkVersion="{MIN_API}"/>
</manifest>
""".encode("ascii")
AAR_RULES = b"""# Native linkage uses the declaring class name and the Result constructor.
-keep class dev.gosplash.android.ClosedVm {
    native <methods>;
}
-keep class dev.gosplash.android.ClosedVm$Result {
    <init>(int, byte[], byte[]);
}
"""
METADATA = {"AndroidManifest.xml": AAR_MANIFEST, "R.txt": b"", "proguard.txt": AAR_RULES}
CLASSES = {f"dev/gosplash/android/ClosedVm{suffix}.class" for suffix in ("", "$Limits", "$Result")}
MAX_CLASSES = 2 * 1024 * 1024
MAX_MEMBER = 16 * 1024 * 1024
MAX_ARCHIVE = 2 * MAX_MEMBER + 3 * 1024 * 1024


def write_zip(path, entries):
    with zipfile.ZipFile(path, "x") as archive:
        for name, payload in sorted(entries.items()):
            entry = zipfile.ZipInfo(name, (1980, 1, 1, 0, 0, 0))
            entry.create_system = 3
            entry.external_attr = 0o100644 << 16
            archive.writestr(entry, payload)


def read_aar(path):
    if path.stat().st_size > MAX_ARCHIVE:
        raise ValueError("Android AAR has invalid archive size")
    expected = {*METADATA, "classes.jar", RUNTIME, JNI}
    with zipfile.ZipFile(path) as archive:
        members = archive.infolist()
        if len(members) != len(expected) or {member.filename for member in members} != expected:
            raise ValueError("Android AAR must contain exactly the closed ARM64 package members")
        entries = {}
        for member in members:
            name = member.filename
            limit = len(METADATA[name]) if name in METADATA else (
                MAX_CLASSES if name == "classes.jar" else MAX_MEMBER
            )
            if not 0 <= member.file_size <= limit or (member.file_size == 0 and name != "R.txt"):
                raise ValueError(f"Android AAR member has invalid size ({name})")
            entries[name] = archive.read(member)
        if any(entries[name] != expected_bytes for name, expected_bytes in METADATA.items()):
            raise ValueError("Android AAR manifest or consumer metadata does not match the closed package")
        with zipfile.ZipFile(io.BytesIO(entries["classes.jar"])) as jar:
            classes = jar.infolist()
            if (len(classes) != len(CLASSES) or {item.filename for item in classes} != CLASSES
                    or any(item.file_size == 0 for item in classes)
                    or sum(item.file_size for item in classes) > MAX_CLASSES):
                raise ValueError("Android AAR classes.jar must contain only the closed binding classes")
        return entries


def verify_elf(elf, *, bridge):
    segments = re.findall(r"(?m)^\s*LOAD[ \t]+([^\n]+)$", elf)
    try:
        loads = [(int(parts[0], 0), int(parts[1], 0), int(parts[-1], 0))
                 for parts in (segment.split() for segment in segments)]
    except (IndexError, ValueError) as error:
        raise ValueError("invalid Android library load metadata") from error
    if (not re.search(r"(?m)^\s*Class:\s+ELF64\s*$", elf)
            or not re.search(r"(?m)^\s*Machine:\s+AArch64\s*$", elf)
            or not re.search(r"(?m)^\s*Type:\s+DYN\s", elf)
            or re.search(r"(?m)^\s*INTERP[ \t]", elf)
            or not loads
            or any(align < 16384 or (offset - address) % 16384 for offset, address, align in loads)):
        raise ValueError("expected Android arm64 shared library with 16 KiB aligned load segments")
    if bridge and not re.search(r"(?m)\(NEEDED\)\s+Shared library: \[libsplash_vm\.so\]\s*$", elf):
        raise ValueError("Android JNI bridge does not link the packaged closed runtime")
    sdk_notes = re.findall(
        r"(?m)^[ \t]*Android[ \t]+0x[0-9a-f]+[ \t]+NT_ANDROID_TYPE_IDENT[ \t]*\n"
        r"[ \t]*description data:[ \t]+((?:[0-9a-f]{2} ){3}[0-9a-f]{2})(?:[ \t]|$)",
        elf,
    )
    if sdk_notes != [MIN_API.to_bytes(4, "little").hex(" ")]:
        raise ValueError(f"expected Android NDK library targeting API {MIN_API}")


def check_libraries(ndk_bin, directory):
    readelf = ndk_bin / "llvm-readelf"
    for name in (LIBRARY, BRIDGE):
        info = oracle.successful(
            oracle.execute([readelf, "-h", "-l", "-d", "-n", "-W", directory / name], directory, env=os.environ),
            f"inspect {name}",
        )
        verify_elf(info.decode("ascii"), bridge=name == BRIDGE)


def build_aar(ndk_bin, java_home, output):
    if output.exists():
        raise FileExistsError(output)
    with tempfile.TemporaryDirectory(prefix=".splash-aar-", dir=output.parent) as temporary:
        stage = Path(temporary)
        cc, native_env = build_library(ndk_bin, stage)
        oracle.successful(
            oracle.execute(
                [cc, "-std=c11", "-Wall", "-Wextra", "-Werror", "-fPIC", "-fvisibility=hidden", "-shared",
                 "-Wl,-z,defs", "-Wl,-z,max-page-size=16384", f"-Wl,-soname,{BRIDGE}",
                 "-I", C_ABI, SOURCE / "closed_vm.c", "-L", stage, "-lsplash_vm", "-o", stage / BRIDGE],
                stage, env=native_env, timeout=60,
            ),
            "link Android JNI bridge",
        )
        check_libraries(ndk_bin, stage)
        classes = stage / "classes"
        classes.mkdir()
        result = oracle.execute(
            [java_home / "bin/javac", "--release", "8", "-proc:none", "-Xlint:-options",
             "-d", classes, SOURCE / "ClosedVm.java"],
            stage, env=os.environ, timeout=60,
        )
        oracle.successful(result, "compile Android Java API")
        jar = stage / "classes.jar"
        members = {name.relative_to(classes).as_posix(): name.read_bytes() for name in classes.rglob("*.class")}
        write_zip(jar, members)
        archive = stage / "closed.aar"
        write_zip(archive, {
            **METADATA, "classes.jar": jar.read_bytes(), RUNTIME: (stage / LIBRARY).read_bytes(),
            JNI: (stage / BRIDGE).read_bytes(),
        })
        read_aar(archive)
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        os.link(archive, output)
        return digest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ndk-bin", type=Path, required=True, help="Android NDK LLVM host bin directory")
    parser.add_argument("--java-home", type=Path, required=True, help="local JDK")
    parser.add_argument("--output", type=Path, required=True, help="new Android library archive")
    args = parser.parse_args()
    try:
        output = args.output.absolute()
        digest = build_aar(args.ndk_bin.resolve(strict=True), args.java_home.resolve(strict=True), output)
    except (OSError, ValueError, subprocess.TimeoutExpired, zipfile.BadZipFile) as error:
        parser.exit(1, f"Android library build failed ({error})\n")
    print(f"{digest}  {output}")


if __name__ == "__main__":
    main()
