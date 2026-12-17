//go:build simulator

package main

import (
	"fmt"
	"log"
	"os"

	"github.com/wailsapp/wails/v3/pkg/application"
)

var buildVersion = "dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(buildVersion)
		return
	}
	ui := &interfaceHandler{version: buildVersion}
	app := application.New(application.Options{Name: "Owl Simulator", Assets: application.AssetOptions{Handler: ui}, OnShutdown: ui.close})
	ui.pick = func() (string, error) {
		return app.Dialog.OpenFile().AddFilter("MP4 视频", "*.mp4").PromptForSingleSelection()
	}
	app.Window.NewWithOptions(application.WebviewWindowOptions{Title: "Owl · GB28181 设备模拟器", Width: 1120, Height: 780, MinWidth: 940, MinHeight: 680, URL: "/"})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
