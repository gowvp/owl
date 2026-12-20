"""Packaging checks independent of the host architecture."""
import struct
import os
import hashlib
import io
import plistlib
import zipfile
import unittest
from types import SimpleNamespace
from unittest.mock import patch
from pathlib import Path
from tempfile import TemporaryDirectory

import build


class PlayerBundleTests(unittest.TestCase):
    def test_owl_sdk_requires_digest_and_keeps_sdl(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            sdk = root / "libmpv-0.41.0-windows-x86_64-lgpl-owl.zip"
            dest = root / "player"
            dest.mkdir()
            with zipfile.ZipFile(sdk, "w") as z:
                z.writestr("sdk/bin/libmpv-2.dll", b"playback")
                z.writestr("sdk/licenses/mpv.txt", b"notices")

            def sdl(repo, tag, filename, archive):
                self.assertEqual(repo, "libsdl-org/SDL")
                with zipfile.ZipFile(archive, "w") as z:
                    z.writestr("SDL2.dll", b"SDL2")
                return {"asset": filename}

            args = SimpleNamespace(mpv_dir=root, mpv_sha256="0" * 64)
            with self.assertRaisesRegex(ValueError, "SHA256"):
                build.download_player_runtime(args, root, dest, "windows", "amd64")
            args.mpv_sha256 = hashlib.sha256(sdk.read_bytes()).hexdigest()
            with patch.object(build, "release_asset", side_effect=sdl):
                source = build.download_player_runtime(args, root, dest, "windows", "amd64")
            self.assertEqual(source["mpv"]["digest"], "sha256:" + args.mpv_sha256)
            self.assertEqual((dest / "libmpv-2.dll").read_bytes(), b"playback")
            self.assertEqual((dest / "SDL2.dll").read_bytes(), b"SDL2")
            self.assertTrue((dest / "licenses/libmpv/mpv.txt").is_file())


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

    def test_zlm_windows_crt_only(self):
        import lief

        def pe(*dependencies, delayed=()):
            return SimpleNamespace(
                imports=[SimpleNamespace(name=name) for name in dependencies],
                delay_imports=[SimpleNamespace(name=name) for name in delayed])

        required = {"msvcp140.dll", "vcruntime140.dll", "vcruntime140_1.dll"}
        with patch.object(lief.PE, "parse", return_value=pe(
                "KERNEL32.dll", "MSVCP140.dll", "VCRUNTIME140.dll",
                delayed=("VCRUNTIME140_1.dll",))):
            self.assertEqual(build.verify_zlm_static(Path("MediaServer.exe"), "windows", "amd64"), required)
        for dep in ("libcrypto-3-x64.dll", "avcodec-63.dll", "vulkan-1.dll", "msvcp140d.dll"):
            with self.subTest(dep=dep):
                with patch.object(lief.PE, "parse", return_value=pe("MSVCP140.dll", dep)):
                    with self.assertRaisesRegex(ValueError, "non-system shared libraries"):
                        build.verify_zlm_static(Path("MediaServer.exe"), "windows", "amd64")

    def test_copy_msvc_runtime_closure(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            crt = root / "14.44.35112" / "x64" / "Microsoft.VC143.CRT"
            crt.mkdir(parents=True)
            output = root / "zlm"
            output.mkdir()
            names = ("msvcp140.dll", "vcruntime140.dll", "vcruntime140_1.dll")
            for name in names:
                (crt / name).write_bytes(name.encode())
            (crt / "libssl.dll").write_bytes(b"must not be copied")

            def dependencies(path, goos, arch):
                return {"vcruntime140.dll", "vcruntime140_1.dll"} if path.name == "msvcp140.dll" else set()

            with patch.dict(os.environ, {"OWL_MSVC_REDIST_DIR": str(crt)}):
                with patch.object(build, "validate_binary") as validate:
                    with patch.object(build, "verify_zlm_static", side_effect=dependencies):
                        result = build.copy_msvc_runtime(output, {"msvcp140.dll"})
            self.assertEqual(validate.call_count, 3)
            self.assertEqual(set(result["files"]), set(names))
            self.assertEqual(result["version"], "14.44.35112")
            self.assertEqual(set(p.name for p in output.iterdir()), set(names))
            for name in names:
                self.assertEqual(result["files"][name], hashlib.sha256(name.encode()).hexdigest())

    def test_copy_licenses_without_api(self):
        with TemporaryDirectory() as directory:
            dest = Path(directory) / "licenses"
            def fetch(*args):
                self.assertTrue(any(str(x).startswith("https://raw.githubusercontent.com/") for x in args))
                Path(args[-1]).write_text("license", encoding="utf-8")
            with patch.object(build, "get_json", side_effect=AssertionError("unexpected API call")):
                with patch.object(build, "run", side_effect=fetch):
                    build.copy_licenses(dest, {"commit": "deadbeef"})
            self.assertEqual(len(list(dest.iterdir())), 5)

    def test_distribution_docs_collected_for_embedding(self):
        files = {"README.md": "readme", "LICENSE": "root notice",
                 "analysis/REAME.md": "typo readme",
                 "sources.json": "obsolete manifest",
                 "player/licenses/SDL2/LICENSE": "SDL notice",
                 "player/licenses/libmpv/manifest.txt": "build manifest",
                 "www/assets/LICENSE.txt": "web notice",
                 "www/index.html": "<html></html>",
                 "zlm/MediaServer": "runtime"}
        with TemporaryDirectory() as directory:
            root = Path(directory)
            package = root / "package"
            package.mkdir()
            for name, data in files.items():
                path = package / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(data, encoding="utf-8")

            def notices(dest, source):
                dest.mkdir()
                (dest / "upstream.txt").write_text("upstream notice", encoding="utf-8")

            with patch.object(build, "copy_licenses", side_effect=notices):
                data = build.collect_notices(package, root, {}, {}, {}).decode("utf-8")
            names = {p.relative_to(package).as_posix() for p in package.rglob("*") if p.is_file()}
            self.assertEqual(names, {"www/index.html", "zlm/MediaServer"})
            build.assert_clean_package(package)
            for notice in ("root notice", "SDL notice", "build manifest", "web notice",
                           "upstream notice", "MIT License"):
                self.assertIn(notice, data)
            self.assertNotIn("obsolete manifest", data)

    def test_desktop_distribution_excludes_python(self):
        with TemporaryDirectory() as directory:
            package = Path(directory)
            analysis = package / "analysis"
            analysis.mkdir()
            build.assert_clean_package(package)  # Legacy portable update entry.
            (analysis / "main.py").write_text("", encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "Unexpected Python source"):
                build.assert_clean_package(package)

    def test_create_macos_icon(self):
        from PIL import Image
        with TemporaryDirectory() as directory:
            root = Path(directory)
            www = root / "www"
            logo = www / "assets" / "imgs"
            logo.mkdir(parents=True)
            # Exercise fallback favicon and high-resolution upstream artwork.
            Image.new("RGBA", (64, 64), "red").save(www / "favicon.ico")
            Image.new("RGBA", (256, 256), "blue").save(logo / "logo.avif")
            png_data, ico = build.create_icons(www, root, "darwin", root)
            self.assertIsNone(ico)
            self.assertFalse((root / "icon.png").exists())
            with Image.open(io.BytesIO(png_data)) as png:
                self.assertEqual(png.size, (256, 256))
            win_png, win_ico = build.create_icons(www, root, "windows", root)
            self.assertEqual(win_png, png_data)
            with Image.open(win_ico) as ico_image:
                self.assertIn((256, 256), ico_image.ico.sizes())
            with Image.open(root / "owl.icns") as icns:
                self.assertEqual(icns.format, "ICNS")
                self.assertEqual(icns.size, (1024, 1024))
                self.assertGreater(icns.convert("RGB").getpixel((512, 512))[2], 240)
            with (build.ROOT / "desktop" / "Info.plist").open("rb") as f:
                plist = plistlib.load(f)
            self.assertEqual(plist["CFBundleName"], "owl")
            self.assertEqual(plist["CFBundleExecutable"], "owl")
            self.assertEqual(plist["CFBundleIconFile"], "owl.icns")


if __name__ == "__main__":
    unittest.main()
