//go:build desktop

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gowvp/owl/desktop"
	"github.com/gowvp/owl/desktop/player"
	"github.com/gowvp/owl/internal/app"
	"github.com/gowvp/owl/internal/bgproc"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

var buildVersion = "0.0.1"
var gitBranch = "dev"
var gitHash = "debug"
var buildTime string

// The packaging script supplies these without standalone runtime assets.
var embeddedIcon, embeddedNotices []byte

func main() {
	var trial *loginAttempt
	if len(os.Args) == 2 && os.Args[1] == "--restart-connection" {
		// Wait for the old desktop process to finish native shutdown. The
		// parent owns the only pipe writer and closes it on process exit.
		request, err := io.ReadAll(io.LimitReader(os.Stdin, 65536))
		if err != nil || json.Unmarshal(request, &trial) != nil {
			return
		}
		os.Args = os.Args[:1]
		if trial == nil {
			if err := launchDesktop(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
	}
	if len(os.Args) == 4 && os.Args[1] == "--apply-update" {
		if err := desktop.ApplyDesktopUpdate(os.Args[2], os.Args[3], os.Stdin); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "--notices" {
		var err error
		if len(os.Args) == 3 {
			err = os.WriteFile(os.Args[2], embeddedNotices, 0644)
		} else {
			_, err = os.Stdout.Write(embeddedNotices)
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "--mpv-player" {
		if err := player.RunChild(os.Args[2], os.Stdin, os.Stdout); err != nil {
			log.Print(err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "--mpv-probe" {
		if err := player.Probe(os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	smoke := (len(os.Args) == 2 || len(os.Args) == 3) && os.Args[1] == "--smoke-test"
	if err := run(smoke, trial); err != nil {
		// Backend shutdown may have closed the active log writer.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Keep the pipe reachable until this process actually exits. This works
// even when AppKit terminates the process without returning from gui.Run.
var restartPipe io.WriteCloser

func launchDesktop() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe)
	cmd.Dir = filepath.Dir(exe)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func prepareConnectionRestart(trial *loginAttempt) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := bgproc.Command(exe, "--restart-connection")
	cmd.Dir = filepath.Dir(exe)
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		pipe.Close()
		return err
	}
	if err = json.NewEncoder(pipe).Encode(trial); err != nil {
		pipe.Close()
		_ = cmd.Process.Release()
		return err
	}
	restartPipe = pipe
	_ = cmd.Process.Release()
	return nil
}

type localService struct {
	bridge *desktop.PlayerBridge
	notice *desktop.UpdateNotice
	port   int
	stop   func()
}

// startLocal 将媒体启动委托给应用，避免桌面端重复占用媒体端口。
func startLocal(ctx context.Context, layout desktop.Layout, updater *desktopUpdater) (*localService, error) {
	bc, err := layout.Prepare()
	if err != nil {
		return nil, err
	}
	bc.BuildVersion = buildVersion
	bc.DesktopCheckUpdate = updater.check
	bc.DesktopPrepareUpdate = updater.prepare
	app.SetBuildInfo(buildVersion, gitBranch, gitHash, buildTime)
	lis, err := net.Listen("tcp", ":"+strconv.Itoa(bc.Server.HTTP.Port))
	if err != nil {
		return nil, fmt.Errorf("Owl HTTP listener: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	bridge, err := desktop.NewPlayerBridge(layout, bc.Server.HTTP.Port)
	if err != nil {
		cancel()
		lis.Close()
		return nil, err
	}
	notice, err := desktop.NewUpdateNotice(ctx, bc.Server.HTTP.Port, buildVersion, updater.prepare)
	if err != nil {
		bridge.Close()
		cancel()
		lis.Close()
		return nil, err
	}
	var once sync.Once
	var serverDone chan error
	stop := func() {
		once.Do(func() {
			bridge.Close()
			cancel()
			if serverDone != nil {
				if err := <-serverDone; err != nil {
					log.Print(err)
				}
			}
			_ = lis.Close()
		})
	}
	ok := false
	defer func() {
		if !ok {
			stop()
		}
	}()
	ready := make(chan struct{})
	serverDone = make(chan error, 1)
	go func() {
		defer close(serverDone)
		serverDone <- app.Serve(ctx, bc, app.Options{
			WorkDir: layout.Data, Desktop: true,
			Listener: lis,
			WrapHandler: func(h http.Handler) http.Handler {
				return desktop.WebUpdateHandler(layout.Assets, notice.Wrap(bridge.Wrap(h)))
			},
			Ready: func() { close(ready) },
		})
	}()
	select {
	case err := <-serverDone:
		if err == nil {
			err = errors.New("本机服务在启动完成前退出")
		}
		return nil, err
	case <-ready:
	}
	ok = true
	return &localService{bridge: bridge, notice: notice, port: bc.Server.HTTP.Port, stop: stop}, nil
}

func run(smoke bool, trial *loginAttempt) error {
	layout, err := desktop.DefaultLayout()
	if err != nil {
		return err
	}
	if smoke && len(os.Args) == 2 && !layout.Portable() {
		return errors.New("macOS smoke test requires a temporary data directory")
	}
	if smoke && len(os.Args) == 3 {
		layout.Data, err = filepath.Abs(os.Args[2])
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(layout.Data, 0700); err != nil {
		return err
	}
	startupLog, err := os.OpenFile(filepath.Join(layout.Data, "desktop.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	writer := io.MultiWriter(startupLog, os.Stderr)
	log.SetOutput(writer)
	log.Printf("desktop data directory: %s", layout.Data)
	defer func() { _ = startupLog.Sync(); _ = startupLog.Close() }()
	// On an in-place upgrade the old process is stopped; copy legacy
	// config/database/recordings without removing its original files.
	if !smoke && layout.Portable() {
		if legacy, err := desktop.LegacyDataDir(); err == nil {
			if os.Getenv("OWL_UPDATE_READY_FILE") != "" {
				if err := layout.ImportLegacyConfigs(legacy); err != nil {
					return fmt.Errorf("迁移旧版数据失败：%w", err)
				}
			} else if _, err := os.Stat(layout.ConfigDir()); os.IsNotExist(err) {
				if _, err := os.Stat(filepath.Join(legacy, "configs")); err == nil {
					log.Printf("旧版数据仍保留在 %s；便携模式使用 %s，不自动覆盖新安装目录", legacy, layout.Data)
				}
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	updater := &desktopUpdater{layout: layout, current: buildVersion}
	connection, connectionErr := layout.LoadConnection()
	if trial != nil {
		connection, connectionErr = trial.target()
	}
	if smoke {
		connection, connectionErr = desktop.DefaultConnection(), nil
	}
	var local *localService
	if connectionErr == nil && connection.Mode == "local" {
		local, connectionErr = startLocal(ctx, layout, updater)
	}
	stop := func() {
		cancel()
		if local != nil {
			local.stop()
		}
		log.SetOutput(writer)
	}
	defer stop()
	if smoke {
		if connectionErr != nil {
			return connectionErr
		}
		return desktop.CheckWeb(ctx, local.port)
	}

	startupError := ""
	if connectionErr != nil {
		startupError = connectionErr.Error()
		log.SetOutput(writer)
		log.Print(connectionErr)
	}
	var restartRequested, shuttingDown atomic.Bool
	var nextTrial *loginAttempt
	restart := func(next desktop.Connection, attempt *loginAttempt) error {
		// Mutually exclusive with the desktop updater. Never restart for a
		// connection change while an approved installation is in progress.
		updater.mu.Lock()
		defer updater.mu.Unlock()
		if updater.closed || updater.busy || updater.quit == nil {
			return errors.New("桌面端正在升级或退出，请稍后再试")
		}
		if attempt == nil {
			if err := layout.SaveConnection(next); err != nil {
				return err
			}
		}
		nextTrial = attempt
		updater.busy = true
		restartRequested.Store(true)
		quit := updater.quit
		go func() { time.Sleep(400 * time.Millisecond); quit() }()
		return nil
	}
	settings, err := desktop.NewConnectionSettings(connection, startupError, func(next desktop.Connection) error { return restart(next, nil) })
	if err != nil {
		return err
	}
	defer settings.Close()
	var finishOnce sync.Once
	var finishErr error
	finishShutdown := func() {
		finishOnce.Do(func() {
			stop()
			updater.complete(true)
			if restartRequested.Load() {
				finishErr = prepareConnectionRestart(nextTrial)
				if finishErr != nil {
					log.Printf("restart desktop: %v", finishErr)
				}
			}
		})
	}
	if runtime.GOOS == "linux" && layout.Portable() {
		for key, dir := range map[string]string{"XDG_DATA_HOME": filepath.Join(layout.Data, "webview", "data"), "XDG_CACHE_HOME": filepath.Join(layout.Data, "webview", "cache")} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				return err
			}
			if err := os.Setenv(key, dir); err != nil {
				return err
			}
		}
	}
	webURL := ""
	if connectionErr == nil {
		if connection.Mode == "remote" {
			webURL = connection.WebURL()
		} else {
			webURL = fmt.Sprintf("http://127.0.0.1:%d/web/", local.port)
		}
	}
	var readyOnce, fillOnce, saveOnce sync.Once
	icon := embeddedIcon
	// This random message is injected only in the configured top-level page.
	// Opening the window requires no loopback fetch from a remote HTTPS origin.
	openMessage := "owl:settings:" + rand.Text()
	var showSettings func(*application.Context)
	gui := application.New(application.Options{
		RawMessageHandler: func(window application.Window, message string, _ *application.OriginInfo) {
			if window.Name() != "owl" || webURL == "" || !strings.HasPrefix(message, openMessage) || len(message) > 32768 {
				return
			}
			var request loginAttempt
			if json.Unmarshal([]byte(message[len(openMessage):]), &request) != nil {
				return
			}
			// These external WebViews don't load the Wails runtime. Receipt of
			// the form's own message is our readiness signal. Mark ready before
			// ExecJS, on this goroutine, so Wails cannot queue the reply forever.
			readyOnce.Do(func() { window.HandleMessage("wails:runtime:ready") })
			switch request.Action {
			case "project-owl":
				if err := application.Get().Browser.OpenURL("https://github.com/gowvp/owl"); err != nil {
					log.Print("打开 Owl 项目失败: ", err)
				}
			case "project-media":
				if err := application.Get().Browser.OpenURL("https://github.com/gowvp/go-zlmediakit"); err != nil {
					log.Print("打开 Go-ZLMediaKit 项目失败: ", err)
				}
			case "project-docs":
				if err := application.Get().Browser.OpenURL("https://s.apifox.cn/7b67c918-5f72-4f64-b71d-0593d7427b93"); err != nil {
					log.Print("打开在线接口文档失败: ", err)
				}
			case "settings":
				if showSettings != nil {
					showSettings(nil)
				}
			case "switch":
				go func() {
					target, err := request.target()
					if err == nil && target.Mode == "remote" {
						err = checkLoginPage(ctx, target)
					}
					if err == nil {
						err = restart(target, &request)
					}
					if err != nil {
						loginEvent(window, webURL, "error", err.Error())
					}
				}()
			case "ready":
				if trial != nil {
					fillOnce.Do(func() { loginEvent(window, webURL, "fill", trial); trial.Password = "" })
				}
			case "authenticated":
				saveOnce.Do(func() {
					updater.mu.Lock()
					defer updater.mu.Unlock()
					if updater.busy || updater.closed {
						return
					}
					if err := layout.SaveConnection(connection); err != nil {
						log.Print("保存服务端连接失败: ", err)
						loginEvent(window, webURL, "error", "无法保存服务端地址")
					}
				})
			}
		},
		Name: "owl", Description: "GoWVP", Icon: icon,
		Mac:          application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: false},
		Windows:      application.WindowsOptions{DisableQuitOnLastWindowClosed: true, WebviewUserDataPath: filepath.Join(layout.Data, "webview")},
		OnShutdown:   func() { shuttingDown.Store(true); stop() },
		PostShutdown: func() { finishShutdown() },
	})
	windowURL := webURL
	if windowURL == "" {
		windowURL = settings.URL()
	}
	windowOptions := application.WebviewWindowOptions{
		Name: "owl", Title: "owl · GoWVP", Width: 1280, Height: 820, MinWidth: 800, MinHeight: 600, URL: windowURL,
	}
	titleBarHeight := 0
	if runtime.GOOS == "darwin" && webURL != "" {
		titleBarHeight = 28
		windowOptions.Mac = application.MacWindow{TitleBar: application.MacTitleBarHidden, InvisibleTitleBarHeight: titleBarHeight}
	}
	if local != nil {
		windowOptions.JS = local.notice.JavaScript() + "\n" + local.bridge.JavaScript(titleBarHeight)
	} else if webURL != "" {
		// Only the explicitly configured origin receives playback access.
		remotePlayer, err := desktop.NewRemotePlayerBridge(layout, connection.Address)
		if err != nil {
			return err
		}
		defer remotePlayer.Close()
		windowOptions.JS = remotePlayer.JavaScript(titleBarHeight)
	}
	windowOptions.JS = desktop.LoginScript(webURL, connection.Mode == "remote", trial != nil, openMessage) + "\n" + windowOptions.JS
	// Wails v3.1.0 on Windows only initializes WebviewWindowOptions.JS
	// for inline HTML, not a URL. Both local and remote Owl use a URL.
	// Run the same guarded script on navigation completion in that case.
	windowsURLScript := runtime.GOOS == "windows" && webURL != ""
	if windowsURLScript {
		windowOptions.JS = guardedWindowsURLScript(webURL, windowOptions.JS)
	}
	win := gui.Window.NewWithOptions(windowOptions)
	if windowsURLScript {
		var runtimeReady sync.Once
		win.OnWindowEvent(events.Windows.WebViewNavigationCompleted, func(*application.WindowEvent) {
			// The URL page doesn't import the Wails JS SDK; make its genuine
			// host navigation event the readiness signal, as for the login
			// bridge. ExecJS would otherwise remain queued indefinitely.
			runtimeReady.Do(func() { win.HandleMessage("wails:runtime:ready") })
			win.ExecJS(windowOptions.JS)
		})
	}
	var settingsWindow *application.WebviewWindow
	var settingsMu sync.Mutex
	showSettings = func(*application.Context) {
		settingsMu.Lock()
		defer settingsMu.Unlock()
		if shuttingDown.Load() {
			return
		}
		if webURL == "" {
			win.Show()
			win.Focus()
			return
		}
		if settingsWindow == nil {
			settingsWindow = gui.Window.NewWithOptions(application.WebviewWindowOptions{
				Name: "connection-settings", Title: "owl · 服务端连接设置", Width: 560, Height: 610, MinWidth: 460, MinHeight: 500, URL: settings.URL(),
			})
			settingsWindow.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
				if !shuttingDown.Load() {
					settingsWindow.Hide()
					e.Cancel()
				}
			})
		}
		settingsWindow.Show()
		if settingsWindow.IsMinimised() {
			settingsWindow.UnMinimise()
		}
		settingsWindow.Focus()
	}
	menu := gui.Menu.New()
	if runtime.GOOS == "darwin" {
		menu.AddSubmenu("owl").Add("退出").SetAccelerator("CmdOrCtrl+q").OnClick(func(*application.Context) { gui.Quit() })
	}
	menu.AddSubmenu("设置").Add("服务端连接…").SetAccelerator("CmdOrCtrl+,").OnClick(showSettings)
	if runtime.GOOS == "darwin" {
		menu.AddRole(application.EditMenu)
		gui.Menu.SetApplicationMenu(menu)
	} else {
		win.SetMenu(menu)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		tray := gui.SystemTray.New()
		tray.SetIcon(icon)
		tray.SetTooltip("owl")
		trayMenu := gui.Menu.New()
		trayMenu.Add("打开桌面端").OnClick(func(*application.Context) {
			win.Show()
			if win.IsMinimised() {
				win.UnMinimise()
			}
			win.Focus()
		})
		trayMenu.Add("打开网页端").OnClick(func(*application.Context) {
			if webURL == "" {
				showSettings(nil)
				return
			}
			if err := gui.Browser.OpenURL(webURL); err != nil {
				log.Print(err)
			}
		})
		trayMenu.Add("退出").OnClick(func(*application.Context) { gui.Quit() })
		tray.SetMenu(trayMenu)
		tray.OnRightClick(tray.OpenMenu)
		win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
			if !shuttingDown.Load() {
				win.Hide()
				e.Cancel()
			}
		})
	} else {
		// Auxiliary settings window must not keep Linux alive after main closes.
		win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
			if !shuttingDown.Load() {
				e.Cancel()
				go gui.Quit()
			}
		})
	}
	var notice *desktop.UpdateNotice
	if local != nil {
		notice = local.notice
	}
	updater.start(ctx, gui, connectionErr == nil, notice)
	err = gui.Run()
	if err != nil {
		stop()
		updater.complete(false)
		return err
	}
	finishShutdown()
	return finishErr
}

// guardedWindowsURLScript runs once per top-level document of the selected
// server, including reloads. A different origin or subframe gets no private
// player, installer or settings capability, even if it caused a navigation.
func guardedWindowsURLScript(webURL, script string) string {
	u, err := url.Parse(webURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return fmt.Sprintf(`(() => {
        if (window.top !== window || location.origin !== %q || window.__owlWindowsURLScript) return;
        Object.defineProperty(window, "__owlWindowsURLScript", {value:true});
        %s
    })();`, u.Scheme+"://"+u.Host, script)
}
