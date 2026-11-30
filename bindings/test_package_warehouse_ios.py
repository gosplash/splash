import json
import plistlib
import stat
import tempfile
import unittest
from pathlib import Path
from zipfile import ZipFile, ZipInfo

from package_runtime import REPO, digests
from package_warehouse_ios import extract_warehouse_ios

SOURCE = "a" * 40
FRAMEWORK = "SplashWarehouse.xcframework"
MODULE_MAP = b'module SplashWarehouseABI { header "splash_warehouse.h" export * }\n'


class WarehouseIOSPackageTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.files = {"LICENSE": b"license"}
        self.slices = []
        for name, variant in (("ios-arm64", {}), ("ios-arm64-simulator", {"SupportedPlatformVariant": "simulator"})):
            prefix = f"{FRAMEWORK}/{name}"
            self.files[f"{prefix}/libsplash_warehouse.a"] = b"!<arch>\n" + name.encode()
            self.files[f"{prefix}/Headers/splash_warehouse.h"] = (REPO / "cmd/splash-cabi/splash_warehouse.h").read_bytes()
            self.files[f"{prefix}/Headers/module.modulemap"] = MODULE_MAP
            self.slices.append({
                "BinaryPath": "libsplash_warehouse.a", "HeadersPath": "Headers", "LibraryIdentifier": name,
                "LibraryPath": "libsplash_warehouse.a", "SupportedArchitectures": ["arm64"],
                "SupportedPlatform": "ios", **variant,
            })

    def archive(self, *, changes=None, tampered=None, unexpected=None):
        files = {
            **self.files,
            f"{FRAMEWORK}/Info.plist": plistlib.dumps({
                "AvailableLibraries": self.slices, "CFBundlePackageType": "XFWK", "XCFrameworkFormatVersion": "1.0",
            }),
        }
        manifest = {
            "format": "splash-warehouse-ios-xcframework-v1", "target": "ios-arm64",
            "warehouseCABI": 1, "bytecodeVersion": 1, "bytecodeProfile": 3, "minimumIOS": "15.0",
            "source": {"revision": SOURCE, "worktreeDirty": False},
            "toolchains": {"go": "go version go1.26.3 darwin/arm64", "xcode": "Xcode 27.2",
                           "iphoneosSDK": "27.2", "iphonesimulatorSDK": "27.2"},
            "files": digests(files),
        }
        manifest.update(changes or {})
        files["manifest.json"] = json.dumps(manifest).encode()
        if unexpected is not None:
            files[unexpected] = b"unexpected"
        path = self.root / "package.zip"
        with ZipFile(path, "w") as archive:
            for name, data in files.items():
                member = ZipInfo(name)
                member.create_system = 3
                member.external_attr = (stat.S_IFREG | 0o644) << 16
                archive.writestr(member, b"changed" if name == tampered else data)
        return path

    def test_extracts_both_exact_slices(self):
        output = self.root / "output"
        self.assertEqual(extract_warehouse_ios(self.archive(), output, SOURCE), output)
        for name, data in self.files.items():
            self.assertEqual((output / name).read_bytes(), data)

    def test_rejects_changed_member_and_wrong_pin_before_extraction(self):
        output = self.root / "output"
        library = f"{FRAMEWORK}/ios-arm64/libsplash_warehouse.a"
        with self.assertRaises(ValueError):
            extract_warehouse_ios(self.archive(tampered=library), output, SOURCE)
        with self.assertRaises(ValueError):
            extract_warehouse_ios(self.archive(), output, "b" * 40)
        self.assertFalse(output.exists())

    def test_rejects_dirty_source_and_wrong_profile(self):
        output = self.root / "output"
        for changes in ({"source": {"revision": SOURCE, "worktreeDirty": True}}, {"bytecodeProfile": 1},
                        {"warehouseCABI": True}, {"target": "darwin-arm64"}):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                extract_warehouse_ios(self.archive(changes=changes), output, SOURCE)
        self.assertFalse(output.exists())

    def test_rejects_mislabeled_slice(self):
        self.slices[1].pop("SupportedPlatformVariant")
        with self.assertRaises(ValueError):
            extract_warehouse_ios(self.archive(), self.root / "output", SOURCE)

    def test_rejects_modified_module_map_even_with_matching_digest(self):
        file = f"{FRAMEWORK}/ios-arm64-simulator/Headers/module.modulemap"
        self.files[file] = b'module SplashWarehouseABI { header "/tmp/other.h" export * }\n'
        with self.assertRaises(ValueError):
            extract_warehouse_ios(self.archive(), self.root / "output", SOURCE)

    def test_rejects_unexpected_directory_member(self):
        output = self.root / "output"
        with self.assertRaises(ValueError):
            extract_warehouse_ios(self.archive(unexpected=f"{FRAMEWORK}/extra"), output, SOURCE)
        self.assertFalse(output.exists())


if __name__ == "__main__":
    unittest.main()
