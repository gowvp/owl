//go:build linux || darwin

package desktop

import (
	"os/exec"
	"syscall"
)

func hideConsole(cmd *exec.Cmd)           { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func configureMediaProcess(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
func killMediaProcess(cmd *exec.Cmd)      { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
