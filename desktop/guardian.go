package desktop

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// StartMedia starts a separate guardian process. The only writer to its stdin
// pipe lives in the desktop host, so even a forced host termination closes it.
// The guardian never gives the pipe to ZLM and waits for the child to exit.
func StartMedia(ctx context.Context, l Layout) (<-chan error, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	logs := filepath.Join(l.Data, "logs", "zlm")
	if err := os.MkdirAll(logs, 0700); err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "--zlm-guardian", l.MediaExecutable(), filepath.Join(l.Data, "configs", "zlm.ini"), logs)
	logFile, err := os.OpenFile(filepath.Join(logs, "guardian.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()
	cmd.Stdout, cmd.Stderr = logFile, logFile
	hideConsole(cmd)
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		pipe.Close()
		return nil, err
	}
	done := make(chan error, 1)
	go func() { defer close(done); done <- cmd.Wait() }()
	go func() { <-ctx.Done(); _ = pipe.Close() }()
	return done, nil
}

// GuardMedia is called by the same executable in guardian mode, before Wails
// is initialized. EOF also covers parent death that bypasses shutdown hooks.
func GuardMedia(executable, config, logs string, parent io.Reader) error {
	lost := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, parent); close(lost) }()
	for {
		select {
		case <-lost:
			return nil
		default:
		}
		cmd := exec.Command(executable, "-c", config, "--log-dir", logs)
		cmd.Dir = filepath.Dir(executable)
		configureMediaProcess(cmd)
		cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("start ZLM: %w", err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		select {
		case <-lost:
			killMediaProcess(cmd)
			<-exited
			return nil
		case <-exited:
			// Owl may deliberately request a ZLM restart after a port change.
		}
		select {
		case <-lost:
			return nil
		case <-time.After(2 * time.Second):
		}
	}
}
