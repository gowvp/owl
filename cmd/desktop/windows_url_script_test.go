//go:build desktop

package main

import (
	"strings"
	"testing"
)

func TestGuardedWindowsURLScript(t *testing.T) {
	const script = "window.fixtureCalled = true;"
	js := guardedWindowsURLScript("http://127.0.0.1:15123/web/", script)
	for _, fragment := range []string{"window.top !== window", `location.origin !== "http://127.0.0.1:15123"`, "window.__owlWindowsURLScript", `Object.defineProperty(window, "__owlWindowsURLScript", {value:true})`, script} {
		if !strings.Contains(js, fragment) {
			t.Fatalf("missing %s", fragment)
		}
	}
	for _, raw := range []string{"", "file:///tmp/x", "https://", "javascript:alert(1)"} {
		if result := guardedWindowsURLScript(raw, script); result != "" {
			t.Fatalf("unexpected script for invalid URL %q", raw)
		}
	}
}
