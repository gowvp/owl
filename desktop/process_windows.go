package desktop

import (
	"os/exec"

	"github.com/gowvp/owl/internal/bgproc"
)

func hideConsole(cmd *exec.Cmd) {
	bgproc.HideConsole(cmd)
}

func configureMediaProcess(cmd *exec.Cmd) { hideConsole(cmd) }
func killMediaProcess(cmd *exec.Cmd)      { _ = cmd.Process.Kill() }
