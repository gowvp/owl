package player

import (
	"strings"
	"testing"
)

func TestOpenLibraryRequiresBundledFile(t *testing.T) {
	for _, mpv := range []bool{true, false} {
		lib, err := openLibrary(t.TempDir(), mpv)
		if err == nil {
			lib.close()
			t.Fatal("unexpected fallback to a system-installed player library")
		}
		if !strings.Contains(err.Error(), "bundled player library missing") {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}
