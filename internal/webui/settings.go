// Package webui augments the upstream gb28181_web release without modifying its files.
package webui

import (
	"bytes"
	_ "embed"
)

const ScriptPath = "/__owl/device-push.js"

//go:embed device-push.js
var SettingsJS []byte

func WithSettings(html []byte) []byte {
	if bytes.Contains(html, []byte(ScriptPath)) {
		return html
	}
	tag := []byte(`<script defer src="` + ScriptPath + `"></script>`)
	if !bytes.Contains(html, []byte("</body>")) {
		return append(html, tag...)
	}
	return bytes.Replace(html, []byte("</body>"), append(tag, []byte("</body>")...), 1)
}
