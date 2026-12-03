#!/usr/bin/env python3
"""Package Owl with published Web and ZLM binaries (never compile ZLM)."""
import argparse
import base64
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parent.parent
TARGETS = {("windows", "amd64"), ("linux", "amd64"), ("linux", "arm64"), ("darwin", "arm64")}
OFFICIAL = "ZLMediaKit/ZLMediaKit"
LINUX_BUILDS = "BenLocal/ZLMediaKit-Build"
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
    args = ["curl", "--fail", "--silent", "--show-error", "--retry", "2",
            "-H", "Accept: application/vnd.github+json"]
    if token:
        args += ["-H", f"Authorization: Bearer {token}"]
    try:
        return json.loads(subprocess.check_output(args + ["https://api.github.com/" + path]))
    except subprocess.CalledProcessError:
        raise RuntimeError(f"GitHub metadata request failed: {path}") from None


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


def zlm_artifact(target, dest, artifact_id):
    """Use official Windows x64 / macOS ARM64 CI artifacts, not PR builds."""
    kind = {"windows": "Windows", "darwin": "macOS"}[target]
    token = os.getenv("ZLM_ARTIFACT_TOKEN")
    if artifact_id:
        artifact = get_json(f"repos/{OFFICIAL}/actions/artifacts/{artifact_id}", token)
    else:
        workflow = {"windows": "windows.yml", "darwin": "macos.yml"}[target]
        runs = get_json(
            f"repos/{OFFICIAL}/actions/workflows/{workflow}/runs?branch=master&event=push&status=success&per_page=10",
            token,
        )
        artifact = None
        for item in runs["workflow_runs"]:
            data = get_json(f"repos/{OFFICIAL}/actions/runs/{item['id']}/artifacts", token)
            artifact = next((a for a in data["artifacts"]
                             if not a["expired"] and a["name"].startswith(kind + "_master_")
                             and a["workflow_run"]["head_branch"] == "master"), None)
            if artifact:
                break
    if not artifact or artifact["expired"] or not artifact["name"].startswith(kind + "_master_") or artifact["workflow_run"]["head_branch"] != "master":
        raise ValueError(f"no unexpired official {kind} master artifact")
    # GitHub's archive endpoint requires authorization; public nightly.link
    # can proxy the same immutable artifact if no cross-repository token exists.
    # Always check GitHub's own archive digest, even via the mirror.
    try:
        download(artifact["archive_download_url"], dest, artifact.get("digest"), token)
    except RuntimeError:
        if token:
            raise
        download(f"https://nightly.link/{OFFICIAL}/actions/artifacts/{artifact['id']}.zip",
                 dest, artifact.get("digest"))
    return {"repo": OFFICIAL, "artifact_id": artifact["id"], "name": artifact["name"],
            "commit": artifact["workflow_run"]["head_sha"], "digest": artifact["digest"]}


def download_web_frontend(args, tmp, assets):
    """Reuse the upstream Release www.zip byte-for-byte; no frontend rebuild."""
    archive = tmp / "www.zip"
    source = release_asset(WEB_REPO, args.web_tag or "latest", "www.zip", archive)
    stage = tmp / "web"
    unpack(archive, stage)
    www = stage / "www"
    if not (www / "index.html").is_file() or not (www / "favicon.ico").is_file():
        raise ValueError("web release must contain www/index.html and www/favicon.ico")
    shutil.copytree(www, assets / "www")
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

    mpv_source = {"repo": MPV_REPO, "tag": tag, "asset": asset["name"],
                  "digest": asset["digest"]}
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


def copy_licenses(directory, zlm_source):
    directory.mkdir()
    for repo, filename, ref in (
        (OFFICIAL, "ZLMediaKit.txt", zlm_source.get("commit", "master")),
        (WEB_REPO, "gb28181_web.txt", "main"),
        ("wailsapp/wails", "Wails.txt", "v3.1.0"),
        ("mpv-player/mpv", "libmpv.txt", "master"),
        ("libsdl-org/SDL", "SDL2.txt", "release-2.32.10"),
    ):
        license_info = get_json(f"repos/{repo}/license?ref={ref}")
        if license_info.get("encoding") != "base64":
            raise ValueError(f"unable to get {repo} license notice")
        (directory / filename).write_bytes(base64.b64decode(license_info["content"]))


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


