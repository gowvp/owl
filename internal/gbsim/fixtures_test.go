package gbsim

import _ "embed"

//go:embed 640x360.h264
var mainFixture []byte

//go:embed 320x180.h264
var subFixture []byte

func init() { mainVideo, subVideo = mainFixture, subFixture }
