//go:build linux || darwin

package desktop

import "syscall"

func processGone(pid int) bool { return syscall.Kill(pid, 0) == syscall.ESRCH }
