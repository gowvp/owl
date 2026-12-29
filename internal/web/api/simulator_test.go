package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/gbsim"
)

func TestSimulatorOwnerAndPassword(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "owner"
	uc := Usecase{Conf: &cfg}
	r := gin.New()
	uc.registerSimulator(r, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	defer uc.simulator.Close()

	request := func(method, path, body, actor string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", actor)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	for _, actor := range []string{"", "another user"} {
		w := request("GET", "/simulator", "", actor)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%d: %s", w.Code, w.Body)
		}
	}
	w := request("PUT", "/simulator/config", `{"Device":"34010000001110000002","Password":"test-sip-secret"}`, "owner")
	if w.Code != http.StatusOK {
		t.Fatalf("%d: %s", w.Code, w.Body)
	}
	for _, method := range []string{"GET", "PUT"} {
		path := "/simulator"
		if method == "PUT" {
			path += "/config"
		}
		w = request(method, path, `{"Device":"34010000001110000003"}`, "owner")
		var response struct {
			gbsim.SessionState
			HasPassword bool
		}
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || w.Code != http.StatusOK || !response.HasPassword || response.Config.Password != "" || strings.Contains(w.Body.String(), "test-sip-secret") {
			t.Fatalf("invalid or unsafe simulator response: %d, decode error %v", w.Code, err)
		}
	}
	w = request("PUT", "/simulator/config", `{"Device":"34010000001110000003","Password":""}`, "owner")
	if w.Code != http.StatusOK || uc.simulator.Status().Config.Password != "" {
		t.Fatal("explicit clear did not remove the password")
	}
}

func TestSimulatorVersionConfig(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "owner"
	uc := Usecase{Conf: &cfg}
	r := gin.New()
	uc.registerSimulator(r, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	t.Cleanup(uc.simulator.Close)
	for _, tc := range []struct {
		method, body, version string
		status                int
	}{
		{"GET", "", "2022", 200},
		{"PUT", `{"Device":"34010000001110000002","Version":"2016"}`, "2016", 200},
		{"PUT", `{"Device":"34010000001110000002"}`, "2016", 200},
		{"PUT", `{"Device":"34010000001110000002","Version":"2010"}`, "", 400},
		{"GET", "", "2016", 200},
		{"PUT", `{"Device":"34010000001110000002","Version":"2022"}`, "2022", 200},
	} {
		path := "/simulator"
		if tc.method == http.MethodPut {
			path += "/config"
		}
		req := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "owner")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s %s = %d, want %d: %s", tc.method, tc.body, w.Code, tc.status, w.Body)
			continue
		}
		if w.Code == http.StatusOK {
			var response struct{ Config struct{ Version string } }
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Config.Version != tc.version {
				t.Errorf("%s %s version=%q want %q: %v", tc.method, tc.body, response.Config.Version, tc.version, err)
			}
		}
	}
}

func TestSimulatorVersionImmediate(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "owner"
	uc := Usecase{Conf: &cfg}
	r := gin.New()
	uc.registerSimulator(r, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	t.Cleanup(uc.simulator.Close)
	for _, tc := range []struct {
		actor, body, want string
		status            int
	}{
		{"other", `{"Version":"2016"}`, "2022", 403},
		{"owner", `{"Version":"2016"}`, "2016", 200},
		{"owner", `{"Version":"2010"}`, "2016", 400},
		{"owner", `{}`, "2016", 400},
		{"owner", `{"Version":"2011"}`, "2011", 200},
		{"owner", `{"Version":"2022"}`, "2022", 200},
	} {
		req := httptest.NewRequest(http.MethodPut, "/simulator/version", strings.NewReader(tc.body))
		req.Header.Set("Authorization", tc.actor)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.status || uc.simulator.Status().Config.Version != tc.want {
			t.Errorf("%s %s: HTTP=%d version=%s, want %d/%s", tc.actor, tc.body, w.Code, uc.simulator.Status().Config.Version, tc.status, tc.want)
		}
	}
}

func TestSimulatorTransportImmediate(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "owner"
	uc := Usecase{Conf: &cfg}
	r := gin.New()
	uc.registerSimulator(r, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	t.Cleanup(uc.simulator.Close)
	for _, tc := range []struct {
		actor, body, want string
		status            int
	}{
		{"other", `{"Transport":"TCP"}`, "UDP", 403},
		{"owner", `{"Transport":"TCP"}`, "TCP", 200},
		{"owner", `{"Transport":"TLS"}`, "TCP", 400},
		{"owner", `{}`, "TCP", 400},
		{"owner", `{"Transport":"TCP"}`, "TCP", 200},
		{"owner", `{"Transport":"UDP"}`, "UDP", 200},
	} {
		req := httptest.NewRequest(http.MethodPut, "/simulator/transport", strings.NewReader(tc.body))
		req.Header.Set("Authorization", tc.actor)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.status || uc.simulator.Status().Config.Transport != tc.want {
			t.Errorf("%s %s: HTTP=%d transport=%s, want %d/%s", tc.actor, tc.body, w.Code, uc.simulator.Status().Config.Transport, tc.status, tc.want)
		}
	}
}

func TestSimulatorExternalTarget(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "owner"
	uc := Usecase{Conf: &cfg}
	r := gin.New()
	uc.registerSimulator(r, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	t.Cleanup(uc.simulator.Close)
	request := func(method, path, actor, body string, code int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", actor)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%d want %d: %s", w.Code, code, w.Body)
		}
		var m map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return m
	}
	target := `{"Device":"34010000001110000002","Local":false,"Server":"127.0.0.2:15061","Platform":"34020000002000000001","Password":"private"}`
	request("PUT", "/simulator/config", "other", target, 403)
	m := request("GET", "/simulator", "owner", "", 200)
	if m["Local"] != true {
		t.Fatalf("default not local: %+v", m)
	}
	m = request("PUT", "/simulator/config", "owner", target, 200)
	if m["Local"] != false || m["Config"].(map[string]any)["Server"] != "127.0.0.2:15061" || m["Config"].(map[string]any)["Password"] != "" {
		t.Fatalf("external config not applied or password leaked: %+v", m)
	}
	m = request("PUT", "/simulator/config", "owner", `{"Device":"34010000001110000003"}`, 200)
	if m["Local"] != false || m["Config"].(map[string]any)["Server"] != "127.0.0.2:15061" {
		t.Fatal("old client discarded explicit external target")
	}
	request("PUT", "/simulator/config", "owner", `{"Device":"34010000001110000003","Local":false,"Server":"invalid"}`, 400)
	m = request("PUT", "/simulator/config", "owner", `{"Device":"34010000001110000003","Local":true}`, 200)
	if m["Local"] != true || m["Config"].(map[string]any)["Server"] != m["DefaultServer"] {
		t.Fatal("local reset failed")
	}
}
