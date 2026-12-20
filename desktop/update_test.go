//go:build desktop

package desktop

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectDesktopUpdate(t *testing.T) {
	var release githubRelease
	digest := strings.Repeat("ab", 32)
	if err := json.Unmarshal([]byte(`{"tag_name":"v1.4.23","assets":[{"name":"owl-desktop-windows-amd64.zip","size":100,"digest":"sha256:`+digest+`","state":"uploaded"},{"name":"owl-desktop-darwin-arm64.dmg","size":100,"digest":"sha256:`+digest+`","state":"uploaded"},{"name":"owl-desktop-linux-arm64.tar.gz","size":100,"digest":"sha256:`+digest+`","state":"uploaded"}]}`), &release); err != nil {
		t.Fatal(err)
	}
	for _, target := range [][2]string{{"windows", "amd64"}, {"darwin", "arm64"}, {"linux", "arm64"}} {
		got := selectDesktopUpdate("v1.4.22", target[0], target[1], release)
		if got == nil || got.Asset != desktopAsset(target[0], target[1]) || got.SHA256 != digest {
			t.Fatalf("wrong asset for %v: %+v", target, got)
		}
	}
	if selectDesktopUpdate("v1.4.23", "windows", "amd64", release) != nil ||
		selectDesktopUpdate("v1.4.24", "windows", "amd64", release) != nil ||
		selectDesktopUpdate("dev", "windows", "amd64", release) != nil ||
		selectDesktopUpdate("v1.4.22", "linux", "amd64", release) != nil {
		t.Fatal("update should not be offered")
	}
	release.Prerelease = true
	if selectDesktopUpdate("v1.4.22", "windows", "amd64", release) != nil {
		t.Fatal("prerelease offered")
	}
	release.Prerelease = false
	release.Assets[0].Digest = ""
	if selectDesktopUpdate("v1.4.22", "windows", "amd64", release) != nil {
		t.Fatal("unverified asset offered")
	}
	if !isNewVersion("v1.9.0", "v1.10.0") {
		t.Fatal("numeric comparison failed")
	}
}

func TestWriteVerifiedUpdate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "download")
	data := []byte("fixture")
	sum := sha256.Sum256(data)
	if err := writeVerifiedUpdate(bytes.NewReader(data), p, int64(len(data)), hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("download mismatch")
	}
	_ = os.Remove(p)
	if err := writeVerifiedUpdate(bytes.NewReader(data), p, int64(len(data)), strings.Repeat("0", 64)); err == nil {
		t.Fatal("bad digest accepted")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("corrupt download retained")
	}
}

func TestExtractUpdateArchives(t *testing.T) {
	for _, kind := range []string{"zip", "tar.gz"} {
		t.Run(kind, func(t *testing.T) {
			d := t.TempDir()
			asset := "owl-desktop-linux-amd64." + kind
			prefix := strings.TrimSuffix(asset, "."+kind)
			archive := filepath.Join(d, asset)
			f, err := os.Create(archive)
			if err != nil {
				t.Fatal(err)
			}
			content := []byte("test application")
			if kind == "zip" {
				w := zip.NewWriter(f)
				h := &zip.FileHeader{Name: prefix + "/owl"}
				h.SetMode(0755)
				file, err := w.CreateHeader(h)
				if err != nil {
					t.Fatal(err)
				}
				_, _ = file.Write(content)
				_ = w.Close()
			} else {
				g := gzip.NewWriter(f)
				w := tar.NewWriter(g)
				if err := w.WriteHeader(&tar.Header{Name: prefix + "/owl", Mode: 0755, Size: int64(len(content))}); err != nil {
					t.Fatal(err)
				}
				_, _ = w.Write(content)
				_ = w.Close()
				_ = g.Close()
			}
			_ = f.Close()
			dest := filepath.Join(d, "payload")
			if err := extractUpdate(archive, dest, asset); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dest, "owl"))
			if err != nil || !bytes.Equal(got, content) {
				t.Fatal("extraction mismatch")
			}
		})
	}
}

