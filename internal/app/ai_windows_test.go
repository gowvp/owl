package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The Windows Actions runner has a real Python interpreter. Simulate the
// common dependency-import failure in a disposable analysis directory and
// verify each invocation runs without an attached console.
func TestOptionalAIWindowsFailure(t *testing.T) {
	if findOptionalPython("windows", exec.LookPath) == "" {
		if os.Getenv("OWL_REQUIRE_WINDOWS_AI_TEST") == "1" {
			t.Fatal("Windows CI must provide real Python")
		}
		t.Skip("real Python interpreter unavailable")
	}
	dir := t.TempDir()
	script := `import ctypes
with open("attempts.txt", "a", encoding="utf-8") as f:
    f.write(str(ctypes.windll.kernel32.GetConsoleCP()) + "," + str(ctypes.windll.kernel32.GetConsoleWindow()) + "\n")
print("fixture AI started", flush=True)
raise ModuleNotFoundError("fixture: missing AI dependency")
`
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "logs", "ai-python.log")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	setupAIClient(ctx, "", false, dir, true, logPath)
	if ctx.Err() != nil {
		t.Fatal("AI supervisor did not stop repeated startup failures")
	}
	attempts, err := os.ReadFile(filepath.Join(dir, "attempts.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(strings.ReplaceAll(string(attempts), "\r\n", "\n")) != "0,0\n0,0\n0,0" {
		t.Fatalf("expected three attempts without a console, got %q", attempts)
	}
	output, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(output), "ModuleNotFoundError: fixture: missing AI dependency") {
		t.Fatalf("missing Python diagnosis: %v: %s", err, output)
	}
	t.Log("Real Windows Python: 3 startup failures, no attached console; traceback retained in ai-python.log")
}
