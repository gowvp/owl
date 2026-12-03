package app

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"testing"
	"time"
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

func TestOptionalAIRetryPolicy(t *testing.T) {
	failed := aiAttempt{started: true, elapsed: time.Second, err: errors.New("missing dependency")}
	for _, tc := range []struct {
		name     string
		attempts []aiAttempt
		optional bool
		want     int
		delays   []time.Duration
	}{
		{"could not launch", []aiAttempt{{err: errors.New("missing interpreter")}}, true, 1, nil},
		{"rapid failures", []aiAttempt{failed, failed, failed}, true, 3, []time.Duration{2 * time.Second, 4 * time.Second}},
		{"normal worker can restart", []aiAttempt{failed, failed, {started: true, elapsed: time.Minute}, failed, failed, failed}, true, 6, []time.Duration{2 * time.Second, 4 * time.Second, 2 * time.Second, 2 * time.Second, 4 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			var delays []time.Duration
			superviseAI(context.Background(), tc.optional, func() aiAttempt {
				if calls >= len(tc.attempts) {
					t.Fatal("unexpected extra restart")
				}
				a := tc.attempts[calls]
				calls++
				return a
			}, func(_ context.Context, d time.Duration) bool { delays = append(delays, d); return true })
			if calls != tc.want || !reflect.DeepEqual(delays, tc.delays) {
				t.Fatalf("attempts=%d delays=%v", calls, delays)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	superviseAI(ctx, true, func() aiAttempt { calls++; cancel(); return failed }, func(context.Context, time.Duration) bool { t.Fatal("wait after cancellation"); return false })
	if calls != 1 {
		t.Fatal(calls)
	}
	// Previous standalone retry count remains unchanged.
	calls = 0
	superviseAI(context.Background(), false, func() aiAttempt { calls++; return failed }, func(context.Context, time.Duration) bool { return true })
	if calls != 100 {
		t.Fatal(calls)
	}
}
