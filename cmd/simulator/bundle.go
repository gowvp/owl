//go:build simulator && bundledffmpeg

package main

import _ "embed"

//go:embed ffmpeg.bin
var bundledFFmpeg []byte

func init() { ffmpegData = bundledFFmpeg }
