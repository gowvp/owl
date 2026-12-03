package player

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

type Request struct {
	URL      string `json:"url"`
	Protocol string `json:"protocol"`
}

type Response struct {
	Ready bool   `json:"ready"`
	Error string `json:"error,omitempty"`
}

type sdlAPI struct {
	init              func(uint32) int32
	quit              func()
	getError          func() string
	glSetAttribute    func(int32, int32) int32
	createWindow      func(string, int32, int32, int32, int32, uint32) uintptr
	destroyWindow     func(uintptr)
	glCreateContext   func(uintptr) uintptr
	glDeleteContext   func(uintptr)
	glMakeCurrent     func(uintptr, uintptr) int32
	glGetProcAddress  func(uintptr) uintptr
	glGetDrawableSize func(uintptr, *int32, *int32)
	glSetSwapInterval func(int32) int32
	glSwapWindow      func(uintptr)
	pollEvent         func(unsafe.Pointer) int32
	setWindowTitle    func(uintptr, string)
	setFullscreen     func(uintptr, uint32) int32
}

func (s *sdlAPI) load(l library) error {
	return l.bindAll(map[string]any{
		"SDL_Init": &s.init, "SDL_Quit": &s.quit, "SDL_GetError": &s.getError, "SDL_GL_SetAttribute": &s.glSetAttribute,
		"SDL_CreateWindow": &s.createWindow, "SDL_DestroyWindow": &s.destroyWindow, "SDL_GL_CreateContext": &s.glCreateContext,
		"SDL_GL_DeleteContext": &s.glDeleteContext, "SDL_GL_MakeCurrent": &s.glMakeCurrent, "SDL_GL_GetProcAddress": &s.glGetProcAddress,
		"SDL_GL_GetDrawableSize": &s.glGetDrawableSize, "SDL_GL_SetSwapInterval": &s.glSetSwapInterval, "SDL_GL_SwapWindow": &s.glSwapWindow,
		"SDL_PollEvent": &s.pollEvent, "SDL_SetWindowTitle": &s.setWindowTitle, "SDL_SetWindowFullscreen": &s.setFullscreen,
	})
}

type mpvAPI struct {
	create                  func() uintptr
	initialize              func(uintptr) int32
	terminateDestroy        func(uintptr)
	setOption               func(uintptr, string, string) int32
	command                 func(uintptr, unsafe.Pointer) int32
	waitEvent               func(uintptr, float64) *mpvEvent
	errorString             func(int32) string
	renderCreate            func(*uintptr, uintptr, *renderParam) int32
	renderFree              func(uintptr)
	renderSetUpdateCallback func(uintptr, uintptr, uintptr)
	renderUpdate            func(uintptr) uint64
	render                  func(uintptr, *renderParam) int32
	renderReportSwap        func(uintptr)
}
type mpvEvent struct {
	ID, Error int32
	Reply     uint64
	Data      unsafe.Pointer
}
type endFileEvent struct{ Reason, Error int32 }
type renderParam struct {
	Type int32
	_    int32
	Data unsafe.Pointer
}
type glInit struct{ GetProcAddress, Context uintptr }
type glFBO struct{ FBO, W, H, InternalFormat int32 }

func (m *mpvAPI) load(l library) error {
	return l.bindAll(map[string]any{
		"mpv_create": &m.create, "mpv_initialize": &m.initialize, "mpv_terminate_destroy": &m.terminateDestroy,
		"mpv_set_option_string": &m.setOption, "mpv_command": &m.command, "mpv_wait_event": &m.waitEvent, "mpv_error_string": &m.errorString,
		"mpv_render_context_create": &m.renderCreate, "mpv_render_context_free": &m.renderFree,
		"mpv_render_context_set_update_callback": &m.renderSetUpdateCallback, "mpv_render_context_update": &m.renderUpdate,
		"mpv_render_context_render": &m.render, "mpv_render_context_report_swap": &m.renderReportSwap,
	})
}
func (m *mpvAPI) check(code int32, what string) error {
	if code < 0 {
		return fmt.Errorf("%s: %s", what, m.errorString(code))
	}
	return nil
}
func (m *mpvAPI) cmd(h uintptr, args ...string) error {
	strings := make([][]byte, len(args))
	ptrs := make([]*byte, len(args)+1)
	for i, arg := range args {
		strings[i] = append([]byte(arg), 0)
		ptrs[i] = &strings[i][0]
	}
	code := m.command(h, unsafe.Pointer(&ptrs[0]))
	runtime.KeepAlive(strings)
	runtime.KeepAlive(ptrs)
	return m.check(code, "mpv command")
}

