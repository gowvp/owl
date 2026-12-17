#!/usr/bin/env bash
# Run inside a fresh checkout of jason-yau/mpv-prebuilt, without release credentials.
set -euo pipefail
profile=$(cd "$(dirname "$0")" && pwd)/profile.py
case "$1-$2" in
  windows-amd64)
    os=windows arch=x86_64
    LLVM_MINGW_HOME=$(bash scripts/setup-llvm-mingw.sh)
    export LLVM_MINGW_HOME PATH="$LLVM_MINGW_HOME/bin:$PATH"
    ;;
  darwin-arm64) os=macos arch=arm64 ;;
  linux-amd64) os=linux arch=x86_64 ;;
  linux-arm64) os=linux arch=arm64 ;;
  *) echo "Unsupported player target: $1-$2" >&2; exit 1 ;;
esac
bash scripts/download.sh
python3 "$profile"
bash scripts/build.sh --os "$os" --arch "$arch" --flavor lgpl --skip-download --version owl
python3 "$profile" "work/build/$os-$arch-lgpl/ffmpeg/config_components.h"
