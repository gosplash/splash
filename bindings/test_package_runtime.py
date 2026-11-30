import hashlib
import json
import stat
import tempfile
import unittest
from pathlib import Path
from zipfile import ZIP_BZIP2, ZIP_DEFLATED, ZIP_STORED, ZipFile, ZipInfo

from package_runtime import extract_package


class RuntimePackageTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.payloads = {
            "LICENSE": b"license",
            "include/module.modulemap": b'module CSplashVM [system] { header "splash_vm.h" export * }\n',
            "include/splash_vm.h": b"header",
            "kotlin/SplashVM.jar": b"jar",
            "lib/libsplash_vm.a": b"static library",
            "lib/libsplash_vm.dylib": b"dynamic library",
            "swift/SplashVM.swift": b"wrapper",
        }
        self.manifest = {
            "format": "splash-closed-runtime-v1",
            "target": "darwin-arm64",
            "cABI": 1,
            "closedBytecodeVersion": 1,
            "closedBytecodeProfile": 1,
            "dylibMinimumMacOS": "27.0",
            "source": {"revision": "a" * 40, "worktreeDirty": False},
            "toolchains": {
                "go": "go1.26.3", "clang": "clang", "xcode": "27.2", "macosSDK": "27.2", "swift": "6.4.2",
                "javaVendor": "Eclipse Adoptium", "javaRuntime": "25.0.5.1+2-LTS", "kotlin": "2.4.21",
            },
            "files": {name: hashlib.sha256(data).hexdigest() for name, data in self.payloads.items()},
        }

    def archive(self, extra=None, symlink=None, license_name="LICENSE", compression=ZIP_DEFLATED):
        path = self.root / "runtime.zip"
        files = {**self.payloads, "manifest.json": json.dumps(self.manifest)}
        if extra:
            name, data = extra
            files[name] = data
        with ZipFile(path, "w") as archive:
            for name, data in files.items():
                member = ZipInfo(license_name if name == "LICENSE" else name)
                member.create_system = 3
                member.external_attr = ((stat.S_IFLNK if name == symlink else stat.S_IFREG) | 0o644) << 16
                archive.writestr(member, data, compress_type=compression)
        return path

    def test_extracts_the_exact_inventory(self):
        package = extract_package(self.archive(), self.root / "extracted")
        self.assertEqual({p.relative_to(package).as_posix(): p.read_bytes()
                          for p in package.rglob("*") if p.is_file() and p.name != "manifest.json"}, self.payloads)

    def test_extracts_stored_package(self):
        package = extract_package(self.archive(compression=ZIP_STORED), self.root / "extracted")
        self.assertEqual((package / "LICENSE").read_bytes(), self.payloads["LICENSE"])

    def test_rejects_unsupported_compression_before_extraction(self):
        destination = self.root / "extracted"
        with self.assertRaisesRegex(ValueError, "unsupported compression"):
            extract_package(self.archive(compression=ZIP_BZIP2), destination)
        self.assertFalse(destination.exists())

    def prepare_linux_package(self):
        self.payloads = {
            "LICENSE": b"license",
            "include/splash_vm.h": b"header",
            "kotlin/SplashVM.jar": b"jar",
            "lib/libsplash_vm.so": b"shared library",
        }
        self.manifest.pop("dylibMinimumMacOS")
        self.manifest.update(
            target="linux-arm64",
            soRequiredGLIBC="2.34",
            toolchains={
                "go": "go1.26.3", "cc": "GCC 12", "libc": "glibc 2.36",
                "javaVendor": "Eclipse Adoptium", "javaRuntime": "25.0.5.1+2-LTS", "kotlin": "2.4.21",
            },
            files={name: hashlib.sha256(data).hexdigest() for name, data in self.payloads.items()},
        )

    def test_extracts_linux_inventory(self):
        self.prepare_linux_package()
        package = extract_package(self.archive(), self.root / "extracted", "linux-arm64")
        self.assertEqual((package / "lib/libsplash_vm.so").read_bytes(), self.payloads["lib/libsplash_vm.so"])
        self.assertFalse((package / "swift").exists())

    def test_linux_rejects_macos_target(self):
        with self.assertRaisesRegex(ValueError, "unexpected archive inventory"):
            extract_package(self.archive(), self.root / "extracted", "linux-arm64")

    def test_linux_rejects_changed_library(self):
        self.prepare_linux_package()
        self.payloads["lib/libsplash_vm.so"] = b"altered library"
        with self.assertRaisesRegex(ValueError, "digest mismatch.*libsplash_vm.so"):
            extract_package(self.archive(), self.root / "extracted", "linux-arm64")

    def test_linux_requires_glibc_metadata(self):
        self.prepare_linux_package()
        self.manifest["soRequiredGLIBC"] = "musl"
        with self.assertRaisesRegex(ValueError, "invalid build metadata"):
            extract_package(self.archive(), self.root / "extracted", "linux-arm64")

    def test_rejects_changed_library(self):
        self.payloads["lib/libsplash_vm.dylib"] = b"changed library"
        with self.assertRaisesRegex(ValueError, "digest mismatch.*libsplash_vm.dylib"):
            extract_package(self.archive(), self.root / "extracted")

    def test_rejects_unexpected_members_before_extraction(self):
        with self.assertRaisesRegex(ValueError, "unexpected archive inventory"):
            extract_package(self.archive(("../escaped", b"payload")), self.root / "extracted")
        self.assertFalse((self.root / "extracted").exists())

    def test_rejects_symlink_member_before_extraction(self):
        with self.assertRaisesRegex(ValueError, "regular file.*libsplash_vm.dylib"):
            extract_package(self.archive(symlink="lib/libsplash_vm.dylib"), self.root / "extracted")
        self.assertFalse((self.root / "extracted").exists())

    def test_rejects_nul_in_member_name(self):
        archive = self.archive(license_name="LICENSE!suffix")
        archive.write_bytes(archive.read_bytes().replace(b"LICENSE!suffix", b"LICENSE\0suffix"))
        with self.assertRaisesRegex(ValueError, "unexpected archive inventory"):
            extract_package(archive, self.root / "extracted")

    def test_rejects_missing_build_metadata(self):
        manifest = self.manifest.copy()
        for field in ("source", "toolchains", "dylibMinimumMacOS"):
            with self.subTest(field=field):
                self.manifest = {key: value for key, value in manifest.items() if key != field}
                with self.assertRaisesRegex(ValueError, "invalid build metadata"):
                    extract_package(self.archive(), self.root / field)

    def test_rejects_module_map_outside_package(self):
        name = "include/module.modulemap"
        data = b'module CSplashVM [system] { header "/tmp/header.h" export * }\n'
        self.payloads[name] = data
        self.manifest["files"][name] = hashlib.sha256(data).hexdigest()
        with self.assertRaisesRegex(ValueError, "unexpected Clang module map"):
            extract_package(self.archive(), self.root / "extracted")

    def test_rejects_wrong_abi(self):
        self.manifest["cABI"] = 2
        with self.assertRaisesRegex(ValueError, "unsupported ABI or bytecode profile"):
            extract_package(self.archive(), self.root / "extracted")

    def test_rejects_wrong_target(self):
        self.manifest["target"] = "ios-arm64"
        with self.assertRaisesRegex(ValueError, "package format or target"):
            extract_package(self.archive(), self.root / "extracted")

    def test_rejects_invalid_manifest_shape(self):
        self.manifest = []
        with self.assertRaisesRegex(ValueError, "package format or target"):
            extract_package(self.archive(), self.root / "extracted")

    def test_rejects_oversized_manifest(self):
        self.manifest["padding"] = "x" * (64 * 1024)
        with self.assertRaisesRegex(ValueError, "size limit.*manifest.json"):
            extract_package(self.archive(), self.root / "extracted")


if __name__ == "__main__":
    unittest.main()