func TestArchiveEntryValidation(t *testing.T) {
	root := t.TempDir()
	e := updateExtractor{root: root, prefix: "expected", files: map[string]bool{}}
	for _, name := range []string{"different/file", "expected/../unexpected", "expected/a//b", "expected/file:stream", "expected/a/./b"} {
		if err := e.put(name, false, 0600, 1, strings.NewReader("x")); err == nil {
			t.Errorf("invalid path accepted: %s", name)
		}
	}
	if err := e.put("expected/a", false, 0600, 1, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := e.put("expected/A", false, 0600, 1, strings.NewReader("x")); err == nil {
		t.Fatal("case-insensitive duplicate accepted")
	}
}

func TestUpdateTransactionRestoresOnFailure(t *testing.T) {
	d := t.TempDir()
	target, payload, backup := filepath.Join(d, "current"), filepath.Join(d, "payload"), filepath.Join(d, "backup")
	for _, dir := range []string{target, payload, backup} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"owl", "www", "zlm"} {
		if err := os.WriteFile(filepath.Join(target, name), []byte("old "+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(target, "user-data"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	// New payload initially only contains two of the three entries. A failed
	// install after a partial swap must restore the old files.
	for _, name := range []string{"owl", "www"} {
		if err := os.WriteFile(filepath.Join(payload, name), []byte("new "+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tx := updateTransaction{payload: payload, target: target, backup: backup}
	if err := tx.swap([]string{"owl", "www", "zlm"}, 0); err == nil {
		t.Fatal("expected incomplete install failure")
	}
	if err := tx.restore(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"owl", "www", "zlm"} {
		value, err := os.ReadFile(filepath.Join(target, name))
		if err != nil || string(value) != "old "+name {
			t.Fatalf("%s not restored: %s, %v", name, value, err)
		}
	}
	if value, err := os.ReadFile(filepath.Join(target, "user-data")); err != nil || string(value) != "keep" {
		t.Fatal("unrelated user file changed")
	}
	// A successful swap retains the backup and never changes user files.
	if err := os.WriteFile(filepath.Join(payload, "zlm"), []byte("new zlm"), 0600); err != nil {
		t.Fatal(err)
	}
	tx = updateTransaction{payload: payload, target: target, backup: backup}
	if err := tx.swap([]string{"owl", "www", "zlm"}, 0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"owl", "www", "zlm"} {
		value, _ := os.ReadFile(filepath.Join(target, name))
		old, _ := os.ReadFile(filepath.Join(backup, name))
		if string(value) != "new "+name || string(old) != "old "+name {
			t.Fatalf("%s incorrectly swapped", name)
		}
	}
}

func TestUpdatePayloadWithoutNativeMediaServer(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"www", "zlm", "player", "analysis"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"owl", "www/index.html", "zlm/ffmpeg-snap", "player/libmpv.so.2"} {
		if err := os.WriteFile(filepath.Join(root, file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateUpdatePayload(root, "linux"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "zlm", "ffmpeg-snap")); err != nil {
		t.Fatal(err)
	}
	if err := validateUpdatePayload(root, "linux"); err == nil {
		t.Fatal("update accepted missing FFmpeg helper")
	}
}

func TestActualReleasePackages(t *testing.T) {
	root := os.Getenv("OWL_TEST_RELEASE_PACKAGES")
	if root == "" {
		t.Skip("set OWL_TEST_RELEASE_PACKAGES to existing release archives")
	}
	for _, target := range [][2]string{{"windows", "amd64"}, {"linux", "amd64"}, {"linux", "arm64"}} {
		t.Run(target[0]+target[1], func(t *testing.T) {
			asset := desktopAsset(target[0], target[1])
			dest := filepath.Join(t.TempDir(), "payload")
			if err := extractUpdate(filepath.Join(root, asset), dest, asset); err != nil {
				t.Fatal(err)
			}
			if err := validateUpdatePayload(dest, target[0]); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWebUpdateAdapter(t *testing.T) {
	assets := t.TempDir()
	if err := os.Mkdir(filepath.Join(assets, "www"), 0700); err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(assets, "www", "index.html")
	original := []byte("<html><body>original</body></html>")
	if err := os.WriteFile(index, original, 0600); err != nil {
		t.Fatal(err)
	}
	h := WebUpdateHandler(assets, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	for _, tc := range []struct {
		path     string
		status   int
		contains string
	}{
		{"/web/", 200, "/__owl_desktop/update.js"},
		{"/web/index.html", 200, "/__owl_desktop/update.js"},
		{"/web/devices", 200, "/__owl_desktop/update.js"},
		{"/__owl_desktop/update.js", 200, "/app/desktop/version/check"},
		{"/health", 418, ""},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.contains) {
			t.Fatalf("%s: %d %s", tc.path, rec.Code, rec.Body)
		}
	}
	content, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(content, original) {
		t.Fatal("upstream html was modified")
	}
}

func TestPortableUpdateKeepsDataDirectories(t *testing.T) {
	for _, goos := range []string{"windows", "linux"} {
		t.Run(goos, func(t *testing.T) {
			root := t.TempDir()
			target, payload, backup := filepath.Join(root, "current"), filepath.Join(root, "payload"), filepath.Join(root, "backup")
			for _, dir := range []string{target, payload, backup} {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			entries := updateEntries(goos)
			for _, name := range entries {
				if err := os.WriteFile(filepath.Join(target, name), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(payload, name), []byte("new"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			data := []string{"configs/config.toml", "configs/zlm.ini", "configs/data.db", "configs/recordings/example.mp4", "media/example.mp4", "logs/zlm.log", "webview/preferences", "desktop.log", "update.log"}
			for _, name := range data {
				path := filepath.Join(target, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("user data"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			tx := updateTransaction{payload: payload, target: target, backup: backup}
			if err := tx.swap(entries, 0); err != nil {
				t.Fatal(err)
			}
			for _, name := range data {
				got, err := os.ReadFile(filepath.Join(target, filepath.FromSlash(name)))
				if err != nil || string(got) != "user data" {
					t.Fatalf("update changed %s: %v", name, err)
				}
			}
		})
	}
}
