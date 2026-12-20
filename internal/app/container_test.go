package app

import (
	"testing"
	"testing/fstest"
)

func TestInContainer(t *testing.T) {
	for _, tt := range []struct {
		name string
		root fstest.MapFS
		want bool
	}{
		{"empty", fstest.MapFS{}, false},
		{"bare systemd", fstest.MapFS{"proc/1/cgroup": {Data: []byte("0::/init.scope\n")}}, false},
		{"Docker marker", fstest.MapFS{".dockerenv": {}}, true},
		{"Podman marker", fstest.MapFS{"run/.containerenv": {}}, true},
		{"systemd marker", fstest.MapFS{"run/systemd/container": {Data: []byte("lxc\n")}}, true},
		{"Docker cgroup", fstest.MapFS{"proc/1/cgroup": {Data: []byte("0::/system.slice/docker-123.scope\n")}}, true},
		{"Kubernetes cgroup", fstest.MapFS{"proc/1/cgroup": {Data: []byte("0::/kubepods.slice/kubepods-burstable.slice/cri-containerd-123.scope\n")}}, true},
		{"unrelated Docker service", fstest.MapFS{"proc/1/cgroup": {Data: []byte("0::/system.slice/docker.service\n")}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := inContainer(tt.root); got != tt.want {
				t.Fatalf("inContainer = %v, want %v", got, tt.want)
			}
		})
	}
}
