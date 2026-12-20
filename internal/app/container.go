package app

import (
	"io/fs"
	"strings"
)

// inContainer detects the Linux runtime, not whether a browser is in a WebView.
func inContainer(root fs.FS) bool {
	for _, path := range []string{".dockerenv", "run/.containerenv", "run/systemd/container"} {
		if _, err := fs.Stat(root, path); err == nil {
			return true
		}
	}
	cgroup, err := fs.ReadFile(root, "proc/1/cgroup")
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(cgroup), "\n") {
		_, rest, _ := strings.Cut(line, ":")
		_, path, _ := strings.Cut(rest, ":")
		for part := range strings.SplitSeq(path, "/") {
			if part == "docker" || part == "lxc" || part == "kubepods" || part == "kubepods.slice" ||
				strings.HasPrefix(part, "kubepods-") || strings.HasPrefix(part, "docker-") ||
				strings.HasPrefix(part, "libpod-") || strings.HasPrefix(part, "cri-containerd-") {
				return true
			}
		}
	}
	return false
}
