package app

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/gowvp/owl/internal/bgproc"
	"github.com/ixugo/goddd/pkg/system"
)

func findPythonPath() string {
	candidates := []string{
		"/opt/homebrew/Caskroom/miniconda/base/bin/python", // macOS Homebrew Miniconda
		"/opt/homebrew/anaconda3/bin/python",               // macOS Homebrew Anaconda
		"/usr/local/anaconda3/bin/python",                  // Linux Anaconda
		"/usr/local/miniconda3/bin/python",                 // Linux Miniconda
		"/root/miniconda3/bin/python",                      // Linux root Miniconda
	}

	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "python3"
}

func waitAI(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func setupAIClient(ctx context.Context, callback string, debug bool) {
	workDir := filepath.Join(system.Getwd(), "analysis")
	if _, err := os.Stat(filepath.Join(workDir, "main.py")); err != nil {
		slog.Info("main.py 文件不可用，跳过启动 ai", "path", workDir, "err", err)
		return
	}
	pythonPath := findPythonPath()
	slog.Info("使用 Python 路径", "path", pythonPath)
	args := []string{"main.py", "--callback-url", callback}
	if debug {
		args = append(args, "--log-level", "DEBUG")
	}

	const maxAttempts = 100
	for i := 1; i <= maxAttempts && ctx.Err() == nil; i++ {
		slog.Info("ai 启动中...", "attempt", i, "max_attempts", maxAttempts)
		cmd := bgproc.CommandContext(ctx, pythonPath, args...)
		cmd.Dir = workDir
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); ctx.Err() != nil {
			return
		} else if err != nil {
			slog.Error("ai 运行失败", "err", err)
		} else {
			slog.Info("ai 进程退出")
		}
		if i == maxAttempts || !waitAI(ctx, 2*time.Second) {
			return
		}
	}
}
