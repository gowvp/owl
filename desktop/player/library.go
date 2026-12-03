// Package player renders video with libmpv in a native SDL/OpenGL window.
// The renderer runs in a separate process so Cocoa/SDL owns its main thread.
package player

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/ebitengine/purego"
)

type library struct{ handle uintptr }

func openLibrary(dir string, mpv bool) (library, error) {
	var name string
	switch runtime.GOOS {
	case "windows":
		name = "SDL2.dll"
		if mpv {
			name = "libmpv-2.dll"
		}
	case "linux":
		name = "libSDL2-2.0.so.0"
		if mpv {
			name = "libmpv.so.2"
		}
	case "darwin":
		name = "libSDL2-2.0.0.dylib"
		if mpv {
			name = "libmpv.2.dylib"
		}
	default:
		return library{}, fmt.Errorf("unsupported player platform %s", runtime.GOOS)
	}
	path, err := filepath.Abs(filepath.Join(dir, name))
	if err != nil {
		return library{}, err
	}
	if _, err = os.Stat(path); err != nil {
		return library{}, fmt.Errorf("bundled player library missing: %w", err)
	}
	h, err := loadLibrary(path)
	if err != nil {
		return library{}, fmt.Errorf("load bundled player library %s: %w", path, err)
	}
	return library{h}, nil
}
func (l library) bind(name string, fn any) error {
	ptr, err := librarySymbol(l.handle, name)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	purego.RegisterFunc(fn, ptr)
	return nil
}
func (l library) close() {
	if l.handle != 0 {
		closeLibrary(l.handle)
	}
}
func (l library) bindAll(symbols map[string]any) error {
	for name, fn := range symbols {
		if err := l.bind(name, fn); err != nil {
			return err
		}
	}
	return nil
}
