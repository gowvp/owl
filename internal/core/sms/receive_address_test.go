package sms

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestReceiveAddressCandidates(t *testing.T) {
	var addrs []net.Addr
	for _, raw := range []string{"192.168.1.9", "10.1.2.3", "192.168.1.9", "100.64.2.3", "127.0.0.1", "169.254.2.3", "8.8.8.8", "fd00::9"} {
		addrs = append(addrs, &net.IPAddr{IP: net.ParseIP(raw)})
	}
	lan := localReceiveIPv4s(addrs)
	if !slices.Equal(lan, []string{"192.168.1.9", "10.1.2.3", "100.64.2.3"}) {
		t.Fatalf("local candidates: %v", lan)
	}
	for _, tc := range []struct {
		configured string
		container  bool
		want       string
	}{
		{"127.0.0.1", false, lan[0]}, {"", true, ""}, {" media.example.org ", true, "media.example.org"},
	} {
		if got := DefaultReceiveAddress(tc.configured, lan, tc.container); got != tc.want {
			t.Fatalf("default for %q: %q, want %q", tc.configured, got, tc.want)
		}
	}
}

func TestPublicReceiveIPv4(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"public", `{"code":0,"data":{"addr":"8.8.4.4"}}`, "8.8.4.4", 200},
		{"upstream refused", `{"code":-412,"data":{"addr":"8.8.4.4"}}`, "", 200},
		{"HTTP failure", `{"code":0,"data":{"addr":"8.8.4.4"}}`, "", 503},
		{"private", `{"code":0,"data":{"addr":"172.16.0.1"}}`, "", 200},
		{"shared NAT", `{"code":0,"data":{"addr":"100.64.1.2"}}`, "", 200},
		{"IPv6", `{"code":0,"data":{"addr":"2001:db8::1"}}`, "", 200},
		{"invalid JSON", "not json", "", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
					t.Error("unexpected credentials or method")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			if got := discoverPublicIPv4(t.Context(), server.Client(), server.URL); got != tc.want {
				t.Fatalf("public address: %q, want %q", got, tc.want)
			}
		})
	}
}
