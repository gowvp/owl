package desktop

import (
	"os/exec"
	"syscall"
)

func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}

func configureMediaProcess(cmd *exec.Cmd) { hideConsole(cmd) }
func killMediaProcess(cmd *exec.Cmd)      { _ = cmd.Process.Kill() }
