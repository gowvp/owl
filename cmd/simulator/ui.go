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
	device  *gbsim.Device
	source  *gbsim.MP4
	pick    func() (string, error)
	tool    string
	closed  bool
}

func (h *interfaceHandler) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	if h.device != nil {
		h.device.Close()
		h.device = nil
	}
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
	case "/start":
		if h.device != nil {
			http.Error(w, "已有设备正在运行", 409)
			return
		}
		h.device, err = gbsim.Start(in.Config)
		if err == nil {
			h.device.SetSource(h.source)
		}
	case "/source", "/reset":
		var src *gbsim.MP4
		if r.URL.Path == "/source" {
			if file == "" {
				break
			}
			src, err = h.chooseSource(file)
		}
		if err == nil {
			h.source = src
			if h.device != nil {
				h.device.SetSource(src)
			}
		}
	case "/stop":
		if h.device != nil {
			h.device.Close()
			h.device = nil
		}
	case "/channel":
		if h.device == nil {
			http.Error(w, "请先注册设备", 409)
			return
		}
		err = h.device.Change(in.Event, in.ID, in.Name)
	case "/state":
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var state gbsim.State
	if h.device != nil {
		state = h.device.State()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		gbsim.State
		Version string
		Running bool
		Source  string
		Custom  bool
	}{state, h.version, h.device != nil, h.source.Label(), h.source != nil})
}
