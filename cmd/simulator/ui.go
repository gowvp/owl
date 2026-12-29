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
	pick    func() (string, error)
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
		gbsim.PositionState
		Password        *string
		Event, ID, Name string
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&in); err != nil {
		http.Error(w, "请求格式错误", 400)
		return
	}
	// Never hold the shutdown lock while the native file picker is open.
	var file string
	var err error
	if r.URL.Path == "/source" {
		file, err = h.pick()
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
		err = h.sim.SaveConfig(in.Config, in.Password)
	case "/transport":
		err = h.sim.SetTransport(in.Transport)
	case "/version":
		err = h.sim.SetVersion(in.Version)
	case "/start":
		var tool string
		if err = h.sim.SaveConfig(in.Config, in.Password); err == nil {
			tool, err = h.prepareTool()
		}
		if err == nil {
			err = h.sim.Start(tool)
		}
	case "/source":
		if file != "" {
			var tool string
			tool, err = h.prepareTool()
			if err == nil {
				err = h.sim.Video(tool, file, filepath.Base(file))
			}
		}
	case "/stop":
		h.sim.Stop()
	case "/channel":
		err = h.sim.Change(in.Event, in.ID, in.Name)
	case "/position":
		err = h.sim.SetPosition(in.PositionState)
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
	state := h.sim.Status()
	hasPassword := state.Config.Password != ""
	state.Config.Password = ""
	json.NewEncoder(w).Encode(struct {
		gbsim.SessionState
		Version     string
		HasPassword bool
	}{state, h.version, hasPassword})
}
