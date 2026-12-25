#!/usr/bin/env python3
"""Package Owl with its embedded Go-ZLM engine and published Web assets."""
import argparse
import base64
import io
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import queue
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
import threading
import zipfile

ROOT = Path(__file__).resolve().parent.parent
TARGETS = {("windows", "amd64"), ("linux", "amd64"), ("linux", "arm64"), ("darwin", "arm64")}
WEB_REPO = "gowvp/gb28181_web"
MPV_REPO = "jason-yau/mpv-prebuilt"
MPV_TAG = "20260906162952"
SDL_VERSION = "2.32.10"


def is_player_library(path):
    return path.is_file() and (path.suffix.lower() in (".dll", ".dylib")
                               or bool(re.search(r"\.so(?:\.|$)", path.name)))



def run(*args, **kwargs):
    subprocess.run(args, check=True, **kwargs)


def get_json(path, token=None):
    # Release runners share anonymous GitHub API rate limits. The repository
    # token can read public metadata, but not cross-repo Actions archives.
    metadata_token = token or os.getenv("OWL_GITHUB_TOKEN")
    credentials = [metadata_token, None] if metadata_token and not token else [token]
    for credential in credentials:
        args = ["curl", "--fail", "--silent", "--show-error", "--retry", "2",
                "-H", "Accept: application/vnd.github+json"]
        if credential:
            args += ["-H", f"Authorization: Bearer {credential}"]
        try:
            return json.loads(subprocess.check_output(
                args + ["https://api.github.com/" + path], stderr=subprocess.PIPE))
        except subprocess.CalledProcessError:
            continue
    raise RuntimeError(f"GitHub metadata request failed: {path}")


def download(url, dest, digest, token=None):
    if not digest or not re.fullmatch(r"(?:sha256:)?[0-9a-fA-F]{64}", digest):
        raise ValueError(f"missing SHA256 for {url}")
    args = ["curl", "--fail", "--silent", "--show-error", "--location", "--retry", "2"]
    if token:
        args += ["-H", f"Authorization: Bearer {token}"]
    try:
        run(*args, url, "-o", str(dest))
    except subprocess.CalledProcessError:
        raise RuntimeError(f"download failed: {url}") from None
    with dest.open("rb") as file:
        actual = hashlib.file_digest(file, "sha256").hexdigest()
    if actual != digest.removeprefix("sha256:").lower():
        dest.unlink()
        raise ValueError(f"SHA256 mismatch for {url}: {actual}")


def release_asset(repo, tag, filename, dest):
    release = get_json(f"repos/{repo}/releases/{'tags/' + tag if tag else 'latest'}")
    asset = next(a for a in release["assets"] if a["name"] == filename)
    download(asset["browser_download_url"], dest, asset.get("digest"))
    return {"repo": repo, "tag": release["tag_name"], "asset": filename,
            "digest": asset["digest"]}


