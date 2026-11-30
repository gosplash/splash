import json
import stat
import tempfile
import unittest
from pathlib import Path
from zipfile import ZipFile, ZipInfo

from package_runtime import digests, extract_package
from package_warehouse import extract_warehouse


class WarehousePackageTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.revision = "a" * 40

    def archive(self, target, *, manifest_updates=None, tampered_member=None):
        files = {
            "LICENSE": b"license",
            "include/splash_warehouse.h": b"header",
            "kotlin/SplashWarehouse.jar": b"binding",
        }
        toolchains = {
            "go": "go1.26.3", "javaVendor": "Eclipse Adoptium", "javaRuntime": "25.0.5.1+2-LTS",
            "kotlin": "2.4.21",
        }
        if target == "darwin-arm64":
            files.update({
                "include/module.modulemap": b'module SplashWarehouseABI { header "splash_warehouse.h" export * }\n',
                "lib/libsplash_warehouse.a": b"archive",
                "lib/libsplash_warehouse.dylib": b"shared library",
            })
            compatibility = {"dylibMinimumMacOS": "27.0"}
            toolchains.update(clang="clang", xcode="27.2", macosSDK="27.2", swift="6.4.2")
        else:
            files["lib/libsplash_warehouse.so"] = b"shared library"
            compatibility = {"soRequiredGLIBC": "2.34"}
            toolchains.update(cc="gcc", libc="glibc 2.36")
        manifest = {
            "format": "splash-warehouse-runtime-v1", "target": target, "warehouseCABI": 1,
            "bytecodeVersion": 1, "bytecodeProfile": 3,
            "source": {"revision": self.revision, "worktreeDirty": False},
            "toolchains": toolchains, **compatibility, "files": digests(files),
        }
        manifest.update(manifest_updates or {})
        path = self.root / "warehouse.zip"
        with ZipFile(path, "w") as archive:
            for name, data in {**files, "manifest.json": json.dumps(manifest)}.items():
                member = ZipInfo(name)
                member.create_system = 3
                member.external_attr = (stat.S_IFREG | 0o644) << 16
                archive.writestr(member, b"changed" if name == tampered_member else data)
        return path

    def test_exact_inventory_on_both_targets(self):
        for target, suffix in (("darwin-arm64", ".dylib"), ("linux-arm64", ".so")):
            with self.subTest(target=target):
                directory = self.root / target
                package = extract_warehouse(self.archive(target), directory, target, self.revision)
                self.assertEqual((package / f"lib/libsplash_warehouse{suffix}").read_bytes(), b"shared library")
                self.assertEqual((package / "kotlin/SplashWarehouse.jar").read_bytes(), b"binding")
                self.assertEqual((package / "include/splash_warehouse.h").read_bytes(), b"header")
                self.assertEqual((package / "lib/libsplash_warehouse.a").exists(), target == "darwin-arm64")

    def test_rejects_wrong_or_dirty_source_before_extraction(self):
        directory = self.root / "extracted"
        for source in (
            {"revision": "b" * 40, "worktreeDirty": False},
            {"revision": self.revision, "worktreeDirty": True},
        ):
            with self.subTest(source=source), self.assertRaisesRegex(ValueError, "approved source"):
                extract_warehouse(self.archive("linux-arm64", manifest_updates={"source": source}),
                                  directory, "linux-arm64", self.revision)
            self.assertFalse(directory.exists())

    def test_rejects_non_commit_source_pin(self):
        with self.assertRaisesRegex(ValueError, "full.*commit"):
            extract_warehouse(self.archive("linux-arm64"), self.root / "extracted", "linux-arm64", "master")

    def test_rejects_wrong_abi_profile_or_closed_format(self):
        directory = self.root / "extracted"
        for updates in ({"warehouseCABI": 2}, {"bytecodeProfile": 1}, {"format": "splash-closed-runtime-v1"}):
            with self.subTest(updates=updates), self.assertRaises(ValueError):
                extract_warehouse(self.archive("linux-arm64", manifest_updates=updates),
                                  directory, "linux-arm64", self.revision)
            self.assertFalse(directory.exists())

    def test_closed_reader_rejects_governed_archive(self):
        with self.assertRaisesRegex(ValueError, "unexpected archive inventory"):
            extract_package(self.archive("darwin-arm64"), self.root / "closed", "darwin-arm64")

    def test_rejects_tampered_binding_before_extraction(self):
        directory = self.root / "extracted"
        with self.assertRaisesRegex(ValueError, "digest mismatch.*SplashWarehouse.jar"):
            extract_warehouse(self.archive("linux-arm64", tampered_member="kotlin/SplashWarehouse.jar"),
                              directory, "linux-arm64", self.revision)
        self.assertFalse(directory.exists())


if __name__ == "__main__":
    unittest.main()
