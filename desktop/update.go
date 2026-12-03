//go:build desktop

package desktop

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	updateRepository = "https://github.com/gowvp/owl"
	updateAPI        = "https://api.github.com/repos/gowvp/owl/releases/latest"
	maxUpdateSize    = 256 << 20
	maxExpandedSize  = 1 << 30
	maxUpdateFiles   = 20000
)

var releaseVersion = regexp.MustCompile(`^v?([0-9]{1,9})\.([0-9]{1,9})\.([0-9]{1,9})$`)

// DesktopUpdate is selected only from the official published GitHub release.
// The asset digest is supplied by GitHub itself, not by a network caller.
type DesktopUpdate struct {
	Version, URL, Asset, SHA256, Description string
	Size                                     int64
}

func versionParts(s string) ([3]int, bool) {
	var parts [3]int
	m := releaseVersion.FindStringSubmatch(s)
	if m == nil {
		return parts, false
	}
	for i := range parts {
		parts[i], _ = strconv.Atoi(m[i+1])
	}
	return parts, true
}

func isNewVersion(current, latest string) bool {
	a, ok := versionParts(current)
	b, valid := versionParts(latest)
	if !ok || !valid {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return b[i] > a[i]
		}
	}
	return false
}

func desktopAsset(goos, arch string) string {
	switch goos + "/" + arch {
	case "windows/amd64":
		return "owl-desktop-windows-amd64.zip"
	case "darwin/arm64":
		return "owl-desktop-darwin-arm64.dmg"
	case "linux/amd64", "linux/arm64":
		return "owl-desktop-linux-" + arch + ".tar.gz"
	default:
		return ""
	}
}