// Probe checks the exact runtime libraries/symbols without opening a window.
func Probe(dir string) error {
	ml, err := openLibrary(dir, true)
	if err != nil {
		return err
	}
	defer ml.close()
	sl, err := openLibrary(dir, false)
	if err != nil {
		return err
	}
	defer sl.close()
	var m mpvAPI
	var s sdlAPI
	return errors.Join(m.load(ml), s.load(sl))
}

// RunChild is used only by Owl's private player subprocess. The stream URL is
// read from an inherited pipe (not a shell or command-line argument). EOF means
// the parent disappeared, including forced termination.
func RunChild(dir string, parent io.Reader, out io.Writer) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	reader := bufio.NewReader(parent)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return err
	}
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return err
	}
	if req.URL == "" {
		return fmt.Errorf("empty playback request")
	}
	lost := make(chan struct{})
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		_, _ = io.Copy(io.Discard, reader)
		close(lost)
		// A stuck native library must not keep video windows alive after Owl exits.
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			os.Exit(0)
		}
	}()
	err = renderWindow(dir, req, lost, func() error {
		return json.NewEncoder(out).Encode(Response{Ready: true})
	})
	if err != nil {
		_ = json.NewEncoder(out).Encode(Response{Error: err.Error()})
	}
	return err
}

