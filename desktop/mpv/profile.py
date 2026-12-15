"""Owl's playback profile for the pinned mpv-prebuilt LGPL recipe."""
from pathlib import Path
import re
import sys


def video_encoders(source):
    # FFmpeg 9.0.1 groups native video codecs before audio and subtitles.
    # The LGPL recipe disables autodetection and enables no external encoder
    # libraries. Keep the platform audio encoders as well as native audio.
    registry = (source / "libavcodec/allcodecs.c").read_text()
    video, rest = registry.split("/* audio codecs */")
    _, external = rest.split("/* external libraries */")
    pattern = r"extern const FFCodec ff_(\w+)_encoder;"
    names = set(re.findall(pattern, video))
    for name in re.findall(pattern, external):
        if name.startswith("lib") or name.endswith("_at") or name in {
            "aac_mf", "ac3_mf", "mp3_mf", "anull"
        }:
            continue
        names.add(name)
    if not {"mpeg4", "h264_videotoolbox", "hevc_vaapi", "av1_nvenc"} <= names:
        raise ValueError("unexpected FFmpeg encoder registry")
    return sorted(names)


def patch_recipe(root):
    recipe = root / "scripts/pkgs.sh"
    text = recipe.read_text()
    for option in ("lua", "javascript", "libbluray", "dvdnav"):
        if f"-D{option}=disabled" not in text:
            raise ValueError(f"unexpected mpv option: {option}")
    marker = '    --disable-programs\n'
    if text.count(marker) != 1 or "--enable-libdav1d" not in text:
        raise ValueError("unexpected FFmpeg recipe")
    names = video_encoders(root / "work/src/ffmpeg")
    recipe.write_text(text.replace(marker, marker + "    --disable-encoder=" + ",".join(names) + "\n"))
    print(f"Disabled {len(names)} video encoder registrations")


def verify(config):
    enabled = set(re.findall(r"^#define CONFIG_(\w+) 1$", config.read_text(), re.M))
    required = {"H264_DECODER", "HEVC_DECODER", "LIBDAV1D_DECODER", "AAC_DECODER",
                "PCM_ALAW_DECODER", "PCM_MULAW_DECODER", "FLV_DEMUXER", "RTSP_DEMUXER",
                "RTMP_PROTOCOL", "HLS_DEMUXER"}
    forbidden = {name.upper() + "_ENCODER" for name in video_encoders(Path("work/src/ffmpeg"))}
    # No external video encoding libraries are allowed in the LGPL profile.
    extra = {name for name in enabled if name.startswith("LIB") and name.endswith("_ENCODER")}
    if required - enabled or enabled & forbidden or extra:
        raise ValueError(f"missing {required - enabled}, unwanted {(enabled & forbidden) | extra}")
    print("Verified FFmpeg playback profile including AV1/dav1d")


if __name__ == "__main__":
    if len(sys.argv) == 1:
        patch_recipe(Path.cwd())
    else:
        verify(Path(sys.argv[1]))
