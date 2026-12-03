//go:build desktop

package adapter

import "path/filepath"

func recordingPathForMedia(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	abs, err := filepath.Abs(path)
	return filepath.ToSlash(abs), err
}
