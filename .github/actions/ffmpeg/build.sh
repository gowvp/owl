#!/usr/bin/env bash
# Two independent minimal builds, with static FFmpeg libraries.
set -euo pipefail
root=$(cd "$(dirname "$0")/../../.." && pwd)
case "$1" in
 simulator)
    dst="$root/cmd/simulator/ffmpeg.bin"
    profile=(--enable-protocol=file,pipe,rtsp,rtp,rtmp,http,tcp,udp --enable-demuxer=mov,rtsp,rtp,flv,mpegts,aac,rawvideo
      --enable-muxer=mpeg2vob,mpegts --enable-parser=h264,hevc,aac
      --enable-bsf=h264_mp4toannexb,hevc_mp4toannexb,aac_adtstoasc
      --enable-decoder=h264,hevc,aac,pcm_alaw,pcm_mulaw,rawvideo --enable-filter=scale)
    mux=vob ;;
 snapshot)
    mkdir -p "$root/build"
    dst="$root/build/ffmpeg-snap"
    profile=(--enable-protocol=file,pipe,rtmp,rtp,http,tcp,udp --enable-demuxer=rtsp,rtp,flv,mpegts,mpegps,mov,h264,hevc,aac,rawvideo
      --enable-muxer=mjpeg,mpeg2vob,mpegts --enable-bsf=h264_mp4toannexb,hevc_mp4toannexb,aac_adtstoasc
      --enable-parser=h264,hevc,mjpeg,aac --enable-decoder=h264,hevc,mjpeg,aac,pcm_alaw,pcm_mulaw,rawvideo
      --enable-filter=scale)
    mux=mjpeg ;;
 *) exit 2 ;;
esac
src=$(mktemp -d)
trap 'rm -rf "$src"' EXIT
jobs=${JOBS:-$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4)}
verify_sha() {
 if command -v sha256sum >/dev/null; then
  echo "$2  $1" | sha256sum -c -
 else
  echo "$2  $1" | shasum -a 256 -c -
 fi
}
curl -4 -fsSL --retry 3 https://codeload.github.com/FFmpeg/FFmpeg/tar.gz/refs/tags/n4.4.6 -o "$src/source.tar.gz"
verify_sha "$src/source.tar.gz" 9cdeaab9ddc0c0ddb63bad319adc977eba8ac946b15d5b4d9635222d8ba27a8b

# Optional live transcode uses libx264 for a WebRTC-friendly baseline stream.
curl -4 -fsSL --retry 3 https://codeload.github.com/mirror/x264/tar.gz/c24e06c2e184345ceb33eb20a15d1024d9fd3497 -o "$src/x264.tar.gz"
verify_sha "$src/x264.tar.gz" 090d730e867fc63631782a1287974635d1237d0fa7c6fd1d09fd543620a56689
x264dir="$src/x264"
mkdir -p "$x264dir"
tar -xzf "$src/x264.tar.gz" --strip-components=1 -C "$x264dir"
case "$(uname -s)" in
 MINGW*|MSYS*)
  (cd "$x264dir" && CC=x86_64-w64-mingw32-gcc AR=ar RANLIB=ranlib STRIP=strip STRINGS=strings \
    ./configure --host=x86_64-w64-mingw32 --enable-static --disable-cli --disable-asm --disable-opencl)
  ;;
 *)
  (cd "$x264dir" && ./configure --enable-static --disable-cli --disable-asm --disable-opencl)
  ;;
esac
(cd "$x264dir" && : > .depend && make -o .depend -j"$jobs" >/dev/null)

# NVIDIA NVENC headers (header-only, runtime loads the driver DLL/SO dynamically).
curl -4 -fsSL --retry 3 https://codeload.github.com/FFmpeg/nv-codec-headers/tar.gz/refs/tags/n11.1.5.1 -o "$src/nv.tar.gz"
verify_sha "$src/nv.tar.gz" d095fbd56aa93772471a323be0ebe65504a0f43f06c76a30b6d25da77b06ae9c
nvdir="$src/nv"
mkdir -p "$nvdir" "$src/ffpc"
tar -xzf "$src/nv.tar.gz" --strip-components=1 -C "$nvdir"
nvprefix="$nvdir"
if command -v cygpath >/dev/null 2>&1; then nvprefix=$(cygpath -m "$nvdir"); fi
cat > "$src/ffpc/ffnvcodec.pc" <<EOF
prefix=$nvprefix
includedir=\${prefix}/include
Name: ffncodec
Description: FFmpeg nvidia headers
Version: 11.1.5.1
Cflags: -I\${includedir}
EOF
pkg_path="$src/ffpc"
if [ -d /mingw64/lib/pkgconfig ]; then pkg_path="$pkg_path:/mingw64/lib/pkgconfig"; fi
export PKG_CONFIG_PATH="$pkg_path${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"