def verify_zlm_static(executable, goos, arch):
    """Reject non-system DLL/so/dylib dependencies in prebuilt ZLM executables."""
    import lief

    if goos == "darwin":
        fat = lief.MachO.parse(str(executable))
        if fat is None or len(fat) != 1:
            raise ValueError("invalid macOS ZLM executable")
        dependencies = [dep.name for dep in fat.at(0).libraries
                        if dep.command != lief.MachO.LoadCommand.TYPE.ID_DYLIB]
        external = [dep for dep in dependencies
                    if not dep.startswith(("/usr/lib/", "/System/Library/"))]
    elif goos == "linux":
        binary = lief.ELF.parse(str(executable))
        if binary is None:
            raise ValueError("invalid Linux ZLM executable")
        dependencies = list(binary.libraries)
        system = {"libc.so.6", "libm.so.6", "libdl.so.2", "libpthread.so.0", "librt.so.1",
                  "libresolv.so.2", "libutil.so.1", "libgcc_s.so.1", "libstdc++.so.6",
                  {"amd64": "ld-linux-x86-64.so.2", "arm64": "ld-linux-aarch64.so.1"}[arch]}
        external = [dep for dep in dependencies if dep not in system]
    else:
        binary = lief.PE.parse(str(executable))
        if binary is None:
            raise ValueError("invalid Windows ZLM executable")
        dependencies = [imp.name for imp in binary.imports] + [imp.name for imp in binary.delay_imports]
        system = set("""advapi32 avrt bcrypt bcryptprimitives cfgmgr32 comdlg32 comctl32 crypt32
            cryptbase cryptnet dbghelp dnsapi dwmapi gdi32 imm32 iphlpapi kernel32 kernelbase
            mswsock msvcrt ncrypt netapi32 normaliz ntdll ole32 oleaut32 opengl32 psapi rpcrt4
            secur32 setupapi shcore shell32 shlwapi user32 userenv ucrtbase uxtheme version winhttp
            wininet winmm ws2_32 wsock32 wtsapi32""".split())
        external = [dep for dep in dependencies
                    if not (dep.lower().startswith(("api-ms-win-", "ext-ms-win-"))
                            or dep.lower().removesuffix(".dll") in system)]
    if external:
        raise ValueError(f"ZLM requires non-system shared libraries: {', '.join(external)}. "
                         "Use a precompiled ZLM with static third-party dependencies.")
    print(f"Verified ZLM static third-party dependencies for {goos}/{arch}: {', '.join(dependencies)}")


def copy_zlm(archive, staging, destination, goos, arch):
    unpack(archive, staging)
    name = "MediaServer.exe" if goos == "windows" else "MediaServer"
    candidates = [p for p in staging.rglob(name) if p.is_file()]
    if len(candidates) != 1:
        raise ValueError(f"expected exactly one {name}, found {len(candidates)}; check ZLM archive")
    executable = candidates[0]
    validate_binary(executable, goos, arch)
    verify_zlm_static(executable, goos, arch)
    destination.mkdir()
    for path in executable.parent.iterdir():
        if path.is_file() and path.name in (name, "default.pem", "novideo.yuv"):
            shutil.copy2(path, destination / path.name)
    (destination / name).chmod(0o755)
    # Native smoke test: dependency-loading and command line, no server starts.
    if (goos, arch) == host_target():
        run(str(destination / name), "-v", stdout=subprocess.DEVNULL)
    return destination / name


def host_target():
    return ({"Darwin": "darwin", "Linux": "linux", "Windows": "windows"}[platform.system()],
            {"x86_64": "amd64", "AMD64": "amd64", "arm64": "arm64", "aarch64": "arm64", "ARM64": "arm64"}[platform.machine()])


def git(*args, default="dev"):
    try:
        return subprocess.check_output(["git", *args], cwd=ROOT, text=True, stderr=subprocess.DEVNULL).strip()
    except subprocess.CalledProcessError:
        return default


