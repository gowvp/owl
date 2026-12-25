//go:build simulator

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/gowvp/owl/internal/gbsim"

	"github.com/wailsapp/wails/v3/pkg/application"
)

var buildVersion = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(buildVersion)
		return
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		log.Fatal(err)
	}
	sim, err := gbsim.OpenSession(filepath.Join(dir, "owl-simulator", "simulator.toml"), gbsim.Config{
		Server: "127.0.0.1:15060", Platform: "34010000002000000001", Device: "34010000001110000001",
	})
	if err != nil {
		log.Fatal(err)
	}
	ui := &interfaceHandler{version: buildVersion, sim: sim}
	app := application.New(application.Options{Name: "Owl Simulator", Assets: application.AssetOptions{Handler: ui}, OnShutdown: ui.close})
	ui.pick = func() ([]string, error) {
		return app.Dialog.OpenFile().AddFilter("MP4 视频", "*.mp4").PromptForMultipleSelection()
	}
	app.Window.NewWithOptions(application.WebviewWindowOptions{Title: "Owl · GB28181 设备模拟器", Width: 1120, Height: 780, MinWidth: 940, MinHeight: 680, URL: "/"})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
