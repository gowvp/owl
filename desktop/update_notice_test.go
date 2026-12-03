//go:build desktop

package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func noticeRequest(n *UpdateNotice, action, version, origin, token, remote string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"action": action, "version": version})
	r := httptest.NewRequest(http.MethodPost, n.origin+updateNoticeRoute, strings.NewReader(string(body)))
	r.Header.Set("Origin", origin)
	r.Header.Set("X-Owl-Desktop-Update-Token", token)
	r.RemoteAddr = remote
	w := httptest.NewRecorder()
	n.Wrap(http.NotFoundHandler()).ServeHTTP(w, r)
	return w
}

func TestUpdateNoticeApproval(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	started, finish, restarted := make(chan struct{}), make(chan struct{}), make(chan struct{})
	n, err := NewUpdateNotice(ctx, 15123, "v1.4.22", func(ctx context.Context, version string, progress func(int64, int64)) (func(), error) {
		calls.Add(1)
		if version != "v1.4.23" {
			t.Errorf("unexpected approved version: %s", version)
		}
		progress(25, 100)
		close(started)
		select {
		case <-finish:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		progress(100, 100)
		return func() { close(restarted) }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	do := func(action, version string) *httptest.ResponseRecorder {
		return noticeRequest(n, action, version, n.origin, n.token, "127.0.0.1:30000")
	}
	n.Offer(DesktopUpdate{Version: "v1.4.23", Size: 40 << 20})
	for _, tc := range []struct{ origin, token, remote string }{
		{n.origin, "", "127.0.0.1:30000"},
		{"https://remote.example", n.token, "127.0.0.1:30000"},
		{n.origin, n.token, "192.0.2.1:30000"},
	} {
		if got := noticeRequest(n, "approve", "v1.4.23", tc.origin, tc.token, tc.remote); got.Code != http.StatusForbidden {
			t.Fatalf("unauthorized approval: %d", got.Code)
		}
	}
	if got := do("status", ""); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"phase":"available"`) || strings.Contains(got.Body.String(), `"size"`) {
		t.Fatal(got.Code, got.Body.String())
	}
	if calls.Load() != 0 {
		t.Fatal("status check started an upgrade")
	}
	if got := do("approve", "v1.4.24"); got.Code != http.StatusConflict {
		t.Fatal("unoffered version accepted")
	}
	if got := do("approve", "v1.4.23"); got.Code != http.StatusOK {
		t.Fatal(got.Code, got.Body.String())
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("approved update did not start")
	}
	if state := n.snapshot(); state.Phase != "downloading" || state.Percent != 25 {
		t.Fatalf("incorrect progress: %+v", state)
	}
	for _, action := range []string{"approve", "dismiss"} {
		if got := do(action, "v1.4.23"); got.Code != http.StatusConflict {
			t.Fatal("active update could be replaced:", action)
		}
	}
	close(finish)
	select {
	case <-restarted:
	case <-time.After(time.Second):
		t.Fatal("successful update did not schedule restart")
	}
	if calls.Load() != 1 || n.snapshot().Phase != "restarting" {
		t.Fatal("incorrect completion")
	}
}

func TestUpdateNoticeDismissFailureRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	n, err := NewUpdateNotice(ctx, 15123, "v1.4.22", func(context.Context, string, func(int64, int64)) (func(), error) {
		calls.Add(1)
		return nil, errors.New("checksum mismatch")
	})
	if err != nil {
		t.Fatal(err)
	}
	n.Offer(DesktopUpdate{Version: "v1.4.23"})
	if !n.dismiss("v1.4.23") || n.snapshot().Phase != "" {
		t.Fatal("later did not hide the offer")
	}
	n.Offer(DesktopUpdate{Version: "v1.4.23"})
	if n.snapshot().Phase != "" || calls.Load() != 0 || n.approve("v1.4.23") {
		t.Fatal("dismissed offer was not retained")
	}
	n.Offer(DesktopUpdate{Version: "v1.4.24"})
	if !n.approve("v1.4.24") {
		t.Fatal("new version could not be approved")
	}
	deadline := time.Now().Add(time.Second)
	for n.snapshot().Phase != "failed" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if state := n.snapshot(); state.Phase != "failed" || state.Error != "checksum mismatch" {
		t.Fatalf("failure not retained: %+v", state)
	}
	if !n.dismiss("v1.4.24") {
		t.Fatal("could not dismiss failed upgrade")
	}
	n.Rollback()
	if n.snapshot().Phase != "rollback" || n.approve("") || !n.dismiss("") {
		t.Fatal("rollback state must only be dismissible")
	}
}

func TestUpdateNoticeScriptGuard(t *testing.T) {
	n, err := NewUpdateNotice(context.Background(), 15123, "v1.4.22", nil)
	if err != nil {
		t.Fatal(err)
	}
	js := n.JavaScript()
	if !strings.Contains(js, `location.origin !== "http://127.0.0.1:15123"`) ||
		!strings.Contains(js, "dialog.showModal()") || strings.Index(js, "location.origin !==") > strings.Index(js, n.token) {
		t.Fatal("update capability is not guarded by the trusted origin")
	}
}
