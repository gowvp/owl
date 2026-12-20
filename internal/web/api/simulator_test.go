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
