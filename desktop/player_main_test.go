//go:build linux || darwin || windows

package desktop

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/gowvp/owl/desktop/player"
)

// The test binary also acts as the mock player subprocess.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "--mpv-player" && os.Getenv("OWL_TEST_NATIVE_PLAYER") == "1" {
		reader := bufio.NewReader(os.Stdin)
		line, err := reader.ReadBytes('\n')
		if err != nil {
			os.Exit(2)
		}
		var request player.Request
		if json.Unmarshal(line, &request) != nil || request.URL == "" {
			os.Exit(2)
		}
		_ = json.NewEncoder(os.Stdout).Encode(player.Response{Ready: true, Width: request.Width, Height: request.Height})
		_ = player.WriteFrame(os.Stdout, make([]byte, request.Width*request.Height*4))
		_, _ = io.Copy(io.Discard, reader)
		_ = player.WriteFrame(os.Stdout, nil)
		_ = json.NewEncoder(os.Stdout).Encode(player.Response{})
		os.Exit(0)
	}

	os.Exit(m.Run())
}
