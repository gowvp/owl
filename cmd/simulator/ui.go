//go:build simulator

package main

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"github.com/gowvp/owl/internal/gbsim"
)

//go:embed index.html
var index []byte

type interfaceHandler struct {
	mu      sync.Mutex
	version string
	sim     *gbsim.Session
	pick    func() ([]string, error)
	tool    string
	closed  bool
}

func (h *interfaceHandler) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	h.sim.Close()
	if h.tool != "" {
		os.RemoveAll(filepath.Dir(h.tool))
		h.tool = ""
	}
}
func (h *interfaceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/" || r.URL.Path == "/index.html" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(index)
		return
	}
	if r.Method != "POST" || r.Header.Get("X-Owl-Simulator") != "1" {
		http.NotFound(w, r)
		return
	}
	var in struct {
		gbsim.Config
		Event, ID, Name, URL, SourceID string
		Transcode                      bool
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&in); err != nil {
		http.Error(w, "请求格式错误", 400)
		return
	}
	// Never hold the shutdown lock while the native file picker is open.
	var files []string
	var err error
	if r.URL.Path == "/source" {
		files, err = h.pick()
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		http.Error(w, "正在退出", 503)
		return
	}
	switch r.URL.Path {
	case "/save":
		err = h.sim.Save(in.Config)
	case "/start":
		var tool string
		if err = h.sim.Save(in.Config); err == nil {
			tool, err = h.prepareTool()
		}
		if err == nil {
			err = h.sim.Start(tool)
		}
	case "/source":
		if len(files) > 0 {
			var tool string
			tool, err = h.prepareTool()
			for _, file := range files {
				if err != nil {
					break
				}
				err = h.sim.AddVideo(tool, file, filepath.Base(file), in.Transcode)
			}
		}
	case "/stop":
		h.sim.Stop()
	case "/channel":
		err = h.sim.ChangeSource(in.Event, in.ID, in.Name, in.SourceID)
	case "/live":
		var tool string
		if tool, err = h.prepareTool(); err == nil {
			err = h.sim.AddLive(tool, in.URL, in.Name, in.Transcode)
		}
	case "/source-transcode":
		var tool string
		if tool, err = h.prepareTool(); err == nil {
			err = h.sim.SetSourceTranscode(tool, in.ID, in.Transcode)
		}
	case "/reprobe":
		var tool string
		if tool, err = h.prepareTool(); err == nil {
			err = h.sim.Reprobe(tool, in.ID)
		}
	case "/source-delete":
		err = h.sim.DeleteSource(in.ID)
	case "/state":
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		gbsim.SessionState
		Version string
	}{h.sim.Status(), h.version})
}
