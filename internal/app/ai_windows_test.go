package app

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/bgproc"
)

// Launch real Python once using the same Windows background command as AI.
// The regression test checks only whether a console window is allocated;
// it intentionally does not exercise start retries or delay timers.
func TestWindowsPythonNoConsole(t *testing.T) {
	python := findOptionalPython("windows", exec.LookPath)
	if python == "" {
		if os.Getenv("OWL_REQUIRE_WINDOWS_AI_TEST") == "1" {
			t.Fatal("Windows CI must provide real Python")
		}
		t.Skip("real Python interpreter unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := bgproc.CommandContext(ctx, python, "-c", `import ctypes; print(ctypes.windll.kernel32.GetConsoleWindow())`)
	output, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(output)) != "0" {
		t.Fatalf("Python background process created a console window: %v: %q", err, output)
	}
	t.Log("Real Windows Python: console-window=0")
}
