package player

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

type Request struct {
	URL      string `json:"url"`
	Protocol string `json:"protocol"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
}

type Response struct {
	Ready  bool   `json:"ready"`
	Error  string `json:"error,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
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

// FrameSize normalizes the requested surface to a bounded, 16:9 RGB buffer.
// A multiple of 16 pixels gives libmpv a 64-byte aligned stride.
func FrameSize(width, height int) (int, int) {
	if width <= 0 {
		width = 960
	}
	width = max(320, min(1280, width))
	width = width / 16 * 16
	return width, width * 9 / 16
}

type Control struct {
	Action string `json:"action"`
	Value  bool   `json:"value"`
	Volume int    `json:"volume"`
}

// Probe checks the actual bundled software render API. It creates no window.
func Probe(dir string) error {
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
	if err = m.check(m.setOption(handle, "vo", "libmpv"), "mpv video output"); err != nil {
		return err
	}
	if err = m.check(m.setOption(handle, "ao", "null"), "mpv probe audio"); err != nil {
		return err
	}
	if err = m.check(m.initialize(handle), "mpv initialize"); err != nil {
		return err
	}
	render, err := softwareContext(&m, handle)
	if err != nil {
		return err
	}
	m.renderFree(render)
	// Keep checking the bundled SDL library for compatibility with existing packages.
	sl, err := openLibrary(dir, false)
	if err != nil {
		return err
	}
	sl.close()
	return nil
}

func softwareContext(m *mpvAPI, handle uintptr) (uintptr, error) {
	api := []byte("sw\x00")
	params := []renderParam{{Type: 1, Data: unsafe.Pointer(&api[0])}, {}}
	var render uintptr
	err := m.check(m.renderCreate(&render, handle, &params[0]), "mpv in-memory renderer")
	runtime.KeepAlive(api)
	return render, err
}

// After the initial JSON readiness message the child sends fixed-size RGBA
// frames prefixed by a big-endian uint32 length. Zero marks a terminal JSON
// response. The parent drains the pipe and retains only the latest frame.
func WriteFrame(out io.Writer, frame []byte) error {
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(frame)))
	if _, err := out.Write(header[:]); err != nil {
		return err
	}
	if len(frame) > 0 {
		_, err := out.Write(frame)
		return err
	}
	return nil
}

func ReadFrame(in io.Reader, frame []byte) (bool, error) {
	var header [4]byte
	if _, err := io.ReadFull(in, header[:]); err != nil {
		return false, err
	}
	length := binary.BigEndian.Uint32(header[:])
	if length == 0 {
		return false, nil
	}
	if uint32(len(frame)) != length {
		return false, fmt.Errorf("invalid native frame size %d", length)
	}
	_, err := io.ReadFull(in, frame)
	return err == nil, err
}

// RunChild decodes and renders into memory using libmpv. It never creates an
// SDL/OS window. Audio remains on the native audio device. Closing the parent
// pipe stops playback, even if the parent is killed.
func RunChild(dir string, parent io.Reader, out io.Writer) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	reader := bufio.NewReader(parent)
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return err
	}
	var req Request
	if err = json.Unmarshal(line, &req); err != nil {
		return err
	}
	if req.URL == "" {
		return fmt.Errorf("empty playback request")
	}
	req.Width, req.Height = FrameSize(req.Width, req.Height)
	lost, finished := make(chan struct{}), make(chan struct{})
	defer close(finished)
	controls := make(chan Control, 8)
	go func() {
		decoder := json.NewDecoder(reader)
		for {
			var c Control
			if decoder.Decode(&c) != nil {
				break
			}
			select {
			case controls <- c:
			case <-finished:
				return
			}
		}
		close(lost)
		select {
		case <-finished:
		case <-time.After(3 * time.Second):
			os.Exit(0)
		}
	}()
	ready := false
	err = renderFrames(dir, req, lost, controls, func() error {
		if err := json.NewEncoder(out).Encode(Response{Ready: true, Width: req.Width, Height: req.Height}); err != nil {
			return err
		}
		ready = true
		return nil
	}, func(frame []byte) error { return WriteFrame(out, frame) })
	if ready {
		_ = WriteFrame(out, nil)
	}
	final := Response{}
	if err != nil {
		final.Error = err.Error()
	}
	_ = json.NewEncoder(out).Encode(final)
	return err
}

