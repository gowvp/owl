// Package webui augments the upstream gb28181_web release without modifying its files.
package webui

import (
	"bytes"
	_ "embed"
)

const (
	ScriptPath          = "/__owl/device-push.js"
	SimulatorScriptPath = "/__owl/simulator.js"
)

//go:embed device-push.js
var SettingsJS []byte

//go:embed simulator.js
var SimulatorJS []byte

func WithSettings(html []byte) []byte {
	html = injectScript(html, ScriptPath)
	return injectScript(html, SimulatorScriptPath)
}

func injectScript(html []byte, path string) []byte {
	if bytes.Contains(html, []byte(path)) {
		return html
	}
	tag := []byte(`<script defer src="` + path + `"></script>`)
	if !bytes.Contains(html, []byte("</body>")) {
		return append(html, tag...)
	}
	return bytes.Replace(html, []byte("</body>"), append(tag, []byte("</body>")...), 1)
}