func renderWindow(dir string, req Request, lost <-chan struct{}, onReady func() error) error {
	// Initialize the system graphics driver before loading mpv's portable
	// dependency set. Mesa/NVIDIA drivers must use their host GL/C++ ABI.
	sl, err := openLibrary(dir, false)
	if err != nil {
		return err
	}
	defer sl.close()
	var s sdlAPI
	if err = s.load(sl); err != nil {
		return err
	}
	if s.init(0x20) != 0 {
		return fmt.Errorf("SDL video: %s", s.getError())
	}
	defer s.quit()
	// SDL_GL_CONTEXT_PROFILE_CORE, OpenGL 3.2 is supported by Cocoa, X11/Wayland and Windows.
	_ = s.glSetAttribute(17, 3)
	_ = s.glSetAttribute(18, 2)
	_ = s.glSetAttribute(21, 1)
	_ = s.glSetAttribute(5, 1)
	if runtime.GOOS == "darwin" {
		_ = s.glSetAttribute(20, 2)
	}
	title := "Owl · " + req.Protocol + " · libmpv"
	window := s.createWindow(title+" — connecting", 0x2fff0000, 0x2fff0000, 960, 540, 0x2|0x20|0x2000)
	if window == 0 {
		return fmt.Errorf("SDL window: %s", s.getError())
	}
	defer s.destroyWindow(window)
	gl := s.glCreateContext(window)
	if gl == 0 {
		return fmt.Errorf("OpenGL context: %s", s.getError())
	}
	defer s.glDeleteContext(gl)
	if s.glMakeCurrent(window, gl) != 0 {
		return fmt.Errorf("OpenGL current: %s", s.getError())
	}
	_ = s.glSetSwapInterval(1)
	ml, err := openLibrary(dir, true)
	if err != nil {
		return err
	}
	defer ml.close()
	var m mpvAPI
	if err = m.load(ml); err != nil {
		return err
	}
	handle := m.create()
	if handle == 0 {
		return fmt.Errorf("mpv_create failed")
	}
	defer m.terminateDestroy(handle)
	// No external configuration/scripts. Copy-back hardware decode works with
	// SDL's GL context on the supported platforms, with software fallback.
	for _, opt := range [][2]string{
		{"config", "no"}, {"load-scripts", "no"}, {"ytdl", "no"}, {"terminal", "no"}, {"vo", "libmpv"}, {"hwdec", "auto-copy"},
		{"cache", "no"}, {"demuxer-readahead-secs", "0.2"}, {"network-timeout", "10"}, {"rtsp-transport", "tcp"}, {"idle", "yes"},
	} {
		code := m.setOption(handle, opt[0], opt[1])
		// LGPL builds without Lua omit these options entirely. Do not
		// ignore errors for other options or for invalid option values.
		if code == -5 && (opt[0] == "load-scripts" || opt[0] == "ytdl") {
			continue
		}
		if err = m.check(code, "mpv option "+opt[0]); err != nil {
			return err
		}
	}
	// The portable Linux build includes PulseAudio and ALSA clients. Its
	// PipeWire client needs host-matched modules/configuration; use the
	// PulseAudio compatibility socket (including PipeWire-Pulse) instead.
	// If neither audio server/device is available, video still plays.
	if runtime.GOOS == "linux" {
		if err = m.check(m.setOption(handle, "ao", "pulse,alsa,null"), "mpv audio output"); err != nil {
			return err
		}
	}
	if err = m.check(m.initialize(handle), "mpv initialize"); err != nil {
		return err
	}
	var render uintptr
	api := []byte("opengl\x00")
	proc := purego.NewCallback(func(_ uintptr, name uintptr) uintptr { return s.glGetProcAddress(name) })
	init := glInit{GetProcAddress: proc}
	params := []renderParam{{Type: 1, Data: unsafe.Pointer(&api[0])}, {Type: 2, Data: unsafe.Pointer(&init)}, {}}
	if err = m.check(m.renderCreate(&render, handle, &params[0]), "mpv OpenGL renderer"); err != nil {
		return err
	}
	defer m.renderFree(render)
	var dirty atomic.Bool
	callback := purego.NewCallback(func(_ uintptr) { dirty.Store(true) })
	m.renderSetUpdateCallback(render, callback, 0)
	defer m.renderSetUpdateCallback(render, 0, 0)
	defer func() { _ = m.cmd(handle, "stop") }()
	if err = m.cmd(handle, "loadfile", req.URL, "replace"); err != nil {
		return err
	}
	var oldW, oldH int32
	fullscreen := false
	started := false
	for {
		select {
		case <-lost:
			return nil
		default:
		}
		// SDL_Event is 56 bytes on our 64-bit targets; allocate aligned space.
		var event [16]uint64
		for s.pollEvent(unsafe.Pointer(&event[0])) != 0 {
			kind := uint32(event[0])
			if kind == 0x100 || (kind == 0x200 && byte(event[1]>>32) == 14) {
				return nil
			}
			if kind == 0x300 {
				key := int32(event[2] >> 32)
				switch key {
				case 27:
					return nil // Escape
				case 32:
					_ = m.cmd(handle, "cycle", "pause")
				case 'm':
					_ = m.cmd(handle, "cycle", "mute")
				case 'f':
					fullscreen = !fullscreen
					var flag uint32
					if fullscreen {
						flag = 0x1001
					}
					_ = s.setFullscreen(window, flag)
				}
			}
		}
		for {
			ev := m.waitEvent(handle, 0)
			if ev == nil || ev.ID == 0 {
				break
			}
			switch ev.ID {
			case 1:
				return nil
			case 8:
				if !started {
					started = true
					if err = onReady(); err != nil {
						return err
					}
				}
				s.setWindowTitle(window, title)
			case 7:
				if ev.Data != nil {
					e := (*endFileEvent)(ev.Data)
					if e.Reason == 4 {
						return m.check(e.Error, "media playback failed")
					}
					if e.Reason == 0 && started {
						return nil
					}
					if e.Reason == 0 && !started {
						return fmt.Errorf("media stream ended before playback")
					}
					if e.Reason == 5 {
						return fmt.Errorf("unexpected playlist redirect")
					}
				}
			}
		}
		var w, h int32
		s.glGetDrawableSize(window, &w, &h)
		changed := dirty.Swap(false)
		redraw := false
		if changed {
			redraw = m.renderUpdate(render)&1 != 0
		}
		if w > 0 && h > 0 && (redraw || w != oldW || h != oldH) {
			fbo := glFBO{W: w, H: h}
			flip := int32(1)
			renderParams := []renderParam{{Type: 3, Data: unsafe.Pointer(&fbo)}, {Type: 4, Data: unsafe.Pointer(&flip)}, {}}
			if err = m.check(m.render(render, &renderParams[0]), "render frame"); err != nil {
				return err
			}
			s.glSwapWindow(window)
			m.renderReportSwap(render)
			oldW, oldH = w, h
		}
		time.Sleep(8 * time.Millisecond)
	}
}
