package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// Exercises actual admin upload/selection/start endpoints and separate listeners.
func TestSimulatorExternalRegistrationOnWire(t *testing.T) {
	tool, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	listener := func() *net.UDPConn {
		t.Helper()
		l, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	local, ext := listener(), listener()
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "owner"
	cfg.Sip.Port = local.LocalAddr().(*net.UDPAddr).Port
	uc := Usecase{Conf: &cfg}
	r := gin.New()
	uc.registerSimulator(r, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	t.Cleanup(uc.simulator.Close)
	request := func(method, path, kind string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "owner")
		req.Header.Set("Content-Type", kind)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s %d %s", path, w.Code, w.Body)
		}
		return w
	}
	j := func(method, path, body string) *httptest.ResponseRecorder {
		return request(method, path, "application/json", []byte(body))
	}
	source := filepath.Join(t.TempDir(), "source.mp4")
	if b, e := exec.CommandContext(t.Context(), tool, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=10", "-t", "1", "-c:v", "libx264", source).CombinedOutput(); e != nil {
		t.Fatalf("fixture %v %s", e, b)
	}
	b, e := os.ReadFile(source)
	if e != nil {
		t.Fatal(e)
	}
	var body bytes.Buffer
	mp := multipart.NewWriter(&body)
	part, e := mp.CreateFormFile("video", "source.mp4")
	if e != nil {
		t.Fatal(e)
	}
	_, _ = part.Write(b)
	_ = mp.Close()
	request("POST", "/simulator/video", mp.FormDataContentType(), body.Bytes())
	j("POST", "/simulator/channel", `{"Event":"ADD","ID":"34010000001320000001","Name":"Camera"}`)
	j("PUT", "/simulator/config", fmt.Sprintf(`{"Local":false,"Server":%q,"Platform":"34020000002000000001","Device":"34010000001110000002"}`, ext.LocalAddr().String()))
	j("POST", "/simulator/start", "")
	reg := func(p *net.UDPConn, platform string) {
		t.Helper()
		p.SetReadDeadline(time.Now().Add(3 * time.Second))
		b := make([]byte, 8192)
		n, a, e := p.ReadFromUDP(b)
		if e != nil {
			t.Fatal(e)
		}
		msg := string(b[:n])
		if !strings.HasPrefix(msg, "REGISTER sip:"+platform+"@") {
			t.Fatalf("wrong register: %s", msg)
		}
		h := "SIP/2.0 200 OK\r\n"
		for _, line := range strings.Split(msg, "\r\n") {
			if strings.HasPrefix(line, "Call-ID:") || strings.HasPrefix(line, "CSeq:") {
				h += line + "\r\n"
			}
		}
		_, e = p.WriteToUDP([]byte(h+"Content-Length: 0\r\n\r\n"), a)
		if e != nil {
			t.Fatal(e)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if uc.simulator.Status().Registered {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("registration not accepted")
	}
	reg(ext, "34020000002000000001")
	local.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if n, _, e := local.ReadFromUDP(make([]byte, 4096)); e == nil || n != 0 {
		t.Fatal("registered to local despite external selection")
	}
	j("POST", "/simulator/stop", "")
	j("PUT", "/simulator/config", `{"Local":true,"Device":"34010000001110000002"}`)
	j("POST", "/simulator/start", "")
	reg(local, cfg.Sip.ID)
}

func TestSimulatorPositionAPI(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "owner"
	uc := Usecase{Conf: &cfg}
	r := gin.New()
	uc.registerSimulator(r, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	t.Cleanup(uc.simulator.Close)
	req := func(actor, body string, code int) {
		t.Helper()
		q := httptest.NewRequest("PUT", "/simulator/position", strings.NewReader(body))
		q.Header.Set("Authorization", actor)
		q.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, q)
		if w.Code != code {
			t.Fatalf("status %d want %d: %s", w.Code, code, w.Body)
		}
	}
	body := `{"longitude":117.23,"latitude":31.82,"speed":0,"direction":120,"altitude":6}`
	req("other", body, 403)
	req("owner", body, 200)
	req("owner", `{"longitude":181,"latitude":31}`, 400)
	req("owner", `{}`, 400)
	if st := uc.simulator.Status(); st.Position.Longitude != 117.23 || st.Position.Latitude != 31.82 {
		t.Fatalf("invalid update mutated position: %+v", st.Position)
	}
	reopened, e := gbsim.OpenSession(filepath.Join(cfg.ConfigDir, "simulator.toml"), gbsim.Config{})
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	if st := reopened.Status(); st.Position.Longitude != 117.23 || st.Position.Direction != 120 {
		t.Fatalf("position did not persist: %+v", st.Position)
	}
}
