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

            # Verify the legacy fallback independently of the real checkout's
            # release tag and the surrounding CI release environment.
            with (patch.dict(os.environ, {"OWL_BUILD_VERSION": "v1.6.8"}),
                  patch.object(build, "release_asset", side_effect=release_asset),
                  patch.object(build, "pinned_web_asset", side_effect=AssertionError("legacy fallback must not use a pin"))):
                source = build.download_web_frontend(SimpleNamespace(web_tag=None), root, assets)
            self.assertEqual(source, {"asset": "www.zip"})
            for name, data in files.items():
                self.assertEqual((assets / name).read_bytes(), data)

    def test_backend_only_release_reuses_verified_web(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            assets = root / "assets"
            assets.mkdir()

            def pinned(tag, archive):
                self.assertEqual(tag, "v1.6.12")
                with zipfile.ZipFile(archive, "w") as package:
                    package.writestr("www/index.html", "verified")
                    package.writestr("www/favicon.ico", "icon")
                return {"tag": tag}

            with (patch.dict(os.environ, {"OWL_BUILD_VERSION": "v1.6.13"}),
                  patch.object(build, "pinned_web_asset", side_effect=pinned)):
                with self.assertRaisesRegex(ValueError, "requires its exact"):
                    build.download_web_frontend(SimpleNamespace(web_tag="latest"), root, assets)
                self.assertEqual(build.download_web_frontend(SimpleNamespace(web_tag=None), root, assets),
                                 {"tag": "v1.6.12"})

    def test_pinned_web_release_fail_closed(self):
        tag = "v1.6.12"
        sha = "1" * 40
        url = f"https://github.com/{build.WEB_REPO}/releases/download/{tag}/www.zip"
        fixture = io.BytesIO()
        with zipfile.ZipFile(fixture, "w") as archive:
            archive.writestr("www/index.html", "reviewed")
            archive.writestr("www/favicon.ico", "icon")
        archive_bytes = fixture.getvalue()
        digest = hashlib.sha256(archive_bytes).hexdigest()
        pin = {"commit": sha, "sha256": digest}
        release = {"tag_name": tag, "body": f"提交 {sha}", "draft": False,
                   "prerelease": False, "assets": [{"name": "www.zip",
                   "digest": "sha256:" + digest, "state": "uploaded",
                   "browser_download_url": url}]}
        with TemporaryDirectory() as directory:
            root = Path(directory)
            with patch.dict(os.environ, {"OWL_BUILD_VERSION": tag}), patch.object(build, "WEB_RELEASE_PINS", {}):
                with self.assertRaisesRegex(ValueError, "requires its exact"):
                    build.download_web_frontend(SimpleNamespace(web_tag="latest"), root, root)
                with self.assertRaisesRegex(ValueError, "missing exact"):
                    build.download_web_frontend(SimpleNamespace(web_tag=None), root, root)
            with patch.object(build, "WEB_RELEASE_PINS", {tag: pin}):
                for name, commit, actual_release, data, expected in [
                    ("wrong tag commit", {"sha": "2" * 40}, release, archive_bytes, "pinned commit"),
                    ("wrong workflow commit", {"sha": sha}, release | {"body": "wrong"}, archive_bytes, "workflow commit"),
                    ("draft", {"sha": sha}, release | {"draft": True}, archive_bytes, "not published"),
                    ("wrong digest metadata", {"sha": sha}, release | {"assets": [release["assets"][0] | {"digest": "sha256:" + "2" * 64}]}, archive_bytes, "digest differs"),
                    ("wrong URL", {"sha": sha}, release | {"assets": [release["assets"][0] | {"browser_download_url": "https://example.com/www.zip"}]}, archive_bytes, "unexpected Web release asset URL"),
                    ("wrong bytes", {"sha": sha}, release, b"tampered", "SHA256 mismatch"),
                    ("success", {"sha": sha}, release, archive_bytes, None),
                ]:
                    with self.subTest(name=name):
                        def fetch(*args):
                            Path(args[-1]).write_bytes(data)
                        with patch.object(build, "get_json", side_effect=[commit, actual_release]), patch.object(build, "run", side_effect=fetch):
                            if expected:
                                with self.assertRaisesRegex(ValueError, expected):
                                    build.pinned_web_asset(tag, root / "www.zip")
                            else:
                                source = build.pinned_web_asset(tag, root / "www.zip")
                                self.assertEqual(source["commit"], sha)
                                self.assertEqual(source["digest"], "sha256:" + digest)
                                self.assertEqual((root / "www.zip").read_bytes(), archive_bytes)

            # Production packaging takes the exact version path without using
            # the moving latest artifact, and preserves the downloaded bytes.
            assets = root / "assets"
            assets.mkdir()
            with (patch.dict(os.environ, {"OWL_BUILD_VERSION": tag, "OWL_WEB_TAG": tag}),
                  patch.object(build, "WEB_RELEASE_PINS", {tag: pin}),
                  patch.object(build, "get_json", side_effect=[{"sha": sha}, release]),
                  patch.object(build, "run", side_effect=lambda *args: Path(args[-1]).write_bytes(archive_bytes)),
                  patch.object(build, "release_asset", side_effect=AssertionError("pinned release must not use latest"))):
                source = build.download_web_frontend(SimpleNamespace(web_tag=tag), root, assets)
            self.assertEqual(source, {"repo": build.WEB_REPO, "tag": tag, "asset": "www.zip",
                                      "digest": "sha256:" + digest, "commit": sha})
            self.assertEqual((assets / "www/index.html").read_text(), "reviewed")
            self.assertEqual((assets / "www/favicon.ico").read_text(), "icon")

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

    def test_copy_licenses_without_api(self):
        with TemporaryDirectory() as directory:
            dest = Path(directory) / "licenses"
            def fetch(*args):
                self.assertTrue(any(str(x).startswith("https://raw.githubusercontent.com/") for x in args))
                Path(args[-1]).write_text("license", encoding="utf-8")
            with patch.object(build, "get_json", side_effect=AssertionError("unexpected API call")):
                with patch.object(build, "run", side_effect=fetch):
                    build.copy_licenses(dest)
            self.assertEqual(len(list(dest.iterdir())), 4)

    def test_distribution_docs_collected_for_embedding(self):
        files = {"README.md": "readme", "LICENSE": "root notice",
                 "analysis/REAME.md": "typo readme",
                 "sources.json": "obsolete manifest",
                 "player/licenses/SDL2/LICENSE": "SDL notice",
                 "player/licenses/libmpv/manifest.txt": "build manifest",
                 "www/assets/LICENSE.txt": "web notice",
                 "www/index.html": "<html></html>",
                 "zlm/ffmpeg-snap": "runtime"}
        with TemporaryDirectory() as directory:
            root = Path(directory)
            package = root / "package"
            package.mkdir()
            for name, data in files.items():
                path = package / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(data, encoding="utf-8")

            def notices(dest):
                dest.mkdir()
                (dest / "upstream.txt").write_text("upstream notice", encoding="utf-8")

            with patch.object(build, "copy_licenses", side_effect=notices):
                data = build.collect_notices(package, root, {}, {}).decode("utf-8")
            names = {p.relative_to(package).as_posix() for p in package.rglob("*") if p.is_file()}
            self.assertEqual(names, {"www/index.html", "zlm/ffmpeg-snap"})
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

    @unittest.skipUnless(os.name == "posix", "POSIX compatibility probe")
    def test_legacy_update_probe(self):
        with TemporaryDirectory() as directory:
            assets = Path(directory)
            (assets / "zlm").mkdir()
            probe = build.copy_legacy_update_probe(assets, "darwin")
            self.assertEqual(probe.relative_to(assets).as_posix(), "zlm/MediaServer")
            self.assertLess(probe.stat().st_size, 1024)
            build.verify_legacy_update_probe(probe)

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
