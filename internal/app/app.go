package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/google/uuid"
	"github.com/gowvp/owl/internal/conf"
	"github.com/ixugo/goddd/pkg/logger"
	"github.com/ixugo/goddd/pkg/server"
	"github.com/ixugo/goddd/pkg/system"
)

// Run retains the standalone server entry point and signal handling.
func Run(bc *conf.Bootstrap) {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := Serve(ctx, bc, Options{}); err != nil {
		panic(err)
	}
}

// Options 允许桌面端注入守护进程的启动方式，生命周期仍由 Serve 统一管理。
type Options struct {
	WorkDir     string
	AnalysisDir string
	NativePath  string
	StartNative func(context.Context, string) (<-chan error, error)
	OptionalAI  bool // Desktop AI is best-effort; stop repeated startup failures.
	Listener    net.Listener
	Ready       func()
	WrapHandler func(http.Handler) http.Handler
}

// Serve 统一装配服务端和桌面端，宿主取消时等待媒体运行时退出。
func Serve(ctx context.Context, bc *conf.Bootstrap, opts Options) error {
	if err := bc.InitONVIF(); err != nil {
		return err
	}
	if bc.Server.Recording.DiskUsageThreshold <= 0 {
		bc.Server.Recording.DiskUsageThreshold = 95.0
	}
	if bc.Server.Recording.SegmentSeconds <= 0 {
		bc.Server.Recording.SegmentSeconds = 300
	}
	if bc.Server.Recording.RetainDays <= 0 {
		bc.Server.Recording.RetainDays = 3
	}
	if bc.Server.Recording.StorageDir == "" {
		bc.Server.Recording.StorageDir = "./configs/recordings"
	}

	// 每次启动生成进程内随机 UUID，用于 Python AI 回调鉴权
	bc.AISecret = uuid.New().String()

	// RecvSecret 为空时（旧配置文件升级场景）自动生成并持久化
	if bc.Server.Webhook.RecvSecret == "" {
		bc.Server.Webhook.RecvSecret = uuid.New().String()
		if err := conf.WriteConfig(&bc, bc.ConfigPath); err != nil {
			system.ErrPrintf("WriteConfig RecvSecret err[%s]", err)
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// 以可执行文件所在目录为工作目录，防止以服务方式运行时，工作目录切换到其它位置
	workDir := opts.WorkDir
	if workDir == "" {
		bin, _ := os.Executable()
		workDir = filepath.Dir(bin)
	}
	if err := os.Chdir(workDir); err != nil {
		if opts.WorkDir != "" {
			return err
		}
		slog.Error("change work dir fail", "err", err)
	}

	log, clean := SetupLog(bc)
	defer clean()

	// 校验并初始化 APISecret
	initAPISecret(bc)

	if !bc.Server.AI.Disabled {
		go setupAIClient(ctx, fmt.Sprintf("http://127.0.0.1:%d/ai", bc.Server.HTTP.Port), bc.Debug, opts.AnalysisDir, opts.OptionalAI, filepath.Join(bc.ConfigDir, bc.Log.Dir, "ai-python.log"), bc.ConfigDir)
	}

	handler, cleanUp, err := wireApp(bc, log, mediaHost(ctx, bc, opts))
	if err != nil {
		slog.Error("程序构建失败", "err", err)
		return err
	}
	defer cleanUp()
	// 先回收预览子进程，再释放 Wire 创建的业务依赖。
	if closer, ok := handler.(interface{ Close() }); ok {
		defer closer.Close()
	}

	if opts.WrapHandler != nil {
		handler = opts.WrapHandler(handler)
	}

	svc := server.New(handler,
		server.Port(strconv.Itoa(bc.Server.HTTP.Port)),
		server.ReadTimeout(bc.Server.HTTP.Timeout.Duration()),
		server.WriteTimeout(bc.Server.HTTP.Timeout.Duration()),
		server.Listener(opts.Listener),
	)
	go svc.Start()
	if opts.Ready != nil {
		opts.Ready()
	}
	fmt.Println("服务启动成功 port:", bc.Server.HTTP.Port)

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-svc.Notify():
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
	}
	cancel()
	return errors.Join(serveErr, svc.Shutdown())
}

// SetupLog 初始化日志
func SetupLog(bc *conf.Bootstrap) (*slog.Logger, func()) {
	logDir := filepath.Join(bc.ConfigDir, bc.Log.Dir)
	_ = os.MkdirAll(logDir, 0o755)
	return logger.SetupSlog(logger.Config{
		Dir:          logDir,
		MaxAge:       bc.Log.MaxDays,
		RotationTime: bc.Log.RotationTime.Duration(),
		MaxSize:      bc.Log.MaxSize,
		Debug:        bc.Debug,     // 服务级别Debug/Release
		Level:        bc.Log.Level, // 日志级别
	})
}

// isValidAPISecret 校验 API 秘钥是否符合语法规则
// 为什么: 用户要求 API 秘钥只能由数字、大小写字母和下划线组成，最长 32 位且不能为空
func isValidAPISecret(secret string) bool {
	if len(secret) == 0 || len(secret) > 32 {
		return false
	}
	for i := 0; i < len(secret); i++ {
		c := secret[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
			continue
		}
		return false
	}
	return true
}

// initAPISecret 启动时检查并初始化 APISecret
// 为什么: 如果配置为空则自动生成 32 位无连字符 UUID 填入并持久化；若不符合语法规范，打印警告日志并重新生成且持久化
func initAPISecret(bc *conf.Bootstrap) {
	raw := bc.Server.HTTP.APISecret
	if raw == "" {
		bc.Server.HTTP.APISecret = strings.ReplaceAll(uuid.New().String(), "-", "")
		if err := conf.WriteConfig(bc, bc.ConfigPath); err != nil {
			system.ErrPrintf("WriteConfig APISecret err[%s]", err)
		}
		return
	}

	if !isValidAPISecret(raw) {
		newSecret := strings.ReplaceAll(uuid.New().String(), "-", "")
		slog.Warn("api_secret 配置不符合语法要求，已重新生成并持久化到配置文件",
			"reason", "必须由数字/大小写字母/下划线组成，最长32位",
			"invalid_secret", raw,
			"new_secret", newSecret,
		)
		bc.Server.HTTP.APISecret = newSecret
		if err := conf.WriteConfig(bc, bc.ConfigPath); err != nil {
			system.ErrPrintf("WriteConfig APISecret err[%s]", err)
		}
	}
}