type githubRelease struct {
	Tag        string `json:"tag_name"`
	Body       string `json:"body"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		Digest string `json:"digest"`
		State  string `json:"state"`
	} `json:"assets"`
}

func selectDesktopUpdate(current, goos, arch string, rel githubRelease) *DesktopUpdate {
	if rel.Draft || rel.Prerelease || !isNewVersion(current, rel.Tag) {
		return nil
	}
	name := desktopAsset(goos, arch)
	if name == "" {
		return nil
	}
	for _, a := range rel.Assets {
		digest, ok := strings.CutPrefix(a.Digest, "sha256:")
		if !ok {
			continue
		}
		hash, err := hex.DecodeString(digest)
		if a.Name == name && a.State == "uploaded" && a.Size > 0 && a.Size <= maxUpdateSize &&
			err == nil && len(hash) == sha256.Size {
			return &DesktopUpdate{Version: rel.Tag, Asset: name, Size: a.Size, SHA256: strings.ToLower(digest), Description: rel.Body,
				URL: updateRepository + "/releases/download/" + rel.Tag + "/" + name}
		}
	}
	// Release was published before its platform-specific artifact was ready.
	return nil
}

func updateHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 6 || req.URL.Scheme != "https" || req.URL.User != nil {
			return errors.New("invalid update download redirect")
		}
		switch req.URL.Hostname() {
		case "github.com", "api.github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com", "github-releases.githubusercontent.com":
			return nil
		default:
			return errors.New("unexpected update download host")
		}
	}}
}

func CheckDesktopUpdate(ctx context.Context, current string) (*DesktopUpdate, error) {
	if _, ok := versionParts(current); !ok {
		return nil, nil // development builds must never upgrade themselves
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, updateAPI, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "owl-desktop-updater")
	resp, err := updateHTTPClient(20 * time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release check: HTTP %d", resp.StatusCode)
	}
	var release githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&release); err != nil {
		return nil, err
	}
	return selectDesktopUpdate(current, runtime.GOOS, runtime.GOARCH, release), nil
}

type updateProgressReader struct {
	r            io.Reader
	total, count int64
	last         time.Time
	progress     func(int64, int64)
}

func (r *updateProgressReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.count += int64(n)
	if r.progress != nil && (time.Since(r.last) >= 200*time.Millisecond || r.count == r.total) {
		r.progress(r.count, r.total)
		r.last = time.Now()
	}
	return n, err
}

func downloadUpdate(ctx context.Context, update DesktopUpdate, path string, progress func(int64, int64)) error {
	expected := updateRepository + "/releases/download/" + update.Version + "/" + update.Asset
	u, err := url.Parse(update.URL)
	if _, valid := versionParts(update.Version); !valid || err != nil ||
		u.String() != expected || update.Asset != desktopAsset(runtime.GOOS, runtime.GOARCH) ||
		update.Size <= 0 || update.Size > maxUpdateSize {
		return errors.New("invalid desktop update asset")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, expected, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "owl-desktop-updater")
	resp, err := updateHTTPClient(10 * time.Minute).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("update download: HTTP %d", resp.StatusCode)
	}
	return writeVerifiedUpdate(&updateProgressReader{r: resp.Body, total: update.Size, progress: progress}, path, update.Size, update.SHA256)
}

func writeVerifiedUpdate(r io.Reader, path string, size int64, digest string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, size+1))
	err = errors.Join(err, f.Close())
	if err != nil || n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		_ = os.Remove(path)
		if err != nil {
			return err
		}
		return errors.New("desktop update size or SHA256 mismatch")
	}
	return nil
}

// An update archive may only contain regular files/dirs inside its expected
// package root. Bound decompression and reject links, collisions and escapes.
type updateExtractor struct {
	root, prefix string
	files        map[string]bool
	size         int64
	count        int
}

func (e *updateExtractor) put(name string, dir bool, mode os.FileMode, size int64, r io.Reader) error {
	e.count++
	if e.count > maxUpdateFiles {
		return errors.New("too many update archive entries")
	}
	name = strings.TrimSuffix(name, "/")
	if name == e.prefix && dir {
		return nil
	}
	rest, ok := strings.CutPrefix(name, e.prefix+"/")
	if !ok || rest == "" || strings.ContainsAny(rest, "\\:\x00") || !filepath.IsLocal(filepath.FromSlash(rest)) {
		return errors.New("invalid update archive path")
	}
	// Split before normalization so traversal and ambiguous names are rejected.
	for _, part := range strings.Split(rest, "/") {
		if part == "" || part == "." || part == ".." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return errors.New("invalid update archive entry")
		}
	}
	key := strings.ToLower(rest)
	if e.files[key] || len(e.files) >= maxUpdateFiles || size < 0 || size > maxExpandedSize-e.size {
		return errors.New("duplicate or oversized update archive")
	}
	e.files[key] = true
	e.size += size
	target := filepath.Join(e.root, filepath.FromSlash(rest))
	if dir {
		return os.MkdirAll(target, 0755)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|mode.Perm()&0755)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, size+1))
	err = errors.Join(err, f.Close())
	if err != nil || n != size {
		return fmt.Errorf("invalid archive entry size: %w", err)
	}
	return nil
}

func extractUpdate(archive, dest, asset string) error {
	prefix := strings.TrimSuffix(strings.TrimSuffix(asset, ".zip"), ".tar.gz")
	e := updateExtractor{root: dest, prefix: prefix, files: make(map[string]bool)}
	if err := os.Mkdir(dest, 0700); err != nil {
		return err
	}
	if strings.HasSuffix(asset, ".zip") {
		z, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer z.Close()
		for _, f := range z.File {
			mode := f.Mode()
			if !(mode.IsRegular() || mode.IsDir()) || f.UncompressedSize64 > maxExpandedSize {
				return errors.New("unsupported ZIP entry")
			}
			if mode.IsDir() {
				if err := e.put(f.Name, true, mode, 0, nil); err != nil {
					return err
				}
				continue
			}
			r, err := f.Open()
			if err != nil {
				return err
			}
			err = e.put(f.Name, false, mode, int64(f.UncompressedSize64), r)
			err = errors.Join(err, r.Close())
			if err != nil {
				return err
			}
		}
		return nil
	}
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	g, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer g.Close()
	t := tar.NewReader(g)
	for {
		h, err := t.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
			return errors.New("unsupported tar entry")
		}
		if err := e.put(h.Name, h.Typeflag == tar.TypeDir, os.FileMode(h.Mode), h.Size, t); err != nil {
			return err
		}
	}
	return nil
}

func installRoot(exe, goos string) (string, error) {
	exe, err := filepath.Abs(exe)
	if err != nil {
		return "", err
	}
	name := "owl"
	if goos == "windows" {
		name += ".exe"
	}
	if filepath.Base(exe) != name {
		return "", errors.New("not a packaged owl executable")
	}
	if goos == "darwin" {
		macos := filepath.Dir(exe)
		contents := filepath.Dir(macos)
		app := filepath.Dir(contents)
		if filepath.Base(macos) != "MacOS" || filepath.Base(contents) != "Contents" || filepath.Base(app) != "owl.app" {
			return "", errors.New("not an installed owl.app")
		}
		return app, nil
	}
	return filepath.Dir(exe), nil
}

func updateEntries(goos string) []string {
	if goos == "darwin" {
		return []string{"owl.app"}
	}
	exe := "owl"
	if goos == "windows" {
		exe += ".exe"
	}
	return []string{exe, "www", "zlm", "player", "analysis"}
}

func validateUpdatePayload(payload, goos string) error {
	entries, err := os.ReadDir(payload)
	if err != nil {
		return err
	}
	expected := updateEntries(goos)
	if len(entries) != len(expected) {
		return errors.New("unexpected update payload layout")
	}
	for _, name := range expected {
		info, err := os.Lstat(filepath.Join(payload, name))
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("missing update entry %s", name)
		}
		if name == "owl" || name == "owl.exe" {
			if !info.Mode().IsRegular() {
				return errors.New("invalid update executable")
			}
		} else if !info.IsDir() {
			return fmt.Errorf("invalid update directory %s", name)
		}
	}
	assets := payload
	if goos == "darwin" {
		assets = filepath.Join(payload, "owl.app", "Contents", "Resources")
		info, err := os.Stat(filepath.Join(payload, "owl.app", "Contents", "MacOS", "owl"))
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("invalid updated application bundle")
		}
	}
	lib := map[string]string{"windows": "libmpv-2.dll", "linux": "libmpv.so.2", "darwin": "libmpv.2.dylib"}[goos]
	media := "MediaServer"
	if goos == "windows" {
		media += ".exe"
	}
	for _, name := range []string{filepath.Join("www", "index.html"), filepath.Join("zlm", media), filepath.Join("player", lib)} {
		info, err := os.Stat(filepath.Join(assets, name))
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("missing updated asset %s", name)
		}
	}
	return nil
}

func stageMacUpdate(ctx context.Context, archive, payload, stage string) error {
	mount := filepath.Join(stage, "mount")
	if err := os.Mkdir(mount, 0700); err != nil {
		return err
	}
	if output, err := exec.CommandContext(ctx, "hdiutil", "attach", "-readonly", "-nobrowse", "-mountpoint", mount, archive).CombinedOutput(); err != nil {
		return fmt.Errorf("mount update DMG: %w: %s", err, output)
	}
	defer exec.Command("hdiutil", "detach", mount).Run()
	if err := os.Mkdir(payload, 0700); err != nil {
		return err
	}
	app := filepath.Join(payload, "owl.app")
	if out, err := exec.CommandContext(ctx, "ditto", filepath.Join(mount, "owl.app"), app).CombinedOutput(); err != nil {
		return fmt.Errorf("copy update app: %w: %s", err, out)
	}
	if out, err := exec.CommandContext(ctx, "codesign", "--verify", "--deep", "--strict", app).CombinedOutput(); err != nil {
		return fmt.Errorf("updated app signature verification: %w: %s", err, out)
	}
	return nil
}

// UpdateActivation owns the pipe to the detached helper. Only sending the
// explicit commit message after graceful shutdown permits installation.
type UpdateActivation struct {
	pipe io.WriteCloser
}

func (a *UpdateActivation) Complete(apply bool) {
	if apply {
		_, _ = io.WriteString(a.pipe, "apply\n")
	}
	_ = a.pipe.Close()
}

func PrepareDesktopUpdate(ctx context.Context, layout Layout, update DesktopUpdate, progress func(int64, int64)) (*UpdateActivation, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	root, err := installRoot(exe, runtime.GOOS)
	if err != nil {
		return nil, err
	}
	parent := root
	if runtime.GOOS == "darwin" {
		parent = filepath.Dir(root)
	}
	stage, err := os.MkdirTemp(parent, ".owl-update-")
	if err != nil {
		return nil, fmt.Errorf("application directory is not writable: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(stage)
		}
	}()
	archive := filepath.Join(stage, update.Asset)
	if err := downloadUpdate(ctx, update, archive, progress); err != nil {
		return nil, err
	}
	payload := filepath.Join(stage, "payload")
	if runtime.GOOS == "darwin" {
		err = stageMacUpdate(ctx, archive, payload, stage)
	} else {
		err = extractUpdate(archive, payload, update.Asset)
	}
	if err != nil {
		return nil, err
	}
	if err := validateUpdatePayload(payload, runtime.GOOS); err != nil {
		return nil, err
	}
	// Probe the staged native runtime after checksum verification, before
	// stopping the live service. A mispackaged release must not be installed.
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	appRoot, assets := payload, payload
	if runtime.GOOS == "darwin" {
		appRoot = filepath.Join(payload, "owl.app")
		assets = filepath.Join(appRoot, "Contents", "Resources")
	}
	media := "MediaServer"
	if runtime.GOOS == "windows" {
		media += ".exe"
	}
	for _, args := range [][]string{
		{updatedExecutable(appRoot, runtime.GOOS), "--mpv-probe", filepath.Join(assets, "player")},
		{filepath.Join(assets, "zlm", media), "-v"},
	} {
		probe := exec.CommandContext(probeCtx, args[0], args[1:]...)
		hideConsole(probe)
		probe.Dir = filepath.Dir(args[0])
		if output, err := probe.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("updated runtime verification failed: %w: %s", err, output)
		}
	}

	// The running Windows exe cannot rename itself. Use a temporary copy
	// outside the entries being replaced. Unix can retain the running inode.
	helper := exe
	if runtime.GOOS == "windows" {
		helper = filepath.Join(stage, filepath.Base(exe))
		if err := copyUpdateHelper(exe, helper); err != nil {
			return nil, err
		}
	}
	logFile, err := os.OpenFile(filepath.Join(layout.Data, "update.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()
	cmd := exec.Command(helper, "--apply-update", stage, root)
	hideConsole(cmd)
	cmd.Dir = stage
	cmd.Stdout, cmd.Stderr = logFile, logFile
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = pipe.Close()
		return nil, err
	}
	// Reap if the helper aborts before the parent exits.
	go func() { _ = cmd.Wait() }()
	ok = true
	return &UpdateActivation{pipe: pipe}, nil
}

func copyUpdateHelper(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	return errors.Join(err, out.Close())
}

// ApplyDesktopUpdate is an internal helper mode. It does not accept an
// arbitrary download URL or elevate privileges, and installs only the fixed
// entries from the already verified staging directory.
func ApplyDesktopUpdate(stage, root string, parent io.Reader) error {
	stage, err := filepath.Abs(stage)
	if err != nil {
		return err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	expectedParent := root
	if runtime.GOOS == "darwin" {
		expectedParent = filepath.Dir(root)
	}
	validHelper := exe == updatedExecutable(root, runtime.GOOS)
	if runtime.GOOS == "windows" {
		validHelper = strings.EqualFold(filepath.Dir(exe), stage)
	}
	if !strings.HasPrefix(filepath.Base(stage), ".owl-update-") || filepath.Dir(stage) != expectedParent || !validHelper {
		return errors.New("invalid desktop update staging directory")
	}
	request, err := io.ReadAll(io.LimitReader(parent, 32))
	if err != nil || string(request) != "apply\n" {
		return errors.New("update was not committed by the desktop process")
	}
	target := root
	if runtime.GOOS == "darwin" {
		target = filepath.Dir(root)
	}
	restartOld := func() error {
		cmd := exec.Command(updatedExecutable(root, runtime.GOOS))
		cmd.Dir = target
		cmd.Env = append(os.Environ(), "OWL_UPDATE_ROLLBACK=1")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Start()
	}
	payload := filepath.Join(stage, "payload")
	if err := validateUpdatePayload(payload, runtime.GOOS); err != nil {
		return errors.Join(err, restartOld())
	}
	backup := filepath.Join(stage, "backup")
	if err := os.Mkdir(backup, 0700); err != nil {
		return errors.Join(err, restartOld())
	}
	// Keep old runtime files until the replacement has successfully started.
	// Rename within the same filesystem, never remove user's unrelated files.
	tx := updateTransaction{payload: payload, target: target, backup: backup}
	rollback := func(cause error) error {
		if err := tx.restore(); err != nil {
			return errors.Join(cause, fmt.Errorf("rollback failed; backup retained at %s: %w", backup, err))
		}
		// Start the previous application again; it will report rollback locally.
		return errors.Join(cause, restartOld())
	}
	if err := tx.swap(updateEntries(runtime.GOOS), 15*time.Second); err != nil {
		return rollback(err)
	}
	// The new process must acknowledge a successful start. On failure restore
	// the old package (configuration, recordings and user data are untouched).
	ready := filepath.Join(stage, "ready")
	cmd := exec.Command(updatedExecutable(root, runtime.GOOS))
	cmd.Dir = target
	cmd.Env = append(os.Environ(), "OWL_UPDATE_READY_FILE="+ready)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return rollback(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(90 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if data, err := os.ReadFile(ready); err == nil && string(data) == "ready\n" {
				_ = os.Remove(filepath.Join(stage, desktopAsset(runtime.GOOS, runtime.GOARCH)))
				fmt.Printf("Update installed; previous application backup: %s\n", backup)
				return nil
			}
		case err := <-done:
			return rollback(fmt.Errorf("updated application exited before ready: %v", err))
		case <-timer.C:
			_ = cmd.Process.Kill()
			<-done
			return rollback(errors.New("updated application did not become ready"))
		}
	}
}

type updateTransaction struct {
	payload, target, backup string
	saved, installed        []string
}

func (tx *updateTransaction) swap(entries []string, retry time.Duration) error {
	for _, name := range entries {
		old := filepath.Join(tx.target, name)
		info, err := os.Lstat(old)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("invalid existing application entry %s", name)
		}
		// Windows may retain an executable lock briefly after the host quits.
		deadline := time.Now().Add(retry)
		for {
			err = os.Rename(old, filepath.Join(tx.backup, name))
			if err == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if err != nil {
			return fmt.Errorf("backup %s: %w", name, err)
		}
		tx.saved = append(tx.saved, name)
	}
	for _, name := range entries {
		if err := os.Rename(filepath.Join(tx.payload, name), filepath.Join(tx.target, name)); err != nil {
			return fmt.Errorf("install %s: %w", name, err)
		}
		tx.installed = append(tx.installed, name)
	}
	return nil
}
func (tx *updateTransaction) restore() error {
	var errs []error
	for i := len(tx.installed) - 1; i >= 0; i-- {
		name := tx.installed[i]
		errs = append(errs, os.Rename(filepath.Join(tx.target, name), filepath.Join(tx.payload, name)))
	}
	for i := len(tx.saved) - 1; i >= 0; i-- {
		name := tx.saved[i]
		errs = append(errs, os.Rename(filepath.Join(tx.backup, name), filepath.Join(tx.target, name)))
	}
	return errors.Join(errs...)
}

func updatedExecutable(root, goos string) string {
	switch goos {
	case "darwin":
		return filepath.Join(root, "Contents", "MacOS", "owl")
	case "windows":
		return filepath.Join(root, "owl.exe")
	default:
		return filepath.Join(root, "owl")
	}
}
