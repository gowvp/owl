package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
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

func TestSimulatorMediaLibraryAPI(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.ConfigDir = t.TempDir()
	cfg.Server.Username = "owner"
	cfg.SimulatorFFmpeg = "nonexistent-sim-ffmpeg"
	uc := Usecase{Conf: &cfg}
	r := gin.New()
	uc.registerSimulator(r, func(c *gin.Context) { c.Set("username", c.GetHeader("Authorization")) })
	defer uc.simulator.Close()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, name := range []string{"first.mp4", "second.mp4"} {
		part, err := writer.CreateFormFile("video", name)
		if err != nil {
			t.Fatal(err)
		}
		part.Write([]byte("invalid video " + name))
	}
	writer.Close()
	req := httptest.NewRequest("POST", "/simulator/video?transcode=1", &body)
	req.Header.Set("Authorization", "owner")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var state struct {
		gbsim.SessionState
		HasPassword bool
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil {
		t.Fatalf("upload failed: %d %s", w.Code, w.Body)
	}
	if len(state.Sources) != 2 || state.Sources[0].Name != "first.mp4" || state.Sources[1].Name != "second.mp4" ||
		state.Sources[0].Available || state.Sources[0].Error == "" || !state.Sources[0].Transcode {
		t.Fatalf("unexpected uploaded sources: %+v", state.Sources)
	}
	channelBody := `{"Event":"ADD","ID":"34010000001320000001","Name":"API channel","SourceID":"` + state.Sources[1].ID + `"}`
	req = httptest.NewRequest("POST", "/simulator/channel", strings.NewReader(channelBody))
	req.Header.Set("Authorization", "owner")
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil || len(state.Channels) != 1 ||
		state.Channels[0].SourceID != state.Sources[1].ID {
		t.Fatalf("channel source binding failed: %d %s", w.Code, w.Body)
	}
	for _, payload := range []string{`{"URL":"http://127.0.0.1/live"}`, `{"URL":"udp://239.0.0.1"}`, `{"URL":"http://127.0.0.1/live","Transcode":true}`} {
		req = httptest.NewRequest("POST", "/simulator/live", strings.NewReader(payload))
		req.Header.Set("Authorization", "owner")
		req.Header.Set("Content-Type", "application/json")
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid live URL accepted: %d %s", w.Code, w.Body)
		}
	}
	modeBody := `{"ID":"` + state.Sources[0].ID + `","Transcode":false}`
	req = httptest.NewRequest("POST", "/simulator/source/transcode", strings.NewReader(modeBody))
	req.Header.Set("Authorization", "owner")
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &state) != nil || state.Sources[0].Transcode || state.Sources[0].Available {
		t.Fatalf("file source transcode should be accepted and keep unavailable: %d %s", w.Code, w.Body)
	}
}
