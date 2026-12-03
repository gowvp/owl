//go:build !desktop

package adapter

func recordingPathForMedia(path string) (string, error) { return path, nil }
