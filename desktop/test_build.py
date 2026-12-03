"""Packaging checks independent of the host architecture."""
import struct
import zipfile
import unittest
from types import SimpleNamespace
from unittest.mock import patch
from pathlib import Path
from tempfile import TemporaryDirectory

import build


class PlayerBundleTests(unittest.TestCase):
    def test_download_release_www_unchanged(self):
        files = {"www/index.html": b"<html>official release</html>",
                 "www/assets/test.js": b"console.log('unchanged')",
                 "www/favicon.ico": b"icon"}
        with TemporaryDirectory() as directory:
            root = Path(directory)
            assets = root / "assets"
            assets.mkdir()

            def release_asset(repo, tag, filename, dest):
                self.assertEqual((repo, tag, filename), (build.WEB_REPO, "latest", "www.zip"))
                with zipfile.ZipFile(dest, "w") as zip_file:
                    for name, data in files.items():
                        zip_file.writestr(name, data)
                return {"asset": "www.zip"}

            with patch.object(build, "release_asset", side_effect=release_asset):
                source = build.download_web_frontend(SimpleNamespace(web_tag=None), root, assets)
            self.assertEqual(source, {"asset": "www.zip"})
            for name, data in files.items():
                self.assertEqual((assets / name).read_bytes(), data)

    def test_thin_macos_arm64(self):
        arm = struct.pack("<II", 0xfeedfacf, 0x100000c) + bytes(24)
        intel = struct.pack("<II", 0xfeedfacf, 0x1000007) + bytes(24)
        fat = struct.pack(">II", 0xcafebabe, 2)
        fat += struct.pack(">IIIII", 0x1000007, 0, 48, len(intel), 0)
        fat += struct.pack(">IIIII", 0x100000c, 0, 80, len(arm), 0)
        fat += intel + arm
        self.assertEqual(build.thin_macos_arm64(fat), arm)
        self.assertEqual(build.thin_macos_arm64(arm), arm)
        with self.assertRaises(ValueError):
            build.thin_macos_arm64(intel)
        with self.assertRaises(ValueError):
            build.thin_macos_arm64(fat[:-1])

    def test_missing_runtime_rejected(self):
        with TemporaryDirectory() as directory:
            for goos, arch in build.TARGETS:
                with self.subTest(goos=goos, arch=arch):
                    with self.assertRaisesRegex(ValueError, "player bundle missing"):
                        build.verify_player_runtime(Path(directory), goos, arch)

    def test_zlm_rejects_non_system_macos_dependencies(self):
        import lief

        def mach_o(*dependencies):
            binary = SimpleNamespace(libraries=[
                SimpleNamespace(command=lief.MachO.LoadCommand.TYPE.LOAD_DYLIB, name=name)
                for name in dependencies
            ])

            class FatBinary:
                def __len__(self):
                    return 1

                def at(self, index):
                    return binary

            return FatBinary()

        path = Path("MediaServer")
        with patch.object(lief.MachO, "parse", return_value=mach_o("/usr/lib/libSystem.B.dylib")):
            build.verify_zlm_static(path, "darwin", "arm64")
        for dep in ("/opt/homebrew/opt/openssl/lib/libssl.3.dylib", "@rpath/libsrtp2.dylib"):
            with self.subTest(dep=dep):
                with patch.object(lief.MachO, "parse", return_value=mach_o("/usr/lib/libSystem.B.dylib", dep)):
                    with self.assertRaisesRegex(ValueError, "non-system shared libraries"):
                        build.verify_zlm_static(path, "darwin", "arm64")


if __name__ == "__main__":
    unittest.main()
