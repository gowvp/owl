"""Build the standalone simulator with the same release tag as Owl."""
import os
from pathlib import Path
import plistlib
import re
import subprocess
import tarfile
import tempfile
import zipfile

root = Path(__file__).resolve().parents[2]
out = root / "build" / "simulator"
out.mkdir(parents=True, exist_ok=True)
version = os.environ.get("OWL_BUILD_VERSION") or "dev"
if not re.fullmatch(r"[a-zA-Z0-9._+-]+", version):
    raise ValueError("Invalid release tag")
goos, arch = subprocess.check_output(["go", "env", "GOOS", "GOARCH"], text=True).split()
name = f"owl-simulator-{goos}-{arch}"
flags = f"-s -w -X main.buildVersion={version}"
helper = root / "cmd/simulator/ffmpeg.bin"
if not helper.exists():
    subprocess.run(["bash", ".github/actions/ffmpeg/build.sh", "simulator"], cwd=root, check=True)
if subprocess.check_output([str(helper), "-version"]).split()[2] != b"4.4.6":
    raise ValueError("Expected native FFmpeg 4.4.6")
tags = "simulator,production,bundledffmpeg"
if goos == "windows":
    flags += " -H windowsgui"
if goos == "linux":
    tags += ",gtk3"
    if os.getenv("CGO_ENABLED") == "0":
        tags += ",purego"


def run(*args):
    subprocess.run(args, check=True, cwd=root)


with tempfile.TemporaryDirectory() as tmp:
    stage = Path(tmp)
    exe = stage / ("owl-simulator.exe" if goos == "windows" else "owl-simulator")
    if goos == "darwin":
        app = stage / "Owl Simulator.app"
        exe = app / "Contents/MacOS/owl-simulator"
        exe.parent.mkdir(parents=True)
        number = re.match(r"v?(\d+(?:\.\d+){0,2})", version)
        with (app / "Contents/Info.plist").open("wb") as f:
            plistlib.dump(dict(CFBundleName="Owl Simulator", CFBundleExecutable=exe.name,
                                CFBundleIdentifier="com.gowvp.owl.simulator", CFBundlePackageType="APPL",
                                CFBundleShortVersionString=number[1] if number else "0.0.0",
                                CFBundleVersion=number[1] if number else "0.0.0",
                                NSHighResolutionCapable=True, NSLocalNetworkUsageDescription="连接指定的国标测试平台"), f)
    run("go", "build", "-trimpath", "-tags", tags, "-ldflags", flags, "-o", exe, "./cmd/simulator")
    if goos == "darwin":
        run("codesign", "--force", "--sign", "-", app)
        run("codesign", "--verify", "--strict", app)
        (stage / "Applications").symlink_to("/Applications")
        dmg = out / (name + ".dmg")
        run("hdiutil", "create", "-ov", "-volname", "Owl Simulator", "-srcfolder", stage, "-format", "UDZO", dmg)
        run("hdiutil", "verify", dmg)
    elif goos == "windows":
        with zipfile.ZipFile(out / (name + ".zip"), "w", zipfile.ZIP_DEFLATED) as z:
            z.write(exe, exe.name)
    else:
        with tarfile.open(out / (name + ".tar.gz"), "w:gz") as t:
            t.add(exe, arcname=exe.name)
