package desktop

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ImportLegacyConfigs is used only by the in-place updater after the old
// desktop process has stopped. Fresh installations remain independent. Copy
// into a temporary directory first; never overwrite portable or legacy data.
func (l Layout) ImportLegacyConfigs(legacy string) error {
	if !l.Portable() || legacy == "" || samePath(legacy, l.Data) {
		return nil
	}
	target := l.ConfigDir()
	if _, err := os.Lstat(target); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	source := filepath.Join(legacy, "configs")
	info, err := os.Lstat(source)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("legacy config directory is not a regular directory: %s", source)
	}
	temp, err := os.MkdirTemp(l.Data, ".owl-import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	staged := filepath.Join(temp, "configs")
	// Reject links/special files rather than copying arbitrary external files.
	if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("legacy configuration contains unsupported file: %s", path)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := os.CopyFS(staged, os.DirFS(source)); err != nil {
		return fmt.Errorf("copy old desktop configs: %w", err)
	}
	// CopyFS uses the destination umask; keep credentials and databases private.
	if err := filepath.WalkDir(staged, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported copied file: %s", path)
		}
		if entry.IsDir() {
			return os.Chmod(path, 0700)
		}
		return os.Chmod(path, 0600)
	}); err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		return errors.New("portable configs appeared during import; old data retained")
	} else if !os.IsNotExist(err) {
		return err
	}
	return os.Rename(staged, target)
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Restore portability for the default absolute HTTP root from older desktop
// configurations when they are copied next to the executable. Custom paths
// are preserved. ZLM itself is allowed to rewrite its ini.
func (l Layout) relocateLegacyMediaRoot(path string) error {
	legacy, err := LegacyDataDir()
	if err != nil {
		legacy = ""
	}
	return relocateMediaRoots(path, l.Data, legacy, l.Portable())
}

func relocateMediaRoots(path, data, legacy string, portable bool) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(raw), "\n")
	section := ""
	changed := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			continue
		}
		key, value, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		suffix := ""
		switch section + "." + key {
		case "http.rootPath", "protocol.hls_save_path", "protocol.mp4_save_path":
		case "api.snapRoot":
			suffix = "/snap"
		default:
			continue
		}
		// Only update Owl-generated paths and ZLM's original defaults. A
		// custom user-provided media directory is never rewritten.
		targetPath := filepath.Join(data, "media", strings.TrimPrefix(suffix, "/"))
		legacyMatch := legacy != "" && samePath(filepath.FromSlash(value), filepath.Join(legacy, "media", strings.TrimPrefix(suffix, "/")))
		defaultMatch := samePath(filepath.FromSlash(value), filepath.FromSlash("./www"+suffix))
		newValue := filepath.ToSlash(targetPath)
		if portable {
			newValue = "../media" + suffix
		}
		if (defaultMatch || (portable && filepath.IsAbs(filepath.FromSlash(value)) && (samePath(filepath.FromSlash(value), targetPath) || legacyMatch))) && value != newValue {
			ending := ""
			if strings.HasSuffix(line, "\r") {
				ending = "\r"
			}
			lines[i] = key + "=" + newValue + ending
			changed = true
		}
	}
	lines = configureSnapshot(lines)
	if !changed && strings.Join(lines, "\n") == string(raw) {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".zlm-*.ini")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(strings.Join(lines, "\n"))
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
