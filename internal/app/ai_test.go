package app

import (
	"os/exec"
	"testing"
)

func TestOptionalPythonLookup(t *testing.T) {
	look := func(name string) (string, error) {
		switch name {
		case "python.exe":
			return `C:\Users\User\AppData\Local\Microsoft\WindowsApps\python.exe`, nil
		case "python3.exe":
			return `C:\Python312\python3.exe`, nil
		}
		return "", exec.ErrNotFound
	}
	if got := findOptionalPython("windows", look); got != `C:\Python312\python3.exe` {
		t.Fatal(got)
	}
	if got := findOptionalPython("windows", func(string) (string, error) {
		return `C:\Users\User\AppData\Local\Microsoft\WindowsApps\python3.exe`, nil
	}); got != "" {
		t.Fatal("Store alias accepted:", got)
	}
	if got := findOptionalPython("windows", func(string) (string, error) { return "", exec.ErrNotFound }); got != "" {
		t.Fatal(got)
	}
}