# Hardware encoder capabilities: only enable what this platform/toolchain provides.
# Windows MSYS2 needs: pkgconf mingw-w64-x86_64-amf-headers mingw-w64-x86_64-libmfx.
cc_bin=${CC:-cc}
encoders="libx264"
[[ $1 == snapshot ]] && encoders="mjpeg,$encoders"
hw_flags=()
expect_nvenc=0 expect_amf=0 expect_qsv=0 expect_vt=0
case "$(uname -s)" in
 Darwin*)
  encoders="$encoders,h264_videotoolbox"
  expect_vt=1
  ;;
 *)
  if command -v pkg-config >/dev/null 2>&1; then
   encoders="$encoders,h264_nvenc"
   hw_flags+=(--enable-ffnvcodec --enable-nvenc)
   expect_nvenc=1
  fi
  ;;
esac
if printf '#include <AMF/core/Factory.h>\n' | "$cc_bin" -x c -E - >/dev/null 2>&1; then
 encoders="$encoders,h264_amf"
 hw_flags+=(--enable-amf)
 expect_amf=1
fi
if command -v pkg-config >/dev/null 2>&1 && pkg-config --exists libmfx 2>/dev/null \
  && printf '#include <mfx/mfxvideo.h>\n' | "$cc_bin" -x c -E - >/dev/null 2>&1; then
 encoders="$encoders,h264_qsv"
 hw_flags+=(--enable-libmfx)
 expect_qsv=1
fi
profile+=(--enable-encoder="$encoders")
if [ ${#hw_flags[@]} -gt 0 ]; then profile+=("${hw_flags[@]}"); fi

tar -xzf "$src/source.tar.gz" --strip-components=1 -C "$src"
cd "$src"
exe=ffmpeg
case "$(uname -s)" in
  MINGW*|MSYS*)
    exe=ffmpeg.exe
    if [[ $1 == snapshot ]]; then dst+=.exe; fi
    profile+=(--target-os=mingw32 --arch=x86_64 --extra-ldflags=-static)
    ;;
esac
./configure --disable-everything --disable-autodetect --disable-doc --disable-debug \
  --disable-ffprobe --disable-ffplay --disable-x86asm --enable-small --enable-ffmpeg \
  --enable-gpl --enable-libx264 --pkg-config-flags=--static \
  --extra-cflags="-I$x264dir" --extra-ldflags="-L$x264dir" \
  "${profile[@]}"
make -j"$jobs" "$exe"
if [[ $(uname -s) == Darwin ]]; then codesign --force --sign - "$exe"; fi
./"$exe" -version
./"$exe" -muxers 2>/dev/null | grep -w "$mux"
./"$exe" -demuxers 2>/dev/null | grep -w aac
./"$exe" -demuxers 2>/dev/null | grep -w rawvideo
./"$exe" -encoders 2>/dev/null | grep -w libx264
if [ "$expect_nvenc" -eq 1 ]; then ./"$exe" -encoders 2>/dev/null | grep -w h264_nvenc; fi
if [ "$expect_amf" -eq 1 ]; then ./"$exe" -encoders 2>/dev/null | grep -w h264_amf; fi
if [ "$expect_qsv" -eq 1 ]; then ./"$exe" -encoders 2>/dev/null | grep -w h264_qsv; fi
if [ "$expect_vt" -eq 1 ]; then ./"$exe" -encoders 2>/dev/null | grep -w h264_videotoolbox; fi
if [[ $1 == snapshot ]]; then
 ./"$exe" -muxers 2>/dev/null | grep -w vob
fi
cp "$exe" "$dst"

# Package the small native Windows probe with the toolchain already used here.
# Unix uses a shell script and does not need a compiled compatibility binary.
if [[ $1 == snapshot && $exe == ffmpeg.exe ]]; then
 gcc -Os -s -nostdlib -Wl,--entry,mainCRTStartup -o "$root/build/owl-legacy-probe.exe" \
  "$root/desktop/legacy-probe/probe.c" -lkernel32 -lshell32
fi
