package player

import (
	"bytes"
	"testing"
)

func TestFrameProtocol(t *testing.T) {
	for _, requested := range []int{-1, 320, 641, 1920} {
		w, h := FrameSize(requested, 0)
		if w < 320 || w > 1280 || w%16 != 0 || h != w*9/16 {
			t.Fatalf("invalid surface %dx%d", w, h)
		}
	}
	var pipe bytes.Buffer
	frame := []byte{1, 2, 3, 255, 4, 5, 6, 255}
	if err := WriteFrame(&pipe, frame); err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(&pipe, nil); err != nil {
		t.Fatal(err)
	}
	dst := make([]byte, len(frame))
	ok, err := ReadFrame(&pipe, dst)
	if !ok || err != nil || !bytes.Equal(frame, dst) {
		t.Fatalf("frame mismatch %v %v %v", ok, err, dst)
	}
	if ok, err := ReadFrame(&pipe, dst); ok || err != nil {
		t.Fatalf("invalid terminal packet %v %v", ok, err)
	}
	_ = WriteFrame(&pipe, frame)
	if _, err := ReadFrame(&pipe, make([]byte, 4)); err == nil {
		t.Fatal("invalid length accepted")
	}
}
