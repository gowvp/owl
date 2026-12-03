//go:build linux || darwin || windows

package desktop

import (
	"bufio"
	"encoding/json"
	"github.com/gowvp/owl/desktop/player"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The fake MediaServer is the test executable in a special mode so the same
// test works on Windows, Linux and macOS without shell scripts.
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

	if len(os.Args) == 5 && os.Args[1] == "-c" && os.Getenv("OWL_TEST_GUARDIAN") == "1" {
		if err := os.WriteFile(os.Args[2], []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			os.Exit(1)
		}
		for {
			time.Sleep(time.Second)
		}
	}
	os.Exit(m.Run())
}

// The host is killed without canceling a context or running any defer. The
// guardian must observe OS pipe closure and kill the child by itself.
func TestGuardianParentCrash(t *testing.T) {
	if os.Getenv("OWL_TEST_GUARDIAN") == "1" {
		if err := GuardMedia(os.Args[0], os.Getenv("OWL_TEST_PID_FILE"), os.TempDir(), os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}
	if os.Getenv("OWL_TEST_HOST") == "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestGuardianParentCrash$")
		cmd.Env = append(os.Environ(), "OWL_TEST_GUARDIAN=1")
		hideConsole(cmd)
		pipe, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer pipe.Close()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// Keep the pipe open until the test runner forcibly kills the host.
		_ = cmd.Wait()
		return
	}

	pidFile := filepath.Join(t.TempDir(), "child.pid")
	host := exec.Command(os.Args[0], "-test.run=^TestGuardianParentCrash$")
	host.Env = append(os.Environ(), "OWL_TEST_HOST=1", "OWL_TEST_PID_FILE="+pidFile)
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	defer host.Process.Kill()
	var pid int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(pidFile)
		if err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatal("child never started")
	}
	defer func() {
		if !processGone(pid) {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
				_ = p.Release()
			}
		}
	}()
	if err := host.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = host.Wait()
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if processGone(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("child survived forced parent termination")
}