def patch_web_frontend(www):
    """Fix upstream WebRTC player stale retry / duplicate play causing channel cross-talk.

    The upstream bundle starts a new async play loop on every play() call without
    invalidating the previous loop. Switching channels quickly leaves the old
    loop retrying the old stream, whose ontrack handler then overwrites the shared
    <video> with the previous channel. It also invokes play() twice on open via
    both the success callback and the link effect. Patch both until upstream fixes.
    """
    patched = 0
    for file in sorted((www / "assets").glob("*.js")):
        text = file.read_text(encoding="utf-8")
        if "WebRTCPlayer ~ play ~ link:" not in text:
            continue
        replacements = [
            (
                "function Qu({ref:e,onTrackReady:t,onPlayFailed:n}){let r=(0,U.useRef)(null),i=(0,U.useRef)(null),a=(0,U.useRef)(null),o=(0,U.useRef)(null),[s,c]=(0,U.useState)(null);",
                "function Qu({ref:e,onTrackReady:t,onPlayFailed:n}){let r=(0,U.useRef)(null),i=(0,U.useRef)(null),a=(0,U.useRef)(null),o=(0,U.useRef)(null),[s,c]=(0,U.useState)(null);let zzGen=(0,U.useRef)(0);",
            ),
            (
                "let l=(0,U.useCallback)(()=>{if(o.current&&=",
                "let l=(0,U.useCallback)(()=>{zzGen.current++;if(o.current&&=",
            ),
            (
                "u=(0,U.useCallback)((e,n,s)=>{if(a.current?.abort(),a.current=null,i.current){try{i.current.close()}catch{}i.current=null}return new Promise((c,l)=>{let u=new RTCPeerConnection;i.current=u;",
                "u=(0,U.useCallback)((e,n,s)=>{if(a.current?.abort(),a.current=null,i.current){try{i.current.close()}catch{}i.current=null}let zzGenNow=zzGen.current;return new Promise((c,l)=>{let u=new RTCPeerConnection;i.current=u;",
            ),
            (
                "u.ontrack=e=>{Gu.info(`WebRTCPlayer ~ attempt ${n} ontrack:`,e.track.kind);",
                "u.ontrack=e=>{if(zzGen.current!==zzGenNow){try{u.close()}catch{}return}Gu.info(`WebRTCPlayer ~ attempt ${n} ontrack:`,e.track.kind);",
            ),
            (
                "o.current=setTimeout(()=>{if(i.current===u&&!r.current?.srcObject){",
                "o.current=setTimeout(()=>{if(zzGen.current===zzGenNow&&i.current===u&&!r.current?.srcObject){",
            ),
            (
                "await u.setLocalDescription(t),await Zu(u);let r=u.localDescription?.sdp||t.sdp||``;",
                "await u.setLocalDescription(t),await Zu(u);if(zzGen.current!==zzGenNow)throw Error(`superseded`);let r=u.localDescription?.sdp||t.sdp||``;",
            ),
            (
                "}finally{clearTimeout(o)}if(!c.ok)throw Error(`signaling http ${c.status}`);",
                "}finally{clearTimeout(o)}if(zzGen.current!==zzGenNow)throw Error(`superseded`);if(!c.ok)throw Error(`signaling http ${c.status}`);",
            ),
            (
                "d=(0,U.useCallback)(async e=>{Gu.info(`WebRTCPlayer ~ play ~ link:`,e),l(),c(null);let t=Xu(e);if(!t){c(Ku);return}for(let e=1;e<=qu;e++){let n=e===qu?Yu:Ju;try{if(await u(t,e,n)){Gu.info(`WebRTCPlayer ~ attempt ${e} succeeded`);return}Gu.warn(`WebRTCPlayer ~ attempt ${e}/${qu} timed out, ${e<qu?`retrying...`:`giving up`}`)}catch(t){if(Gu.error(`WebRTCPlayer ~ attempt ${e}/${qu} error:`,t),e>=qu)break;Gu.info(`WebRTCPlayer ~ retrying after error...`)}}Gu.error(`WebRTCPlayer ~ all ${qu} attempts failed`),l(),c(Ku)},[l,u]);",
                "d=(0,U.useCallback)(async e=>{Gu.info(`WebRTCPlayer ~ play ~ link:`,e),l(),c(null);let zzPlayId=zzGen.current,t=Xu(e);if(!t){c(Ku);return}for(let e=1;e<=qu;e++){if(zzGen.current!==zzPlayId)return;let n=e===qu?Yu:Ju;try{if(await u(t,e,n)){if(zzGen.current!==zzPlayId)return;Gu.info(`WebRTCPlayer ~ attempt ${e} succeeded`);return}if(zzGen.current!==zzPlayId)return;Gu.warn(`WebRTCPlayer ~ attempt ${e}/${qu} timed out, ${e<qu?`retrying...`:`giving up`}`)}catch(t){if(zzGen.current!==zzPlayId)return;if(Gu.error(`WebRTCPlayer ~ attempt ${e}/${qu} error:`,t),e>=qu)break;Gu.info(`WebRTCPlayer ~ retrying after error...`)}}if(zzGen.current!==zzPlayId)return;Gu.error(`WebRTCPlayer ~ all ${qu} attempts failed`),l(),c(Ku)},[l,u]);",
            ),
            (
                "oe(o),M(o===a?.webrtc?`WebRTC`:`WS-FLV`),ie.current?.play(o),i&&r!==void 0&&",
                "oe(o),M(o===a?.webrtc?`WebRTC`:`WS-FLV`),i&&r!==void 0&&",
            ),
            (
                "open(e,t){if(console.log(`打开播放详情，ID:`,e.id),y.current=e.id,",
                "open(e,t){if(console.log(`打开播放详情，ID:`,e.id),ie.current?.destroy(),oe(``),y.current=e.id,",
            ),
            (
                "le=(0,U.useCallback)(e=>{if(y.current=e.id,",
                "le=(0,U.useCallback)(e=>{ie.current?.destroy(),oe(``);if(y.current=e.id,",
            ),
        ]
        for old, new in replacements:
            if text.count(old) != 1:
                raise RuntimeError(f"unsupported web frontend bundle, patch target missing: {old[:72]}")
            text = text.replace(old, new, 1)
        file.write_text(text, encoding="utf-8")
        # 换文件名规避浏览器对同哈希入口脚本的长期缓存。
        fixed = file if file.stem.endswith("-owlfix") else file.with_name(file.stem + "-owlfix.js")
        if fixed != file:
            file.rename(fixed)
            index = www / "index.html"
            if index.is_file():
                html = index.read_text(encoding="utf-8")
                html = html.replace(f"/web/assets/{file.name}", f"/web/assets/{fixed.name}")
                index.write_text(html, encoding="utf-8")
        patched += 1
    if patched != 1:
        raise RuntimeError(f"expected one web frontend bundle with WebRTCPlayer, patched {patched}")


def download_web_frontend(args, tmp, assets):
    """Reuse the upstream Release www.zip; only apply the local WebRTC player fix."""
    archive = tmp / "www.zip"
    source = release_asset(WEB_REPO, args.web_tag or "latest", "www.zip", archive)
    stage = tmp / "web"
    unpack(archive, stage)
    www = stage / "www"
    if not (www / "index.html").is_file() or not (www / "favicon.ico").is_file():
        raise ValueError("web release must contain www/index.html and www/favicon.ico")
    target = assets / "www"
    if target.exists():
        shutil.rmtree(target)
    shutil.copytree(www, target)
    patch_web_frontend(target)
    return source


