//go:build desktop

package desktop

import (
	"bytes"
	_ "embed"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gowvp/owl/internal/webui"
)

//go:embed frontend/web-update.js
var webUpdateScript []byte

// WebUpdateHandler decorates only the desktop-served HTML, leaving the
// upstream web release and all its static assets unchanged.
func WebUpdateHandler(assets string, next http.Handler) http.Handler {
	const scriptPath = "/__owl_desktop/update.js"
	www := filepath.Join(assets, "www")
	original, err := os.ReadFile(filepath.Join(www, "index.html"))
	if err != nil {
		return next
	}
	original = webui.WithSettings(original)
	script := []byte("<script defer src=\"" + scriptPath + "\"></script>")
	html := bytes.Replace(original, []byte("</body>"), append(script, []byte("</body>")...), 1)
	if bytes.Equal(original, html) {
		html = append(original, script...)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			path := r.URL.Path
			if path == scriptPath {
				w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				_, _ = w.Write(webUpdateScript)
				return
			}
			spa := false
			if rel, ok := strings.CutPrefix(path, "/web/"); ok && filepath.IsLocal(filepath.FromSlash(rel)) && strings.Contains(r.Header.Get("Accept"), "text/html") {
				_, err := os.Stat(filepath.Join(www, filepath.FromSlash(rel)))
				spa = os.IsNotExist(err)
			}
			if path == "/web/" || path == "/web/index.html" || spa {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				_, _ = w.Write(html)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
