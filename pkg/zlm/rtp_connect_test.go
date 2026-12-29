package zlm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestConnectRTPServerContract(t *testing.T) {
	for _, tcase := range []struct {
		name, body string
		status     int
		bad        bool
	}{
		{"success", `{"code":0}`, 200, false}, {"engine error", `{"code":-1,"msg":"dial failed"}`, 200, true}, {"HTTP error", `{"code":0}`, 502, true}, {"missing code", `{}`, 200, true},
	} {
		t.Run(tcase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/index/api/connectRtpServer" || r.Method != http.MethodPost {
					t.Error("unexpected method/path")
				}
				var data struct {
					Secret string `json:"secret"`
					Stream string `json:"stream_id"`
					Host   string `json:"dst_url"`
					Port   int    `json:"dst_port"`
				}
				if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.Secret != "fixture" || data.Stream != "ch_playback" || data.Host != "192.168.2.30" || data.Port != 45000 {
					t.Errorf("incorrect request: %+v %v", data, err)
				}
				w.WriteHeader(tcase.status)
				_, _ = w.Write([]byte(tcase.body))
			}))
			defer server.Close()
			eng := NewEngine().SetConfig(Config{URL: server.URL, Secret: "fixture"})
			e := eng.ConnectRTPServer(t.Context(), "ch_playback", "192.168.2.30", 45000)
			if (e != nil) != tcase.bad {
				t.Fatalf("unexpected result %v", e)
			}
		})
	}
}
func TestConnectRTPServerCancellation(t *testing.T) {
	called := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(called)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)
	eng := NewEngine().SetConfig(Config{URL: srv.URL})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- eng.ConnectRTPServer(ctx, "stream", "127.0.0.1", 12345) }()
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("no HTTP call")
	}
	cancel()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("canceled request succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("canceled request stuck")
	}
}