def thin_macos_arm64(data):
    """Extract the unchanged ARM64 slice (including its signature) from a universal dylib."""
    magic = data[:4]
    if magic == b"\xcf\xfa\xed\xfe":
        if len(data) >= 32 and struct.unpack_from("<I", data, 4)[0] == 0x100000c:
            return data
        raise ValueError("SDL2 Mach-O is not ARM64")
    formats = {b"\xca\xfe\xba\xbe": ">IIIII", b"\xca\xfe\xba\xbf": ">IIQQII"}
    if magic not in formats or len(data) < 8:
        raise ValueError("expected universal SDL2 Mach-O")
    fmt = formats[magic]
    count = struct.unpack_from(">I", data, 4)[0]
    size = struct.calcsize(fmt)
    if 8 + count * size > len(data):
        raise ValueError("invalid universal Mach-O header")
    for index in range(count):
        cpu, _, offset, length, *_ = struct.unpack_from(fmt, data, 8 + index * size)
        if cpu == 0x100000c and offset + length <= len(data) and length >= 32:
            if data[offset:offset + 4] != b"\xcf\xfa\xed\xfe":
                raise ValueError("invalid ARM64 Mach-O slice")
            return thin_macos_arm64(data[offset:offset + length])
    raise ValueError("universal SDL2 has no valid ARM64 slice")


def download_player_runtime(args, tmp, dest, goos, arch):
    # The LGPL prebuilt libmpv includes FFmpeg and its codec libraries.
    # Linux also ships the whole non-glibc shared-library closure with $ORIGIN.
    target = {("linux", "amd64"): "linux-x86_64", ("linux", "arm64"): "linux-arm64",
              ("darwin", "arm64"): "macos-arm64", ("windows", "amd64"): "windows-x86_64"}[goos, arch]
    if args.mpv_dir:
        suffix = ".zip" if goos == "windows" else ".tar.gz"
        archive = Path(args.mpv_dir) / f"libmpv-0.41.0-{target}-lgpl-owl{suffix}"
        digest = hashlib.sha256(archive.read_bytes()).hexdigest()
        if not args.mpv_sha256 or digest != args.mpv_sha256.removeprefix("sha256:").lower():
            raise ValueError("Owl libmpv SDK SHA256 mismatch")
        mpv_source = {"repo": MPV_REPO, "tag": MPV_TAG, "asset": archive.name,
                      "digest": "sha256:" + digest, "profile": "desktop/mpv/profile.py"}
    else:
        tag = args.mpv_tag or MPV_TAG
        release = get_json(f"repos/{MPV_REPO}/releases/tags/{tag}")
        extension = r"\.zip" if goos == "windows" else r"\.tar\.gz"
        pattern = rf"libmpv-[0-9.]+-{target}-lgpl-.+{extension}"
        matches = [a for a in release["assets"] if re.fullmatch(pattern, a["name"])]
        if len(matches) != 1:
            raise ValueError(f"expected one LGPL libmpv release asset for {target}, found {len(matches)}")
        asset = matches[0]
        archive = tmp / "mpv.archive"
        download(asset["browser_download_url"], archive, asset.get("digest"))
        mpv_source = {"repo": MPV_REPO, "tag": tag, "asset": asset["name"],
                      "digest": asset["digest"]}
    stage = tmp / "mpv"
    unpack(archive, stage)
    name = {"darwin": "libmpv.2.dylib", "windows": "libmpv-2.dll", "linux": "libmpv.so.2"}[goos]
    candidates = [p for p in stage.rglob(name) if p.is_file()]
    if len(candidates) != 1:
        raise ValueError(f"expected one {name}")
    lib_dir = candidates[0].parent
    for lib in lib_dir.iterdir():
        if not is_player_library(lib):
            continue
        # One runtime SONAME is enough; omit identical developer symlinks.
        if lib.name.startswith("libmpv.") and lib.name != name:
            continue
        shutil.copy2(lib, dest / lib.name)
    notices = dest / "licenses"
    notices.mkdir()
    upstream = lib_dir.parent
    shutil.copytree(upstream / "licenses", notices / "libmpv")
    for source in (upstream / "manifest.txt", lib_dir / "bundled-libraries.txt"):
        if source.is_file():
            shutil.copy2(source, notices / "libmpv" / source.name)

    if goos == "windows":
        archive = tmp / "sdl.zip"
        sdl = release_asset("libsdl-org/SDL", f"release-{SDL_VERSION}",
                            f"SDL2-{SDL_VERSION}-win32-x64.zip", archive)
        unpack(archive, tmp / "sdl")
        dll = next((tmp / "sdl").rglob("SDL2.dll"))
        shutil.copy2(dll, dest / dll.name)
        return {"mpv": mpv_source, "sdl2": sdl}

    # PySDL2-dll publishes standalone SDL2 binaries for all Unix targets.
    # Download the matching wheel as an archive, never install it or require Python at runtime.
    wheel_suffix = {("linux", "amd64"): "manylinux2014_x86_64.whl",
                    ("linux", "arm64"): "manylinux_2_28_aarch64.whl",
                    ("darwin", "arm64"): "macosx_11_0_universal2.whl"}[goos, arch]
    pypi = f"https://pypi.org/pypi/pysdl2-dll/{SDL_VERSION}/json"
    metadata = json.loads(subprocess.check_output(["curl", "--fail", "--silent", "--show-error", "--retry", "2", pypi]))
    matches = [a for a in metadata["urls"] if a["filename"].endswith(wheel_suffix)]
    if len(matches) != 1:
        raise ValueError(f"expected one SDL2 wheel for {target}, found {len(matches)}")
    wheel = matches[0]
    archive = tmp / "sdl.whl"
    download(wheel["url"], archive, wheel["digests"]["sha256"])
    with zipfile.ZipFile(archive) as z:
        if goos == "darwin":
            data = z.read("sdl2dll/dll/SDL2.framework/Versions/A/SDL2")
            (dest / "libSDL2-2.0.0.dylib").write_bytes(thin_macos_arm64(data))
        else:
            (dest / "libSDL2-2.0.so.0").write_bytes(z.read("sdl2dll/dll/libSDL2-2.0.so"))
        sdl_notices = notices / "SDL2"
        sdl_notices.mkdir()
        prefix = f"pysdl2_dll-{SDL_VERSION}.dist-info/licenses/"
        for path in ("LICENSE", "libs/SDL2/README-SDL.txt"):
            (sdl_notices / Path(path).name).write_bytes(z.read(prefix + path))
    return {"mpv": mpv_source,
            "sdl2": {"provider": "PySDL2-dll", "version": SDL_VERSION,
                     "asset": wheel["filename"], "url": wheel["url"],
                     "digest": "sha256:" + wheel["digests"]["sha256"]}}


