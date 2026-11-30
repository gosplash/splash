"""Contracts for the closed Android library producer and receiver."""

from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
import zipfile

from package_aar import AAR_MANIFEST, AAR_RULES, JNI, RUNTIME, read_aar, verify_elf, write_zip


ELF = """  Class:                             ELF64
  Type:                              DYN (Shared object file)
  Machine:                           AArch64
  LOAD           0x000000 0x000000 0x000000 0x4000 0x4000 R E 0x4000
  LOAD           0x010000 0x010000 0x010000 0x4000 0x4000 RW  0x4000
  0x0000000000000001 (NEEDED)       Shared library: [libsplash_vm.so]
  Android              0x00000084 NT_ANDROID_TYPE_IDENT
   description data: 18 00 00 00 72 33 30 00
"""


class ArchiveTest(unittest.TestCase):
    def setUp(self):
        temporary = TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        jar = self.root / "classes.jar"
        write_zip(jar, {f"dev/gosplash/android/ClosedVm{suffix}.class": b"class bytes"
                        for suffix in ("", "$Limits", "$Result")})
        self.entries = {
            "AndroidManifest.xml": AAR_MANIFEST,
            "R.txt": b"",
            "classes.jar": jar.read_bytes(),
            "proguard.txt": AAR_RULES,
            RUNTIME: b"closed runtime",
            JNI: b"JNI bridge",
        }

    def test_archive_is_deterministic_and_receiver_gets_exact_bytes(self):
        first, second = self.root / "first.aar", self.root / "second.aar"
        write_zip(first, self.entries)
        write_zip(second, dict(reversed(list(self.entries.items()))))
        self.assertEqual(first.read_bytes(), second.read_bytes())
        self.assertEqual(read_aar(first), self.entries)

    def test_receiver_requires_exact_member_set_and_metadata(self):
        controls = (
            {**self.entries, "../classes.jar": b"path traversal"},
            {name: value for name, value in self.entries.items() if name != JNI},
            {**self.entries, "AndroidManifest.xml": AAR_MANIFEST.replace(b'24', b'21')},
            {**self.entries, "proguard.txt": b"other policy"},
        )
        for index, entries in enumerate(controls):
            archive = self.root / f"wrong{index}.aar"
            write_zip(archive, entries)
            with self.assertRaises(ValueError):
                read_aar(archive)

    def test_receiver_rejects_duplicates_and_oversize(self):
        archive = self.root / "duplicate.aar"
        write_zip(archive, self.entries)
        with self.assertWarns(UserWarning):
            with zipfile.ZipFile(archive, "a") as payload:
                payload.writestr(JNI, "duplicate")
        with self.assertRaisesRegex(ValueError, "members"):
            read_aar(archive)

        archive = self.root / "oversize.aar"
        write_zip(archive, {**self.entries, JNI: b"0" * (16 * 1024 * 1024 + 1)})
        with self.assertRaisesRegex(ValueError, "size"):
            read_aar(archive)

    def test_writer_preserves_existing_archive(self):
        archive = self.root / "existing.aar"
        archive.write_bytes(b"existing")
        with self.assertRaises(FileExistsError):
            write_zip(archive, self.entries)
        self.assertEqual(archive.read_bytes(), b"existing")

    def test_receiver_requires_a_class_only_jar(self):
        jar = self.root / "classes.jar"
        with zipfile.ZipFile(jar, "a") as archive:
            archive.writestr("META-INF/services/example", "extra metadata")
        payload = self.root / "bad-class-layout.aar"
        write_zip(payload, {**self.entries, "classes.jar": jar.read_bytes()})
        with self.assertRaisesRegex(ValueError, "class"):
            read_aar(payload)


class ELFTest(unittest.TestCase):
    def test_both_load_segments_and_bridge_dependency_are_required(self):
        verify_elf(ELF, bridge=True)
        verify_elf(ELF.replace("[libsplash_vm.so]", "[liblog.so]"), bridge=False)
        for invalid in (
            ELF.replace("AArch64", "X86-64"),
            ELF.replace("ELF64", "ELF32"),
            ELF.replace("DYN", "EXEC"),
            ELF.replace("RW  0x4000", "RW  0x1000"),
            ELF.replace("[libsplash_vm.so]", "[some-other-library.so]"),
            ELF.replace("18 00 00 00", "23 00 00 00"),
            ELF.replace("NT_ANDROID_TYPE_IDENT", "other ident"),
        ):
            with self.assertRaises(ValueError):
                verify_elf(invalid, bridge=True)


if __name__ == "__main__":
    unittest.main()