def package(args):
    target = args.goos, args.goarch
    if target not in TARGETS:
        raise ValueError(f"unsupported {target}")
    goos, arch = target
    output = ROOT / "build" / "desktop"
    output.mkdir(parents=True, exist_ok=True)
    name = f"owl-desktop-{goos}-{arch}"

    with tempfile.TemporaryDirectory(prefix="owl-desktop-") as directory:
        tmp = Path(directory)
        package_dir = tmp / name
        package_dir.mkdir()
        assets = binary_dir = package_dir
        if goos == "darwin":
            contents = package_dir / "Owl.app" / "Contents"
            assets, binary_dir = contents / "Resources", contents / "MacOS"
            assets.mkdir(parents=True)
            binary_dir.mkdir()
            shutil.copy2(ROOT / "desktop" / "Info.plist", contents / "Info.plist")
        web_source = download_web_frontend(args, tmp, assets)
        www = assets / "www"
        from PIL import Image
        with Image.open(www / "favicon.ico") as ico:
            ico.save(assets / "icon.png", format="PNG")
        player_source = copy_player_runtime(args, tmp, assets, goos, arch)

        archive = tmp / "zlm.archive"
        if args.zlm_archive:
            if not args.zlm_sha256:
                raise ValueError("--zlm-archive requires --zlm-sha256")
            shutil.copyfile(args.zlm_archive, archive)
            with archive.open("rb") as f:
                digest = hashlib.file_digest(f, "sha256").hexdigest()
            if digest != args.zlm_sha256.removeprefix("sha256:").lower():
                raise ValueError("local ZLM archive SHA256 mismatch")
            zlm_source = {"archive": Path(args.zlm_archive).name, "digest": "sha256:" + digest}
        elif goos == "linux":
            # No libav* dependency: the stock FFmpeg executable is still usable
            # for Owl's optional preview and recording features.
            zlm_source = release_asset(LINUX_BUILDS, args.zlm_release_tag,
                                      f"zlmediakit_master_linux_{arch}_noffmpeg_latest.tar.gz", archive)
        else:
            zlm_source = zlm_artifact(goos, archive, args.zlm_artifact_id)
        copy_zlm(archive, tmp / "zlm", assets / "zlm", goos, arch)
        shutil.copytree(ROOT / "analysis", assets / "analysis",
                        ignore=shutil.ignore_patterns("__pycache__", "*.pyc", "*.pt", "*.onnx", ".venv", "*.log"))
        (assets / "sources.json").write_text(json.dumps({"web": web_source, "zlm": zlm_source, "native_player": player_source}, indent=2), encoding="utf-8")
        shutil.copy2(ROOT / "LICENSE", package_dir / "LICENSE")
        copy_licenses(package_dir / "licenses", zlm_source)
        shutil.copy2(ROOT / "desktop" / "README.md", package_dir / "README.md")

        exe = binary_dir / ("Owl.exe" if goos == "windows" else "Owl")
        env = os.environ | {"GOOS": goos, "GOARCH": arch, "CGO_ENABLED": "0"}
        tags = ["desktop", "production"]
        if goos == "linux":
            tags += ["gtk3"]
        if goos != "windows":
            if target == host_target() and not args.purego:
                env["CGO_ENABLED"] = "1"
            else:
                tags += ["purego"]
        version = git("describe", "--tags", "--always", default="dev")
        ldflags = ["-s", "-w", "-X", f"main.buildVersion={version}", "-X", f"main.gitBranch={git('rev-parse', '--abbrev-ref', 'HEAD')}",
                   "-X", f"main.gitHash={git('rev-parse', '--short', 'HEAD')}",
                   "-X", f"main.buildTime={datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')}"]
        if goos == "windows":
            ldflags += ["-H", "windowsgui"]
        run("go", "build", "-trimpath", "-tags", ",".join(tags), "-ldflags", " ".join(ldflags),
            "-o", str(exe), "./cmd/desktop", env=env, cwd=ROOT)
        if goos == "darwin" and target == host_target():
            run("codesign", "--force", "--deep", "--sign", "-", str(package_dir / "Owl.app"))
        if args.smoke_test:
            if target != host_target():
                raise ValueError("--smoke-test requires a native target")
            probe_env = {k: v for k, v in os.environ.items()
                         if k not in ("LD_LIBRARY_PATH", "LD_PRELOAD", "DYLD_LIBRARY_PATH",
                                      "DYLD_FALLBACK_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES")}
            run(str(exe), "--mpv-probe", str(assets / "player"), timeout=15, env=probe_env)
            smoke_data = tmp / "smoke-data"
            try:
                run(str(exe), "--smoke-test", str(smoke_data), timeout=90)
            except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
                log = smoke_data / "desktop.log"
                if log.exists():
                    print(log.read_text(encoding="utf-8", errors="replace"), file=sys.stderr)
                raise
            print("Native Owl + ZLM + web smoke test passed")
        if goos == "windows":
            dest = output / (name + ".zip")
            with zipfile.ZipFile(dest, "w", zipfile.ZIP_DEFLATED) as z:
                for path in package_dir.rglob("*"):
                    if path.is_file():
                        z.write(path, path.relative_to(tmp))
        else:
            # Preserve executable permissions for both Linux and macOS.
            dest = output / (name + ".tar.gz")
            with tarfile.open(dest, "w:gz") as t:
                t.add(package_dir, arcname=name)
        print(f"Created {dest}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    native_os, native_arch = host_target()
    parser.add_argument("--goos", default=native_os)
    parser.add_argument("--goarch", default=native_arch)
    parser.add_argument("--smoke-test", action="store_true", help="start bundled Owl and ZLM with temporary data, assert HTTP readiness")
    parser.add_argument("--purego", action="store_true", help="opt in to Wails' CGO-free Unix backend")
    parser.add_argument("--web-tag", default=os.getenv("OWL_WEB_TAG"))
    parser.add_argument("--mpv-tag", default=os.getenv("OWL_MPV_TAG"), help="mpv-prebuilt release tag (default pinned for every target)")
    parser.add_argument("--player-archive", default=os.getenv("OWL_PLAYER_ARCHIVE"), help="optional prebuilt relocatable libmpv + SDL2 runtime archive")
    parser.add_argument("--player-sha256", default=os.getenv("OWL_PLAYER_SHA256"))
    parser.add_argument("--zlm-release-tag", default=os.getenv("ZLM_RELEASE_TAG"))
    parser.add_argument("--zlm-artifact-id", default=os.getenv("ZLM_ARTIFACT_ID"))
    parser.add_argument("--zlm-archive", default=os.getenv("ZLM_ARCHIVE"))
    parser.add_argument("--zlm-sha256", default=os.getenv("ZLM_SHA256"))
    package(parser.parse_args())