func renderFrames(dir string, req Request, lost <-chan struct{}, controls <-chan Control, onReady func() error, onFrame func([]byte) error) error {
	if req.Protocol == "WS-FLV" {
		localURL, closeRelay, err := startWSFLVRelay(req.URL, lost)
		if err != nil {
			return err
		}
		defer closeRelay()
		req.URL = localURL
	}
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
	cache, readahead := "no", "0.2"
	if req.Protocol == "HLS" {
		cache, readahead = "yes", "1"
	}
	for _, opt := range [][2]string{
		{"config", "no"}, {"load-scripts", "no"}, {"ytdl", "no"}, {"terminal", "no"}, {"vo", "libmpv"}, {"hwdec", "auto-copy"},
		{"cache", cache}, {"demuxer-readahead-secs", readahead}, {"network-timeout", "10"}, {"rtsp-transport", "tcp"}, {"idle", "yes"},
	} {
		code := m.setOption(handle, opt[0], opt[1])
		if code == -5 && (opt[0] == "load-scripts" || opt[0] == "ytdl") {
			continue
		}
		if err = m.check(code, "mpv option "+opt[0]); err != nil {
			return err
		}
	}
	if runtime.GOOS == "linux" {
		if err = m.check(m.setOption(handle, "ao", "pulse,alsa,null"), "mpv audio output"); err != nil {
			return err
		}
	}
	if err = m.check(m.initialize(handle), "mpv initialize"); err != nil {
		return err
	}
	render, err := softwareContext(&m, handle)
	if err != nil {
		return err
	}
	defer m.renderFree(render)
	var dirty atomic.Bool
	// The Windows callback trampoline requires one uintptr-sized return
	// value even for a C void callback. The C caller ignores that register.
	callback := purego.NewCallback(func(_ uintptr) uintptr { dirty.Store(true); return 0 })
	m.renderSetUpdateCallback(render, callback, 0)
	defer m.renderSetUpdateCallback(render, 0, 0)
	defer func() { _ = m.cmd(handle, "stop") }()
	if err = m.cmd(handle, "loadfile", req.URL, "replace"); err != nil {
		return err
	}

	// Align the RGB0 buffer and stride for libmpv's SIMD scaler. RGB0's spare
	// byte is undefined, so make it opaque before exposing it to Canvas.
	size := [2]int32{int32(req.Width), int32(req.Height)}
	stride := uintptr(req.Width * 4)
	backing := make([]byte, int(stride)*req.Height+63)
	offset := int((64 - uintptr(unsafe.Pointer(&backing[0]))%64) % 64)
	frame := backing[offset : offset+int(stride)*req.Height]
	format := []byte("rgb0\x00")
	params := []renderParam{{Type: 17, Data: unsafe.Pointer(&size[0])}, {Type: 18, Data: unsafe.Pointer(&format[0])}, {Type: 19, Data: unsafe.Pointer(&stride)}, {Type: 20, Data: unsafe.Pointer(&frame[0])}, {}}
	started := false
	var lastFrame time.Time
	for {
		select {
		case <-lost:
			return nil
		default:
		}
		select {
		case c := <-controls:
			if c.Action == "volume" && c.Volume >= 0 && c.Volume <= 100 {
				_ = m.cmd(handle, "set_property", "volume", strconv.Itoa(c.Volume))
			}
			if c.Action == "pause" || c.Action == "mute" {
				value := "no"
				if c.Value {
					value = "yes"
				}
				_ = m.cmd(handle, "set_property", c.Action, value)
			}
		default:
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
			case 7:
				if ev.Data != nil {
					e := (*endFileEvent)(ev.Data)
					if e.Reason == 4 {
						return m.check(e.Error, "media playback failed")
					}
					if e.Reason == 0 {
						if !started {
							return fmt.Errorf("media stream ended before playback")
						}
						return nil
					}
					if e.Reason == 5 {
						return fmt.Errorf("unexpected playlist redirect")
					}
				}
			}
		}
		if started && dirty.Swap(false) && m.renderUpdate(render)&1 != 0 {
			if time.Since(lastFrame) < time.Second/30 {
				skip := int32(1)
				skipParams := []renderParam{{Type: 13, Data: unsafe.Pointer(&skip)}, {}}
				if err = m.check(m.render(render, &skipParams[0]), "skip frame"); err != nil {
					return err
				}
			} else {
				if err = m.check(m.render(render, &params[0]), "render inline frame"); err != nil {
					return err
				}
				for i := 3; i < len(frame); i += 4 {
					frame[i] = 255
				}
				if err = onFrame(frame); err != nil {
					return err
				}
				lastFrame = time.Now()
			}
		}
		runtime.KeepAlive(backing)
		runtime.KeepAlive(format)
		time.Sleep(4 * time.Millisecond)
	}
}
