package app

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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

// Resolve a real interpreter, never a Windows Store execution alias. A missing
// interpreter is normal for the optional desktop AI module.
func findOptionalPython(goos string, lookPath func(string) (string, error)) string {
	candidates := []string{findPythonPath(), "python"}
	if goos == "windows" {
		candidates = []string{"python.exe", "python3.exe"}
	}
	for _, candidate := range candidates {
		path, err := lookPath(candidate)
		if err != nil {
			continue
		}
		normalized := strings.ToLower(strings.ReplaceAll(path, "\\", "/"))
		if goos == "windows" && strings.Contains(normalized, "/microsoft/windowsapps/") {
			continue
		}
		return path
	}
	return ""
}

type aiAttempt struct {
	started bool
	elapsed time.Duration
	err     error
}

// The standalone server retains the old retry policy. Desktop installations
// tolerate missing dependencies: a failure to launch should never be retried,
// and three successive exits before 15 seconds stop the optional AI worker.
func superviseAI(ctx context.Context, optional bool, run func() aiAttempt, wait func(context.Context, time.Duration) bool) {
	rapidFailures := 0
	for range 100 {
		if ctx.Err() != nil {
			return
		}
		slog.Info("ai 启动中...")
		attempt := run()
		if ctx.Err() != nil {
			return
		}
		if attempt.err != nil {
			slog.Error("ai 运行失败", "err", attempt.err)
		} else {
			slog.Info("ai 进程退出")
		}
		delay := 2 * time.Second
		if optional {
			if !attempt.started {
				slog.Warn("AI 进程无法启动，已停止本次桌面 AI 服务；Owl 继续运行")
				return
			}
			if attempt.elapsed < 15*time.Second {
				rapidFailures++
				if rapidFailures >= 3 {
					slog.Warn("AI 连续启动失败，停止自动重试；Owl 继续运行，请检查 ai-python.log", "attempts", rapidFailures)
					return
				}
				delay *= time.Duration(1 << (rapidFailures - 1))
			} else {
				rapidFailures = 0
			}
		}
		if !wait(ctx, delay) {
			return
		}
	}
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

func setupAIClient(ctx context.Context, callback string, debug bool, workDir string, optional bool, logPath string) {
	if workDir == "" {
		workDir = filepath.Join(system.Getwd(), "analysis")
	}
	if _, err := os.Stat(filepath.Join(workDir, "main.py")); err != nil {
		slog.Info("main.py 文件不可用，跳过启动 ai", "path", filepath.Join(workDir, "main.py"), "err", err)
		return
	}
	pythonPath := findPythonPath()
	if optional {
		pythonPath = findOptionalPython(runtime.GOOS, exec.LookPath)
		if pythonPath == "" {
			slog.Warn("未找到可用的 Python 解释器，跳过桌面 AI 服务；Owl 继续运行")
			return
		}
	}
	slog.Info("使用 Python 路径", "path", pythonPath)
	args := []string{"main.py"}
	if callback != "" {
		args = append(args, "--callback-url", callback)
	}
	if debug {
		args = append(args, "--log-level", "DEBUG")
	}
	superviseAI(ctx, optional, func() aiAttempt {
		cmd := bgproc.CommandContext(ctx, pythonPath, args...)
		cmd.Dir = workDir
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.Env = os.Environ()
		if optional {
			// GUI builds do not have a visible console; capture Python import and
			// initialization errors before the Python logger is initialized.
			if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
				return aiAttempt{err: err}
			}
			f, err := os.OpenFile(logPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
			if err != nil {
				return aiAttempt{err: err}
			}
			defer f.Close()
			cmd.Stdout, cmd.Stderr = f, f
			cmd.Env = append(cmd.Env, "PYTHONUNBUFFERED=1")
		}
		start := time.Now()
		if err := cmd.Start(); err != nil {
			return aiAttempt{err: err}
		}
		err := cmd.Wait()
		return aiAttempt{started: true, elapsed: time.Since(start), err: err}
	}, waitAI)
}
