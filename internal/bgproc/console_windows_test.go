package bgproc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestHideConsolePreservesAttributes(t *testing.T) {
	cmd := exec.Command("unused")
	attrs := &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	cmd.SysProcAttr = attrs
	HideConsole(cmd)
	if cmd.SysProcAttr != attrs || !attrs.HideWindow || attrs.CreationFlags&windows.CREATE_NO_WINDOW == 0 || attrs.CreationFlags&windows.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Fatalf("unexpected attributes: %+v", attrs)
	}
}

// Run the real console-subsystem test executable as a child and query the
// Windows console APIs inside it. This verifies behavior, not just flags.
func TestBackgroundWindowsConsole(t *testing.T) {
	if os.Getenv("OWL_TEST_CONSOLE_CHILD") == "1" {
		kernel := windows.NewLazySystemDLL("kernel32.dll")
		window, _, _ := kernel.NewProc("GetConsoleWindow").Call()
		cp, _, _ := kernel.NewProc("GetConsoleCP").Call()
		fmt.Printf("console-window=%d console-cp=%d\n", window, cp)
		// CREATE_NO_WINDOW can still provide a console code page without
		// allocating a console HWND. The visible-window regression is about HWND.
		if window != 0 {
			os.Exit(3)
		}
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := CommandContext(ctx, os.Args[0], "-test.run=^TestBackgroundWindowsConsole$")
	cmd.Env = append(os.Environ(), "OWL_TEST_CONSOLE_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "console-window=0 console-cp=") {
		t.Fatalf("background child had a console: %v: %s", err, out)
	}
	t.Logf("Real Windows subprocess: %s", out)
}
