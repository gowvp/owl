//go:build desktop

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/owl/desktop"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// Desktop confirmation and authenticated web confirmation share this coordinator.
type desktopUpdater struct {
	layout     desktop.Layout
	current    string
	mu         sync.Mutex
	busy       bool
	activation *desktop.UpdateActivation
	quit       func()
	closed     bool
	cached     *desktop.DesktopUpdate
	checkedAt  time.Time
}

func (u *desktopUpdater) latest(ctx context.Context) (*desktop.DesktopUpdate, error) {
	u.mu.Lock()
	if time.Since(u.checkedAt) < 5*time.Minute {
		cached := u.cached
		u.mu.Unlock()
		return cached, nil
	}
	u.mu.Unlock()
	latest, err := desktop.CheckDesktopUpdate(ctx, u.current)
	if err == nil {
		u.mu.Lock()
		u.cached, u.checkedAt = latest, time.Now()
		u.mu.Unlock()
	}
	return latest, err
}

func (u *desktopUpdater) check(ctx context.Context) (string, string, error) {
	latest, err := u.latest(ctx)
	if err != nil || latest == nil {
		return "", "", err
	}
	return latest.Version, latest.Description, nil
}

func (u *desktopUpdater) prepare(ctx context.Context, approvedVersion string, progress func(int64, int64)) (func(), error) {
	u.mu.Lock()
	if u.closed || u.busy || u.quit == nil {
		u.mu.Unlock()
		return nil, errors.New("桌面端正在升级或尚未启动")
	}
	u.busy = true
	quit := u.quit
	u.mu.Unlock()
	var ok bool
	defer func() {
		if !ok {
			u.mu.Lock()
			u.busy = false
			u.mu.Unlock()
		}
	}()
	update, err := desktop.CheckDesktopUpdate(ctx, u.current)
	if err != nil {
		return nil, err
	}
	if update == nil {
		return nil, errors.New("当前版本已是最新版本，或发行包尚未构建完成")
	}
	if update.Version != approvedVersion {
		return nil, errors.New("可升级版本已变化，请重新确认")
	}
	activation, err := desktop.PrepareDesktopUpdate(ctx, u.layout, *update, progress)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		activation.Complete(false)
		return nil, errors.New("桌面端已退出")
	}
	u.activation = activation
	u.mu.Unlock()
	ok = true
	// Schedule graceful shutdown only after the explicit confirmation
	// has downloaded and verified the complete package.
	var once sync.Once
	return func() { once.Do(func() { go func() { time.Sleep(500 * time.Millisecond); quit() }() }) }, nil
}

func (u *desktopUpdater) complete(apply bool) {
	u.mu.Lock()
	u.closed = true
	activation := u.activation
	u.activation = nil
	u.mu.Unlock()
	if activation != nil {
		activation.Complete(apply)
	}
}

func (u *desktopUpdater) start(ctx context.Context, gui *application.App, readyToRun bool, notice *desktop.UpdateNotice) {
	u.mu.Lock()
	u.quit = gui.Quit
	u.mu.Unlock()
	gui.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		// A replacement acknowledges backend and native application startup.
		if ready := os.Getenv("OWL_UPDATE_READY_FILE"); ready != "" && readyToRun {
			_ = os.Unsetenv("OWL_UPDATE_READY_FILE")
			if filepath.Base(ready) == "ready" && filepath.IsAbs(ready) && strings.HasPrefix(filepath.Base(filepath.Dir(ready)), ".owl-update-") {
				file, err := os.OpenFile(ready, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				if err == nil {
					_, err = file.Write([]byte("ready\n"))
					_ = file.Close()
				}
				if err != nil {
					log.Printf("update ready: %v", err)
				}
			}
		}
		if os.Getenv("OWL_UPDATE_ROLLBACK") == "1" {
			_ = os.Unsetenv("OWL_UPDATE_ROLLBACK")
			if notice != nil {
				notice.Rollback()
			} else {
				gui.Dialog.Warning().SetTitle("升级已回退").SetMessage("新版启动失败，已恢复旧版程序。请查看 update.log。").Show()
			}
			return
		}
		go u.watch(ctx, gui, notice)
	})
}

func (u *desktopUpdater) watch(ctx context.Context, gui *application.App, notice *desktop.UpdateNotice) {
	timer := time.NewTimer(6 * time.Second)
	defer timer.Stop()
	var seen string
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		update, err := u.latest(ctx)
		if err != nil {
			log.Printf("check desktop update: %v", err)
		}
		u.mu.Lock()
		busy := u.busy
		u.mu.Unlock()
		if err == nil && update != nil && update.Version != seen && !busy && ctx.Err() == nil {
			seen = update.Version
			if notice != nil {
				notice.Offer(*update)
				timer.Reset(30 * time.Minute)
				continue
			}
			// No trusted local service page (remote mode or startup failure):
			// keep confirmation host-owned; never grant a remote page local
			// installation authority.
			dialog := gui.Dialog.Question().SetTitle("发现新版本 " + update.Version).
				SetMessage(fmt.Sprintf("当前版本 %s，升级包 %.1f MB。\n\n确认后将下载校验完整桌面包，停止并重启本机服务。配置及录像目录保留。", u.current, float64(update.Size)/(1024*1024)))
			dialog.AddButton("立即升级").OnClick(func() {
				go func() {
					restart, err := u.prepare(ctx, update.Version, nil)
					if err != nil {
						if ctx.Err() == nil {
							gui.Dialog.Error().SetTitle("升级失败").SetMessage(err.Error()).Show()
						}
						return
					}
					restart()
				}()
			})
			later := dialog.AddButton("稍后")
			dialog.SetDefaultButton(later)
			dialog.SetCancelButton(later)
			dialog.Show()
		}
		timer.Reset(30 * time.Minute)
	}
}
