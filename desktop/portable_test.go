package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolvePortableLayout(t *testing.T) {
	root := t.TempDir()
	for _, goos := range []string{"windows", "linux"} {
		t.Run(goos, func(t *testing.T) {
			name := "owl"
			if goos == "windows" {
				name += ".exe"
			}
			l, err := resolveLayout(filepath.Join(root, name), goos, func() (string, error) {
				t.Fatal("portable layout depends on OS config dir")
				return "", errors.New("missing user directory")
			})
			if err != nil || l.Data != root || l.Assets != root || !l.Portable() {
				t.Fatalf("unexpected layout: %+v %v", l, err)
			}
		})
	}
	user := filepath.Join(root, "user")
	l, err := resolveLayout(filepath.Join(root, "owl.app", "Contents", "MacOS", "owl"), "darwin", func() (string, error) { return user, nil })
	if err != nil || l.Data != filepath.Join(user, "Owl") || l.Assets != filepath.Join(root, "owl.app", "Contents", "Resources") || l.Portable() {
		t.Fatalf("unexpected Mac layout: %+v %v", l, err)
	}
}

func TestPortableConfigMovesWithExecutable(t *testing.T) {
	initial := testLayout(t)
	initial.Data = initial.Assets
	bc, err := initial.Prepare()
	if err != nil {
		t.Fatal(err)
	}
	secret := bc.Media.Secret
	before, err := os.ReadFile(filepath.Join(initial.ConfigDir(), "zlm.ini"))
	if err != nil || !strings.Contains(string(before), "rootPath=../media") {
		t.Fatalf("nonportable config: %s %v", before, err)
	}
	if err := os.WriteFile(filepath.Join(initial.ConfigDir(), "data.db"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	moved := Layout{Assets: filepath.Join(filepath.Dir(initial.Assets), "moved")}
	moved.Data = moved.Assets
	if err := os.Rename(initial.Assets, moved.Assets); err != nil {
		t.Fatal(err)
	}
	bc, err = moved.Prepare()
	if err != nil || bc.Media.Secret != secret {
		t.Fatalf("config regenerated after move: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(moved.ConfigDir(), "data.db"))
	if err != nil || string(data) != "data" {
		t.Fatal("data not preserved", err)
	}
}

func TestImportLegacyConfigsDoesNotOverwrite(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "legacy")
	target := filepath.Join(root, "portable")
	source := filepath.Join(legacy, "configs")
	if err := os.MkdirAll(filepath.Join(source, "recordings"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"config.toml": "old config", "data.db": "old DB", "recordings/video.mp4": "old recording"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	l := Layout{Data: target, Assets: target}
	if err := l.ImportLegacyConfigs(legacy); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.toml", "data.db", "recordings/video.mp4"} {
		old, e1 := os.ReadFile(filepath.Join(source, name))
		new, e2 := os.ReadFile(filepath.Join(l.ConfigDir(), name))
		if e1 != nil || e2 != nil || string(old) != string(new) {
			t.Fatalf("legacy migration %s: %v %v", name, e1, e2)
		}
	}
	if err := os.WriteFile(filepath.Join(l.ConfigDir(), "config.toml"), []byte("new config"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := l.ImportLegacyConfigs(legacy); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(l.ConfigDir(), "config.toml"))
	if err != nil || string(b) != "new config" {
		t.Fatal("existing portable config overwritten")
	}
}

func TestRelocateLegacyMediaRoot(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "old")
	data := filepath.Join(root, "portable")
	ini := filepath.Join(root, "zlm.ini")
	original := "[http]\r\nrootPath=" + filepath.ToSlash(filepath.Join(legacy, "media")) + "\r\n[api]\r\nsnapRoot=./www/snap\r\n[protocol]\r\nhls_save_path=./www\r\nmp4_save_path=custom/recording\r\n"
	if err := os.WriteFile(ini, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := relocateMediaRoots(ini, data, legacy, true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(ini)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"rootPath=../media\r\n", "snapRoot=../media/snap\r\n", "hls_save_path=../media\r\n", "mp4_save_path=custom/recording\r\n"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing %q in %q", want, raw)
		}
	}
}