def verify_player_runtime(dest, goos, arch):
    """Check architecture and imported libraries even on a cross-build host."""
    import lief

    required = {"linux": ("libmpv.so.2", "libSDL2-2.0.so.0"),
                "darwin": ("libmpv.2.dylib", "libSDL2-2.0.0.dylib"),
                "windows": ("libmpv-2.dll", "SDL2.dll")}[goos]
    libs = {p.name: p for p in dest.iterdir() if is_player_library(p)}
    if not set(required) <= libs.keys():
        raise ValueError(f"player bundle missing {set(required) - libs.keys()}")
    glibc = {"libc.so.6", "libm.so.6", "libdl.so.2", "libpthread.so.0",
             "librt.so.1", "libresolv.so.2", "libutil.so.1",
             {"amd64": "ld-linux-x86-64.so.2", "arm64": "ld-linux-aarch64.so.1"}[arch]}
    for lib in libs.values():
        validate_binary(lib, goos, arch)
        if goos == "linux":
            binary = lief.ELF.parse(str(lib))
            if binary is None:
                raise ValueError(f"invalid ELF: {lib}")
            dependencies = set(binary.libraries) - glibc
            if dependencies - libs.keys():
                raise ValueError(f"{lib.name} has missing player dependencies: {dependencies - libs.keys()}")
            rpaths = [p for e in binary.dynamic_entries
                      if e.tag in (lief.ELF.DynamicEntry.TAG.RPATH, lief.ELF.DynamicEntry.TAG.RUNPATH)
                      for p in e.paths]
            if dependencies and not any(p in ("$ORIGIN", "${ORIGIN}") for p in rpaths):
                raise ValueError(f"{lib.name} cannot resolve its bundled dependencies via $ORIGIN")
        elif goos == "darwin":
            fat = lief.MachO.parse(str(lib))
            if fat is None or len(fat) != 1:
                raise ValueError(f"invalid ARM64 Mach-O: {lib}")
            binary = fat.at(0)
            for dep in binary.libraries:
                if dep.command == lief.MachO.LoadCommand.TYPE.ID_DYLIB:
                    continue
                name = dep.name
                if name.startswith(("/usr/lib/", "/System/Library/")):
                    continue
                if name.startswith("@loader_path/") and name[13:] in libs:
                    continue
                if (name.startswith("@rpath/") and name[7:] in libs
                        and any(r.path == "@loader_path" for r in binary.rpaths)):
                    continue
                raise ValueError(f"{lib.name} has non-relocatable dependency {name}")
        else:
            binary = lief.PE.parse(str(lib))
            if binary is None:
                raise ValueError(f"invalid PE: {lib}")
            # Windows base OS libraries only. Vulkan is not a guaranteed
            # Windows component, so do not allow an external vulkan-1.dll.
            system = set("""advapi32 avrt bcrypt bcryptprimitives cfgmgr32
                dwmapi gdi32 imm32 kernel32 kernelbase ntdll ole32 oleaut32
                opengl32 setupapi shcore shell32 shlwapi user32 userenv
                uxtheme version winmm ws2_32""".split())
            bundled = {n.lower() for n in libs}
            for imp in binary.imports:
                dep = imp.name.lower()
                if (dep in bundled or dep.startswith(("api-ms-win-", "ext-ms-win-"))
                        or dep.removesuffix(".dll") in system):
                    continue
                raise ValueError(f"{lib.name} has missing player dependency {dep}")
    print(f"Verified bundled player for {goos}/{arch}: {len(libs)} libraries")
    return len(libs)


def copy_player_runtime(args, tmp, assets, goos, arch):
    """Every target ships prebuilt libmpv and SDL2, with no system player fallback."""
    dest = assets / "player"
    dest.mkdir()
    if args.player_archive:
        if not args.player_sha256:
            raise ValueError("--player-archive requires --player-sha256")
        source = Path(args.player_archive)
        digest = hashlib.sha256(source.read_bytes()).hexdigest()
        if digest != args.player_sha256.removeprefix("sha256:").lower():
            raise ValueError("player archive SHA256 mismatch")
        stage = tmp / "player-local"
        unpack(source, stage)
        names = {"linux": ("libmpv.so.2", "libSDL2-2.0.so.0"),
                 "darwin": ("libmpv.2.dylib", "libSDL2-2.0.0.dylib"),
                 "windows": ("libmpv-2.dll", "SDL2.dll")}[goos]
        for name in names:
            candidates = [p for p in stage.rglob(name) if p.is_file()]
            if len(candidates) != 1:
                raise ValueError(f"player archive must contain one {name}")
            validate_binary(candidates[0], goos, arch)
            for lib in candidates[0].parent.iterdir():
                if is_player_library(lib):
                    shutil.copy2(lib, dest / lib.name)
        return {"runtime": "bundled", "archive": source.name, "sha256": digest,
                "library_count": verify_player_runtime(dest, goos, arch)}
    sources = download_player_runtime(args, tmp, dest, goos, arch)
    return {"runtime": "bundled", **sources, "library_count": verify_player_runtime(dest, goos, arch)}


