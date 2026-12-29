//go:build simulator

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gowvp/owl/internal/gbsim"
)

func TestSimulatorInterfaceRealSession(t *testing.T) {
	cfg := gbsim.Config{Server: "127.0.0.1:15060", Platform: "34010000002000000001", Device: "34010000001110000001", Password: "fixture-sip-password"}
	sim, err := gbsim.OpenSession(filepath.Join(t.TempDir(), "simulator.toml"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sim.Close)
	h := &interfaceHandler{sim: sim, version: "fixture"}
	request := func(path, body string, auth bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if auth {
			r.Header.Set("X-Owl-Simulator", "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := request("/state", "{}", false); w.Code != http.StatusNotFound {
		t.Fatalf("untrusted request code=%d", w.Code)
	}
	state := request("/state", "{}", true)
	if state.Code != http.StatusOK || strings.Contains(state.Body.String(), cfg.Password) {
		t.Fatalf("state did not redact stored secret, code=%d", state.Code)
	}
	var response struct {
		HasPassword bool
		Config      gbsim.Config
		Position    gbsim.PositionState `json:"position"`
	}
	if err := json.Unmarshal(state.Body.Bytes(), &response); err != nil || !response.HasPassword || response.Config.Password != "" {
		t.Fatal("invalid redacted state")
	}
	w := request("/save", `{"Server":"127.0.0.1:15060","Platform":"34010000002000000001","Device":"34010000001110000001"}`, true)
	if w.Code != http.StatusOK || sim.Status().Config.Password != cfg.Password {
		t.Fatal("same-target save did not preserve omitted password")
	}
	w = request("/save", `{"Server":"example.test:5060","Platform":"34020000002000000001","Device":"34010000001110000001"}`, true)
	if w.Code != http.StatusOK || sim.Status().Config.Server != "example.test:5060" || sim.Status().Config.Password != "" {
		t.Fatalf("external target update failed or reused old secret: %d", w.Code)
	}
	w = request("/position", `{"longitude":117.23,"latitude":31.86,"speed":5,"direction":90,"altitude":30}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("position request code=%d body=%s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Position.Longitude != 117.23 || response.Position.Latitude != 31.86 {
		t.Fatal("position state did not reflect the submitted values")
	}
	w = request("/position", `{"longitude":999,"latitude":31.86}`, true)
	if w.Code == http.StatusOK {
		t.Fatal("invalid longitude unexpectedly accepted")
	}
}
