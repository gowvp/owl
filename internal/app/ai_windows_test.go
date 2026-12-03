package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The Windows Actions runner has a real Python interpreter. Simulate the
// common dependency-import failure in a disposable analysis directory and
// verify each invocation runs without a console window.
func TestOptionalAIWindowsFailure(t *testing.T) {
	if findOptionalPython("windows", exec.LookPath) == "" {
		if os.Getenv("OWL_REQUIRE_WINDOWS_AI_TEST") == "1" {
			t.Fatal("Windows CI must provide real Python")
		}
		t.Skip("real Python interpreter unavailable")
	}
	dir := t.TempDir()
	script := `import ctypes
import time
with open("attempts.txt", "a", encoding="utf-8") as f:
    f.write(f"{time.monotonic_ns()} {ctypes.windll.kernel32.GetConsoleWindow()}\n")
print("fixture AI started, console-cp=", ctypes.windll.kernel32.GetConsoleCP(), flush=True)
raise ModuleNotFoundError("fixture: missing AI dependency")
`
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "logs", "ai-python.log")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	setupAIClient(ctx, "", false, dir, true, logPath)
	if ctx.Err() != nil {
		t.Fatal("AI supervisor did not stop repeated startup failures")
	}
	attempts, err := os.ReadFile(filepath.Join(dir, "attempts.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// A real Python process records each start using Windows' monotonic clock.
	lines := strings.Split(strings.TrimSpace(string(attempts)), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected six attempts, got %d: %q", len(lines), attempts)
	}
	var previous int64
	for i, line := range lines {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[1] != "0" {
			t.Fatalf("attempt %d created a console window: %q", i+1, line)
		}
		stamp, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			t.Fatalf("invalid monotonic timestamp: %v", err)
		}
		if i > 0 {
			interval := time.Duration(stamp - previous)
			if interval < 10*time.Second {
				t.Fatalf("attempts %d and %d only %v apart", i, i+1, interval)
			}
			t.Logf("Windows Python retries %d -> %d: %v", i, i+1, interval)
		}
		previous = stamp
	}
	output, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(output), "ModuleNotFoundError: fixture: missing AI dependency") {
		t.Fatalf("missing Python diagnosis: %v: %s", err, output)
	}
	t.Log("Real Windows Python: 6 startup failures, retry intervals >=10s, no console HWND; traceback retained in ai-python.log")
}
