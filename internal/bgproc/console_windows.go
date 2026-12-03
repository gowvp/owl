package bgproc

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// HideConsole preserves existing process attributes (credentials, handles,
// flags, etc.) and prevents Windows from creating a new console for a CLI
// executable launched from a GUI application.
func HideConsole(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}
