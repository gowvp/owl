//go:build !windows

package bgproc

import "os/exec"

func HideConsole(_ *exec.Cmd) {}