def copy_licenses(directory):
    # Raw text URLs are not subject to api.github.com's anonymous API quota.
    # License notices are required; do not silently omit them on network errors.
    directory.mkdir()
    for repo, filename, ref, source in (
        (WEB_REPO, "gb28181_web.txt", "main", "LICENSE.txt"),
        ("wailsapp/wails", "Wails.txt", "v3.1.0", "LICENSE"),
        ("mpv-player/mpv", "libmpv.txt", "master", "LICENSE.GPL"),
        ("libsdl-org/SDL", "SDL2.txt", "release-2.32.10", "LICENSE.txt"),
    ):
        url = f"https://raw.githubusercontent.com/{repo}/{ref}/{source}"
        path = directory / filename
        run("curl", "--fail", "--silent", "--show-error", "--location",
            "--retry", "3", url, "-o", str(path))
        if not path.is_file() or not path.read_bytes().strip():
            raise ValueError(f"missing license notice for {repo}")


def unpack(archive, destination):
    destination.mkdir(parents=True)
    if zipfile.is_zipfile(archive):
        with zipfile.ZipFile(archive) as z:
            for entry in z.infolist():
                path = (destination / entry.filename).resolve()
                if not path.is_relative_to(destination.resolve()):
                    raise ValueError(f"unsafe archive member: {entry.filename}")
                z.extract(entry, destination)
                mode = (entry.external_attr >> 16) & 0o777
                if mode and path.is_file():
                    path.chmod(mode)
    else:
        with tarfile.open(archive) as t:
            t.extractall(destination, filter="data")


def validate_binary(path, goos, arch):
    """Reject accidentally mismatched artefacts, including Intel-only macOS builds."""
    with path.open("rb") as binary:
        header = binary.read(64)
        if goos == "linux":
            valid = header[:5] == b"\x7fELF\x02" and header[5] == 1 and struct.unpack_from("<H", header, 18)[0] == {"amd64": 62, "arm64": 183}[arch]
        elif goos == "darwin":
            valid = header[:4] == b"\xcf\xfa\xed\xfe" and struct.unpack_from("<I", header, 4)[0] == 0x100000C
        else:
            valid = False
            if header[:2] == b"MZ":
                binary.seek(struct.unpack_from("<I", header, 60)[0])
                valid = binary.read(6) == b"PE\x00\x00\x64\x86"
    if not valid:
        raise ValueError(f"{path} is not a {goos}/{arch} executable")


def host_target():
    return ({"Darwin": "darwin", "Linux": "linux", "Windows": "windows"}[platform.system()],
            {"x86_64": "amd64", "AMD64": "amd64", "arm64": "arm64", "aarch64": "arm64", "ARM64": "arm64"}[platform.machine()])


def git(*args, default="dev"):
    try:
        return subprocess.check_output(["git", *args], cwd=ROOT, text=True, stderr=subprocess.DEVNULL).strip()
    except subprocess.CalledProcessError:
        return default


