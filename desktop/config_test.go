package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/owl/internal/conf"
)

func testLayout(t *testing.T) Layout {
	t.Helper()
	root := t.TempDir()
	layout := Layout{Data: filepath.Join(root, "data"), Assets: filepath.Join(root, "assets")}
	for _, path := range []string{filepath.Join(layout.Assets, "www", "index.html"), layout.MediaExecutable()} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return layout
}

func TestPrepareConfigAndMedia(t *testing.T) {
	l := testLayout(t)
	bc, err := l.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if bc.ConfigDir != filepath.Join(l.Data, "configs") || bc.WebDir != filepath.Join(l.Assets, "www") {
		t.Fatalf("unexpected paths: %+v", bc)
	}
	p := filepath.Join(bc.ConfigDir, "zlm.ini")
	contents, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{"secret=" + bc.Media.Secret, "port=18080", "port=18554", "tcpPort=20000", "port_range=20001-20100"} {
		if !strings.Contains(string(contents), term) {
			t.Errorf("missing %s", term)
		}
	}
	if bc.Media.Secret == "" {
		t.Fatal("empty secret")
	}
	bc.Server.AI.Disabled = true
	if err := conf.WriteConfig(bc, bc.ConfigPath); err != nil {
		t.Fatal(err)
	}
	updated := append(contents, []byte("\n# user edit\n")...)
	if err := os.WriteFile(p, updated, 0600); err != nil {
		t.Fatal(err)
	}
	next, err := l.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	if !next.Server.AI.Disabled || next.Media.Secret != bc.Media.Secret {
		t.Fatal("configuration reset")
	}
	after, err := os.ReadFile(p)
	if err != nil || string(after) != string(updated) {
		t.Fatal("zlm configuration overwritten")
	}
}

func TestMissingAssets(t *testing.T) {
	l := testLayout(t)
	if err := os.Remove(l.MediaExecutable()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Prepare(); err == nil {
		t.Fatal("expected missing ZLM error")
	}
}

func TestMismatchedMediaPort(t *testing.T) {
	l := testLayout(t)
	bc, err := l.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	bc.Media.HTTPPort++
	if err := conf.WriteConfig(bc, bc.ConfigPath); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Prepare(); err == nil {
		t.Fatal("expected a mismatched HTTP port error")
	}
}
