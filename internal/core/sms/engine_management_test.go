package sms

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
)

func managementTestServer(t *testing.T, secret string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	hits := new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Secret string }
		if r.URL.Path != "/index/api/getServerConfig" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Secret != secret {
			t.Error("management request used the wrong route or credentials")
			fmt.Fprint(w, `{"code":-100}`)
			return
		}
		hits.Add(1)
		fmt.Fprint(w, `{"code":0,"data":[{}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, hits
}

func TestEmbeddedManagementUsesItsOwnLoopbackPort(t *testing.T) {
	embedded, embeddedCalls := managementTestServer(t, "embedded")
	legacy, legacyCalls := managementTestServer(t, "legacy")
	mediaAddr := netip.MustParseAddrPort(legacy.Listener.Addr().String())
	defaultNode := &MediaServer{ID: DefaultMediaServerID, IP: mediaAddr.Addr().String(),
		Secret: "legacy", Ports: MediaServerPorts{HTTP: int(mediaAddr.Port())}}
	otherNode := *defaultNode
	otherNode.ID = "another"
	nm := NewNodeManager(nil)
	defer nm.Close()
	driver := nm.drivers[ProtocolZLMediaKit].(*ZLMDriver)

	if err := nm.SetEmbeddedManagement(strings.TrimPrefix(embedded.URL, "http://"), "embedded"); err != nil {
		t.Fatal(err)
	}
	if err := driver.Connect(t.Context(), defaultNode); err != nil {
		t.Fatal(err)
	}
	if defaultNode.Ports.HTTP != int(mediaAddr.Port()) || defaultNode.Ports.FLV != int(mediaAddr.Port()) || defaultNode.Secret != "legacy" {
		t.Fatal("runtime management port or secret was copied to public playback configuration")
	}
	for _, node := range []*MediaServer{defaultNode, &otherNode} {
		client := nm.ZLMManagementClient(node)
		if _, err := client.GetServerConfig(); err != nil {
			t.Fatal(err)
		}
	}
	for _, addr := range []string{"0.0.0.0:12345", "127.0.0.1:0", "localhost:12345"} {
		if err := nm.SetEmbeddedManagement(addr, "embedded"); err == nil {
			t.Fatalf("accepted invalid management address %q", addr)
		}
	}
	if err := nm.SetEmbeddedManagement("", ""); err != nil {
		t.Fatal(err)
	}
	if err := driver.Connect(t.Context(), defaultNode); err != nil {
		t.Fatal(err)
	}
	if embeddedCalls.Load() != 2 || legacyCalls.Load() != 2 {
		t.Fatalf("management calls: embedded=%d legacy=%d", embeddedCalls.Load(), legacyCalls.Load())
	}
}