def create_icons(www, assets, goos, tmp):
    """Return PNG bytes for the embedded tray icon, generate OS-native icons."""
    from PIL import Image, ImageOps

    logo = www / "assets" / "imgs" / "logo.avif"
    with Image.open(logo if logo.is_file() else www / "favicon.ico") as original:
        original = original.convert("RGBA")

    def square(size):
        artwork = ImageOps.contain(original, (size, size), Image.Resampling.LANCZOS)
        canvas = Image.new("RGBA", (size, size))
        canvas.alpha_composite(artwork, ((size - artwork.width) // 2,
                                         (size - artwork.height) // 2))
        return canvas

    png = io.BytesIO()
    square(256).save(png, format="PNG")
    ico = None
    if goos == "darwin":
        # Finder requires an ICNS resource inside the application bundle.
        square(1024).save(assets / "owl.icns", format="ICNS")
    elif goos == "windows":
        # This file is a build input only; the resource compiler embeds it
        # directly in owl.exe so Explorer displays the native icon.
        ico = tmp / "owl.ico"
        square(256).save(ico, format="ICO",
                         sizes=[(16, 16), (24, 24), (32, 32), (48, 48),
                                (64, 64), (128, 128), (256, 256)])
    return png.getvalue(), ico


def is_package_doc(path):
    name = path.name.casefold()
    return name == "sources.json" or name.split(".", 1)[0] in ("readme", "reame", "license", "licenses")


def assert_clean_package(package_dir):
    for path in package_dir.rglob("*"):
        if path.suffix.casefold() in (".py", ".pyc", ".pyo"):
            raise ValueError(f"Unexpected Python source or bytecode in package: {path}")
        if is_package_doc(path):
            raise ValueError(f"Unexpected documentation in package: {path}")
        if path.name.casefold() == "icon.png" and path.parent in (
                package_dir, package_dir / "owl.app" / "Contents" / "Resources",
                package_dir / "Contents" / "Resources"):
            raise ValueError(f"Unexpected standalone icon in package: {path}")


def strip_package_docs(package_dir):
    """Keep the distribution clean, collecting required notices before removal."""
    notices = {}
    for path in sorted(package_dir.rglob("*"), key=lambda p: len(p.parts)):
        if not path.exists():
            continue
        kind = path.name.casefold().split(".", 1)[0]
        if not is_package_doc(path):
            continue
        if kind in ("license", "licenses"):
            files = (p for p in path.rglob("*") if p.is_file()) if path.is_dir() else (path,)
            for item in files:
                notices[item.relative_to(package_dir).as_posix()] = item.read_text(
                    encoding="utf-8", errors="replace")
        if path.is_dir():
            shutil.rmtree(path)
        else:
            path.unlink()
    return notices


def collect_notices(package_dir, tmp, web_source, player_source):
    # Required license texts are embedded in the application executable, not
    # separate files. Preserve downloadable artifact provenance in CI logs.
    license_stage = tmp / "notices"
    copy_licenses(license_stage)
    texts = {"Owl": (ROOT / "LICENSE").read_text(encoding="utf-8")}
    texts.update({p.name: p.read_text(encoding="utf-8") for p in sorted(license_stage.iterdir())})
    texts.update(strip_package_docs(package_dir))
    provenance = {"web": web_source, "native_player": player_source}
    print("Bundled sources:", json.dumps(provenance, ensure_ascii=False))
    sections = ["owl and third-party notices", "Source: https://github.com/gowvp/owl",
                "Bundled sources: " + json.dumps(provenance, ensure_ascii=False)]
    sections.extend(f"=== {name} ===\n{text}" for name, text in texts.items())
    return "\n\n".join(sections).encode("utf-8")


def build_desktop_executable(exe, env, tags, ldflags, png, ico, notices):
    # Build from a temporary package inside the module, so generated resource
    # objects and data never touch the tracked cmd/desktop source directory.
    module_stage = ROOT / "build" / "desktop"
    module_stage.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".owl-go-build-", dir=module_stage) as directory:
        stage = Path(directory)
        for source in (ROOT / "cmd" / "desktop").glob("*.go"):
            if not source.name.endswith("_test.go"):
                shutil.copy2(source, stage / source.name)
        icon_b64 = base64.b64encode(png).decode("ascii")
        notices_b64 = base64.b64encode(notices).decode("ascii")
        (stage / "package_assets.go").write_text(
            "package main\n\nimport \"encoding/base64\"\n\nfunc init() {\n"
            f'\tembeddedIcon, _ = base64.StdEncoding.DecodeString("{icon_b64}")\n'
            f'\tembeddedNotices, _ = base64.StdEncoding.DecodeString("{notices_b64}")\n'
            "}\n", encoding="utf-8")
        if ico is not None:
            # rsrc is just a pinned build tool, not a shipped runtime or repo
            # dependency. Generate an AMD64 COFF resource with the ICO groups.
            host_env = os.environ | {"GOOS": host_target()[0], "GOARCH": host_target()[1], "CGO_ENABLED": "0"}
            run("go", "run", "github.com/akavel/rsrc@v0.10.2",
                "-arch", "amd64", "-ico", str(ico), "-o",
                str(stage / "icon_windows_amd64.syso"), env=host_env, cwd=ROOT)
        target = "./" + stage.relative_to(ROOT).as_posix()
        run("go", "build", "-trimpath", "-tags", ",".join(tags), "-ldflags", " ".join(ldflags),
            "-o", str(exe), target, env=env, cwd=ROOT)
    if ico is not None:
        import lief
        binary = lief.PE.parse(str(exe))
        if binary is None or not binary.has_resources or not binary.resources_manager.has_icons:
            raise ValueError("Windows executable is missing its embedded icon")
        print(f"Verified Windows PE icon resource: {len(binary.resources_manager.icons)} sizes")


def create_macos_dmg(package_dir, dest, tmp):
    """Create a standard drag-to-Applications disk image using native macOS."""
    (package_dir / "Applications").symlink_to("/Applications", target_is_directory=True)
    run("hdiutil", "create", "-ov", "-volname", "owl", "-fs", "HFS+",
        "-srcfolder", str(package_dir), "-format", "UDZO",
        "-imagekey", "zlib-level=9", str(dest))
    run("hdiutil", "verify", str(dest))
    mount = tmp / "dmg-mount"
    mount.mkdir()
    run("hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", str(mount), str(dest))
    try:
        app = mount / "owl.app"
        if not (app / "Contents/MacOS/owl").is_file():
            raise ValueError("DMG missing owl.app executable")
        if not (app / "Contents/Resources/owl.icns").is_file():
            raise ValueError("DMG missing the macOS application icon")
        shortcut = mount / "Applications"
        if not shortcut.is_symlink() or os.readlink(shortcut) != "/Applications":
            raise ValueError("DMG missing Applications shortcut")
        assert_clean_package(app)
        run("codesign", "--verify", "--deep", "--strict", str(app))
    finally:
        run("hdiutil", "detach", str(mount))


def probe_inline_player(exe, player_dir, tmp, env):
    """Verify the bundled libmpv emits actual RGBA pixels, without opening a window."""
    fixture = tmp / "frame-probe.ppm"
    fixture.write_bytes(b"P6\n64 36\n255\n" + (b"\xff\x20\x20" * 32 + b"\x20\xff\x20" * 32) * 36)
    result = queue.Queue(maxsize=1)
    with (tmp / "frame-probe.log").open("wb") as log:
        proc = subprocess.Popen([str(exe), "--mpv-player", str(player_dir)],
                                stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=log, env=env)

        def read_frame():
            try:
                ready = json.loads(proc.stdout.readline())
                if not ready.get("ready") or (ready.get("width"), ready.get("height")) != (320, 180):
                    raise ValueError(f"inline player did not initialize: {ready}")
                header = proc.stdout.read(4)
                if len(header) != 4 or struct.unpack(">I", header)[0] != 320 * 180 * 4:
                    raise ValueError("invalid inline player frame header")
                frame = proc.stdout.read(320 * 180 * 4)
                if len(frame) != 320 * 180 * 4:
                    raise ValueError("incomplete inline player frame")
                # Two distinct colored halves, not an empty/black frame.
                left = frame[4 * (90 * 320 + 80):4 * (90 * 320 + 80) + 4]
                right = frame[4 * (90 * 320 + 240):4 * (90 * 320 + 240) + 4]
                if not (left[0] > 200 and left[1] < 80 and right[1] > 200 and right[0] < 80 and left[3] == right[3] == 255):
                    raise ValueError(f"unexpected rendered pixels: {left!r}, {right!r}")
                result.put(None)
            except Exception as err:
                result.put(err)
                return
            # Keep draining while the parent closes the control pipe.
            while proc.stdout.read(65536):
                pass

        worker = threading.Thread(target=read_frame, daemon=True)
        passed = False
        try:
            proc.stdin.write((json.dumps({"url": str(fixture), "protocol": "FLV", "width": 320}) + "\n").encode())
            proc.stdin.flush()
            worker.start()
            error = result.get(timeout=12)
            if error is not None:
                raise error
            passed = True
            print("Verified embedded native playback: 320x180 RGBA pixels, no external window")
        finally:
            try:
                proc.stdin.close()
            except BrokenPipeError:
                pass
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
            if worker.is_alive():
                worker.join(timeout=2)
            proc.stdout.close()
            if not passed:
                log.flush()
                print(f"Inline player exit code: {proc.returncode}", file=sys.stderr)
                print((tmp / "frame-probe.log").read_text(encoding="utf-8", errors="replace"), file=sys.stderr)


def copy_legacy_update_probe(asset_dir, goos):
    """Retain only the executable checked by the v1.6.0 desktop updater."""
    source = ROOT / "desktop" / "legacy-probe" / "MediaServer"
    dest = asset_dir / "zlm" / "MediaServer"
    if goos == "windows":
        source = ROOT / "build" / "owl-legacy-probe.exe"
        dest = dest.with_suffix(".exe")
        if not source.is_file():
            if host_target()[0] != "windows":
                raise ValueError("build/owl-legacy-probe.exe is required; build the Windows snapshot profile first")
            run("bash", str(ROOT / ".github/actions/ffmpeg/build.sh"), "snapshot")
        validate_binary(source, "windows", "amd64")
    shutil.copy2(source, dest)
    dest.chmod(0o755)
    return dest


def verify_legacy_update_probe(probe):
    out = subprocess.check_output([str(probe), "-v"], text=True, timeout=10)
    if out.strip() != "Owl desktop updater compatibility probe (no media server)":
        raise ValueError("unexpected output from the legacy updater probe")
    for args in ([], ["--version"], ["-v", "-v"], ["-c", "config.ini"]):
        if subprocess.run([str(probe), *args], timeout=10).returncode != 2:
            raise ValueError("legacy updater probe accepts an unsupported invocation")


def package(args, *, output_dir=None):
    target = args.goos, args.goarch
    if target not in TARGETS:
        raise ValueError(f"unsupported {target}")
    goos, arch = target
    if goos == "darwin" and platform.system() != "Darwin":
        raise ValueError("macOS DMG packaging requires a macOS build host (hdiutil); use the macOS release runner")
    output = output_dir or ROOT / "build" / "desktop"
    output.mkdir(parents=True, exist_ok=True)
    name = f"owl-desktop-{goos}-{arch}"

    with tempfile.TemporaryDirectory(prefix="owl-desktop-") as directory:
        tmp = Path(directory)
        package_dir = tmp / name
        package_dir.mkdir()
        assets = binary_dir = package_dir
        if goos == "darwin":
            contents = package_dir / "owl.app" / "Contents"
            assets, binary_dir = contents / "Resources", contents / "MacOS"
            assets.mkdir(parents=True)
            binary_dir.mkdir()
            shutil.copy2(ROOT / "desktop" / "Info.plist", contents / "Info.plist")
        web_source = download_web_frontend(args, tmp, assets)
        www = assets / "www"
        icon, ico = create_icons(www, assets, goos, tmp)
        player_source = copy_player_runtime(args, tmp, assets, goos, arch)

        helper = "ffmpeg-snap.exe" if goos == "windows" else "ffmpeg-snap"
        source = ROOT / "build" / helper
        if target == host_target():
            try:
                muxers = subprocess.check_output((str(source), "-muxers"), text=True, stderr=subprocess.DEVNULL)
            except (OSError, subprocess.CalledProcessError):
                muxers = ""
            if not re.search(r"^\s*E\s+vob\s", muxers, re.MULTILINE):
                run("bash", str(ROOT / ".github/actions/ffmpeg/build.sh"), "snapshot")
        # Keep the legacy layout for asset replacement and snapshot paths.
        (assets / "zlm").mkdir()
        legacy_probe = copy_legacy_update_probe(assets, goos)
        snap = assets / "zlm" / helper
        shutil.copy2(source, snap)
        snap.chmod(0o755)
        if target == host_target():
            run(str(snap), "-version", timeout=10)
        # Old portable updaters require this entry and replace the old Python tree with it.
        if goos != "darwin":
            (assets / "analysis").mkdir()
        notices = collect_notices(package_dir, tmp, web_source, player_source)
        assert_clean_package(package_dir)

        exe = binary_dir / ("owl.exe" if goos == "windows" else "owl")
        env = os.environ | {"GOOS": goos, "GOARCH": arch, "CGO_ENABLED": "0"}
        tags = ["desktop", "production", "nomsgpack"]
        if goos == "linux":
            tags += ["gtk3"]
        if goos != "windows":
            if target == host_target() and not args.purego:
                env["CGO_ENABLED"] = "1"
            else:
                tags += ["purego"]
        version = os.getenv("OWL_BUILD_VERSION") or git("describe", "--tags", "--always", default="dev")
        ldflags = ["-s", "-w", "-X", f"main.buildVersion={version}", "-X", f"main.gitBranch={git('rev-parse', '--abbrev-ref', 'HEAD')}",
                   "-X", f"main.gitHash={git('rev-parse', '--short', 'HEAD')}",
                   "-X", f"main.buildTime={datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')}"]
        if goos == "windows":
            ldflags += ["-H", "windowsgui"]
        build_desktop_executable(exe, env, tags, ldflags, icon, ico, notices)
        if goos == "darwin":
            run("codesign", "--force", "--deep", "--sign", "-", str(package_dir / "owl.app"))
        if target == host_target():
            verify_legacy_update_probe(legacy_probe)
        if args.smoke_test:
            if target != host_target():
                raise ValueError("--smoke-test requires a native target")
            probe_env = {k: v for k, v in os.environ.items()
                         if k not in ("LD_LIBRARY_PATH", "LD_PRELOAD", "DYLD_LIBRARY_PATH",
                                      "DYLD_FALLBACK_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES")}
            notice_probe = tmp / "notice-probe.txt"
            run(str(exe), "--notices", str(notice_probe), timeout=15)
            if notice_probe.read_bytes() != notices:
                raise ValueError("embedded advisory notices do not match the package's dependencies")
            run(str(exe), "--mpv-probe", str(assets / "player"), timeout=15, env=probe_env)
            probe_inline_player(exe, assets / "player", tmp, probe_env)
            if goos == "darwin":
                smoke_data = tmp / "smoke-data"
                smoke_cmd = (str(exe), "--smoke-test", str(smoke_data))
            else:
                # Test the actual portable default on a disposable copy, not
                # the package that will be archived and distributed.
                smoke_data = tmp / "portable-smoke"
                shutil.copytree(package_dir, smoke_data)
                smoke_exe = smoke_data / exe.relative_to(package_dir)
                smoke_cmd = (str(smoke_exe), "--smoke-test")
            try:
                run(*smoke_cmd, timeout=90)
                for filename in ("config.toml", "zlm.ini", "data.db"):
                    if not (smoke_data / "configs" / filename).is_file():
                        raise ValueError(f"Missing generated desktop data file: {filename}")
            except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
                log = smoke_data / "desktop.log"
                if log.exists():
                    print(log.read_text(encoding="utf-8", errors="replace"), file=sys.stderr)
                raise
            print("Native Owl + embedded Go-ZLM + web smoke test passed")
        if goos == "windows":
            dest = output / (name + ".zip")
            with zipfile.ZipFile(dest, "w", zipfile.ZIP_DEFLATED) as z:
                for path in package_dir.rglob("*"):
                    if path.is_file() or path == assets / "analysis":
                        z.write(path, path.relative_to(tmp))
        elif goos == "darwin":
            dest = output / (name + ".dmg")
            create_macos_dmg(package_dir, dest, tmp)
        else:
            # Preserve executable permissions on Linux.
            dest = output / (name + ".tar.gz")
            with tarfile.open(dest, "w:gz") as t:
                t.add(package_dir, arcname=name)
        mpv = next((assets / "player").glob("libmpv*"))
        report = (f"{dest.name} {dest.stat().st_size / 2**20:.2f} MiB"
                  f" (unpacked {exe.name} {exe.stat().st_size / 2**20:.2f} MiB,"
                  f" {mpv.name} {mpv.stat().st_size / 2**20:.2f} MiB)")
        print(f"Created {report}")
        if summary := os.getenv("GITHUB_STEP_SUMMARY"):
            with open(summary, "a", encoding="utf-8") as out:
                out.write(f"- {report}\n")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    native_os, native_arch = host_target()
    parser.add_argument("--goos", default=native_os)
    parser.add_argument("--goarch", default=native_arch)
    parser.add_argument("--smoke-test", action="store_true", help="start bundled Owl and ZLM with temporary data, assert HTTP readiness")
    parser.add_argument("--purego", action="store_true", help="opt in to Wails' CGO-free Unix backend")
    parser.add_argument("--web-tag", default=os.getenv("OWL_WEB_TAG"))
    parser.add_argument("--mpv-dir", default=os.getenv("OWL_MPV_DIR"), help="directory containing the Owl playback SDK")
    parser.add_argument("--mpv-sha256", default=os.getenv("OWL_MPV_SHA256"))
    parser.add_argument("--mpv-tag", default=os.getenv("OWL_MPV_TAG"), help="mpv-prebuilt release tag (default pinned for every target)")
    parser.add_argument("--player-archive", default=os.getenv("OWL_PLAYER_ARCHIVE"), help="optional prebuilt relocatable libmpv + SDL2 runtime archive")
    parser.add_argument("--player-sha256", default=os.getenv("OWL_PLAYER_SHA256"))
    package(parser.parse_args())
