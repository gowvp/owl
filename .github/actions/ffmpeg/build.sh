#!/usr/bin/env bash
# Two independent minimal builds, with static FFmpeg libraries.
set -euo pipefail
root=$(cd "$(dirname "$0")/../../.." && pwd)
case "$1" in
 simulator)
    dst="$root/cmd/simulator/ffmpeg.bin"
    profile=(--disable-network --enable-protocol=file,pipe --enable-demuxer=mov --enable-muxer=mpeg2vob
      --enable-parser=h264,hevc --enable-bsf=h264_mp4toannexb,hevc_mp4toannexb --disable-swscale --disable-swresample)
    mux=vob ;;
 snapshot)
    mkdir -p "$root/build"
    dst="$root/build/ffmpeg-snap"
    profile=(--enable-protocol=file,pipe,rtmp,rtp,http,tcp,udp --enable-demuxer=rtsp,rtp,flv,mpegts,mpegps,h264,hevc
      --enable-muxer=mjpeg --enable-parser=h264,hevc,mjpeg --enable-decoder=h264,hevc,mjpeg --enable-encoder=mjpeg --enable-filter=scale)
    mux=mjpeg ;;
 *) exit 2 ;;
esac
src=$(mktemp -d)
trap 'rm -rf "$src"' EXIT
cd "$src"
curl -fsSL --retry 3 https://codeload.github.com/FFmpeg/FFmpeg/tar.gz/refs/tags/n4.4.6 -o source.tar.gz
sum=9cdeaab9ddc0c0ddb63bad319adc977eba8ac946b15d5b4d9635222d8ba27a8b
if command -v sha256sum >/dev/null; then
 echo "$sum  source.tar.gz" | sha256sum -c -
else
 echo "$sum  source.tar.gz" | shasum -a 256 -c -
fi
tar -xzf source.tar.gz --strip-components=1
exe=ffmpeg
case "$(uname -s)" in
  MINGW*|MSYS*)
    exe=ffmpeg.exe
    if [[ $1 == snapshot ]]; then dst+=.exe; fi
    profile+=(--target-os=mingw32 --arch=x86_64 --extra-ldflags=-static)
    ;;
esac
./configure --disable-everything --disable-autodetect --disable-doc --disable-debug \
  --disable-ffprobe --disable-ffplay --disable-x86asm --enable-small --enable-ffmpeg "${profile[@]}"
make -j4 "$exe"
if [[ $(uname -s) == Darwin ]]; then codesign --force --sign - "$exe"; fi
./"$exe" -version
./"$exe" -muxers 2>/dev/null | grep -w "$mux"
cp "$exe" "$dst"
