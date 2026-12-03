//go:build desktop

package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"

	"github.com/gowvp/owl/desktop"
	"github.com/gowvp/owl/desktop/player"
	"github.com/gowvp/owl/internal/app"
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
	if len(os.Args) == 5 && os.Args[1] == "--zlm-guardian" {
		if err := desktop.GuardMedia(os.Args[2], os.Args[3], os.Args[4], os.Stdin); err != nil {
			log.Fatal(err)
		}
		return
	}
	smoke := len(os.Args) == 3 && os.Args[1] == "--smoke-test"
	if err := run(smoke); err != nil {
		// Backend shutdown may have closed the active log writer.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(smoke bool) error {
	layout, err := desktop.DefaultLayout()
	if err != nil {
		return err
	}
	if smoke {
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
	log.SetOutput(io.MultiWriter(startupLog, os.Stderr))
	defer func() { _ = startupLog.Sync() }()
	bc, err := layout.Prepare()
	if err != nil {
		return err
	}
	bc.BuildVersion = buildVersion
	updater := &desktopUpdater{layout: layout, current: buildVersion}
	bc.DesktopCheckUpdate = updater.check
	bc.DesktopPrepareUpdate = updater.prepare
	app.SetBuildInfo(buildVersion, gitBranch, gitHash, buildTime)
	if smoke {
		bc.Server.AI.Disabled = true
	}

	// Reserve the actual Owl port before starting any child. This also prevents
	// a second desktop instance from accidentally loading another service.
	lis, err := net.Listen("tcp", ":"+strconv.Itoa(bc.Server.HTTP.Port))
	if err != nil {
		return fmt.Errorf("Owl HTTP listener: %w", err)
	}
	defer lis.Close()
	mediaAddr := ":" + strconv.Itoa(bc.Media.HTTPPort)
	mediaLis, err := net.Listen("tcp", mediaAddr)
	if err != nil {
		return fmt.Errorf("ZLM HTTP listener: %w", err)
	}
	_ = mediaLis.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mediaDone, err := desktop.StartMedia(ctx, layout)
	if err != nil {
		return err
	}
	bridge, err := desktop.NewPlayerBridge(layout, bc.Server.HTTP.Port)
	if err != nil {
		cancel()
		<-mediaDone
		return err
	}
	var stopOnce sync.Once
	var serverDone chan error
	stop := func() {
		stopOnce.Do(func() {
			bridge.Close()
			cancel()
			if serverDone != nil {
				if err := <-serverDone; err != nil {
					log.Print(err)
				}
			}
			if err := <-mediaDone; err != nil {
				log.Print(err)
			}
		})
	}
	defer stop()
	if err := desktop.WaitMedia(ctx, bc); err != nil {
		return err
	}
	ready := make(chan struct{})
	serverDone = make(chan error, 1)
	go func() {
		defer close(serverDone)
		serverDone <- app.Serve(ctx, bc, app.Options{WorkDir: layout.Data, AnalysisDir: filepath.Join(layout.Assets, "analysis"), ExternalMedia: true, Listener: lis, WrapHandler: func(h http.Handler) http.Handler { return desktop.WebUpdateHandler(layout.Assets, bridge.Wrap(h)) }, Ready: func() { close(ready) }})
	}()
	select {
	case err := <-serverDone:
		return err
	case <-ready:
	}
	if smoke {
		return desktop.CheckWeb(ctx, bc.Server.HTTP.Port)
	}

	icon := embeddedIcon
	gui := application.New(application.Options{
		Name: "owl", Description: "GoWVP", Icon: icon,
		Mac:        application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: false},
		Windows:    application.WindowsOptions{DisableQuitOnLastWindowClosed: true},
		OnShutdown: stop,
	})
	webURL := fmt.Sprintf("http://127.0.0.1:%d/web/", bc.Server.HTTP.Port)
	windowOptions := application.WebviewWindowOptions{
		Name: "owl", Title: "owl · GoWVP", Width: 1280, Height: 820, MinWidth: 800, MinHeight: 600,
		URL: webURL,
	}
	titleBarHeight := 0
	if runtime.GOOS == "darwin" {
		// Keep the standard AppKit window controls and native title-bar drag
		// handling; the WebView's background fills the transparent strip.
		titleBarHeight = 28
		windowOptions.Mac = application.MacWindow{
			TitleBar:                application.MacTitleBarHidden,
			InvisibleTitleBarHeight: titleBarHeight,
		}
	}
	windowOptions.JS = bridge.JavaScript(titleBarHeight)
	win := gui.Window.NewWithOptions(windowOptions)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		tray := gui.SystemTray.New()
		tray.SetIcon(icon)
		tray.SetTooltip("owl")
		menu := gui.Menu.New()
		menu.Add("打开桌面端").OnClick(func(*application.Context) {
			win.Show()
			if win.IsMinimised() {
				win.UnMinimise()
			}
			win.Focus()
		})
		menu.Add("打开网页端").OnClick(func(*application.Context) {
			if err := gui.Browser.OpenURL(webURL); err != nil {
				log.Print(err)
			}
		})
		menu.Add("退出").OnClick(func(*application.Context) { gui.Quit() })
		tray.SetMenu(menu)
		tray.OnRightClick(tray.OpenMenu)
		win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) { win.Hide(); e.Cancel() })
	}
	updater.start(ctx, gui)
	err = gui.Run()
	stop()
	updater.complete(err == nil)
	return err
}
