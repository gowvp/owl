package player

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWSFLVRelay(t *testing.T) {
	const route = "/proxy/sms/live/test.live.flv?token=fixture"
	parts := [][]byte{[]byte("FLV\x01\x05"), bytes.Repeat([]byte{0x12, 0x34}, 50<<10)}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != route {
			t.Errorf("unexpected upstream route: %s", r.URL.RequestURI())
			http.Error(w, "wrong route", 400)
			return
		}
		up := websocket.Upgrader{}
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if err := conn.WriteMessage(websocket.TextMessage, []byte("ignore non-binary messages")); err != nil {
			t.Error(err)
			return
		}
		for _, part := range parts {
			if err := conn.WriteMessage(websocket.BinaryMessage, part); err != nil {
				t.Error(err)
				return
			}
		}
	}))
	defer upstream.Close()
	lost := make(chan struct{})
	localURL, closeRelay, err := startWSFLVRelay("ws"+strings.TrimPrefix(upstream.URL, "http")+route, lost)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRelay()
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(localURL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "video/x-flv" || !bytes.Equal(got, bytes.Join(parts, nil)) {
		t.Fatalf("relay: status=%d bytes=%d err=%v", resp.StatusCode, len(got), err)
	}
	resp, err = client.Get(localURL + ".invalid")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("unknown relay route returned %d", resp.StatusCode)
	}
	close(lost)
	// Closing the parent input must also dispose of the private listener.
	deadline := time.Now().Add(time.Second)
	for {
		resp, err = client.Get(localURL + ".invalid")
		if err != nil {
			break
		}
		resp.Body.Close()
		if time.Now().After(deadline) {
			t.Fatal("relay survived parent shutdown")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWSFLVRelayRejectsUnexpectedURLs(t *testing.T) {
	for _, source := range []string{
		"ws://192.0.2.1:15123/proxy/sms/live/test.live.flv?token=fixture",
		"ws://127.0.0.1:15123/proxy/sms/live/test.live.flv",
		"ws://127.0.0.1:15123/proxy/sms/live/../test.live.flv?token=fixture",
		"ws://127.0.0.1:15123/other/test.flv?token=fixture",
		"http://127.0.0.1:15123/proxy/sms/live/test.live.flv?token=fixture",
	} {
		if _, stop, err := startWSFLVRelay(source, make(chan struct{})); err == nil {
			stop()
			t.Errorf("accepted %s", source)
		}
	}
}
