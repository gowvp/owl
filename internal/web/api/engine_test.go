package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/gowvp/owl/internal/core/sms/stores/smsdb"
	"github.com/ixugo/goddd/pkg/reason"
	"gorm.io/gorm"
)

type engineDriver struct {
	sms.Driver
	ready    atomic.Bool
	attempts atomic.Int32
	hook     atomic.Pointer[string]
	other    atomic.Int32
}

// Connect 允许测试控制外部服务就绪时间，无需访问真实地址。
func (d *engineDriver) Connect(_ context.Context, node *sms.MediaServer) error {
	if node.ID != sms.DefaultMediaServerID {
		d.other.Add(1)
	}
	d.attempts.Add(1)
	if !d.ready.Load() {
		return errors.New("offline")
	}
	node.Status = true
	node.Ports.RTMP = 1935
	return nil
}

func (d *engineDriver) ProbeRemote(ctx context.Context, node *sms.MediaServer) error {
	return d.Connect(ctx, node)
}

// Setup 记录实际传递给引擎的回调，用于核对回环地址。
func (d *engineDriver) Setup(_ context.Context, _ *sms.MediaServer, hook string) error {
	d.hook.Store(&hook)
	return nil
}

// TestEngineAPI 通过真实路由、临时 SQLite 和配置文件验证切换与回滚的完整顺序。
func TestEngineAPI(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.Server.Username = "admin"
	cfg.Server.Password = "fixture"
	cfg.ConfigDir = t.TempDir()
	cfg.ConfigPath = filepath.Join(cfg.ConfigDir, "config.toml")
	cfg.Media.IP = "remote.invalid"
	cfg.Media.WebHookIP = "owl.invalid"
	cfg.Media.Secret = "original"
	cfg.Media.Engine = "go-zlm"
	db, err := gorm.Open(sqlite.Open(filepath.Join(cfg.ConfigDir, "test.db")))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&sms.MediaServer{}); err != nil {
		t.Fatal(err)
	}
	var owned, starts int
	var driver engineDriver
	driver.ready.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := sms.EngineHost{Context: ctx,
		Launch: func(_ context.Context, mode sms.EngineMode, n *sms.NodeManager, _ *sms.MediaServer) (func() error, error) {
			if owned != 0 {
				t.Fatal("duplicate owner")
			}
			n.RegisterDriver(sms.ProtocolZLMediaKit, &driver)
			owned++
			starts++
			return func() error { owned--; return nil }, nil
		}}
	core, closeCore, err := NewSMSCore(db, &cfg, host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		closeCore()
		if owned != 0 {
			t.Error("leaked owner")
		}
	}()
	router := gin.New()
	api := NewSmsAPI(core)
	api.uc = &Usecase{Conf: &cfg}
	registerSms(router, api, NewUserAPI(&cfg).requireInitialized(AuthMiddleware(cfg.Server.HTTP.JwtSecret, cfg.Server.HTTP.APISecret, "", "admin")))
	call := func(method, path, body string, auth bool, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if method == "PUT" && strings.Contains(body, "go-zlm") {
			disconnected, disconnect := context.WithCancel(req.Context())
			disconnect()
			req = req.WithContext(disconnected)
		}
		req.Header.Set("Content-Type", "application/json")
		if auth {
			req.Header.Set("Authorization", "Bearer "+cfg.Server.HTTP.APISecret)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		if want >= 400 && (!strings.Contains(w.Body.String(), "reason") || !strings.Contains(w.Body.String(), "msg")) {
			t.Fatal(w.Body.String())
		}
		return w.Body.String()
	}
	const path = "/media_engine"
	call("GET", path, "", false, 401)
	call("GET", "/media_servers/receive-addresses", "", false, 401)
	call("PUT", "/media_servers/local", `{"sdp_ip":"127.0.0.1"}`, true, 400)
	call("PUT", path, `{"mode":"remote-zlm","confirm":true}`, false, 401)
	for _, body := range []string{`{}`, `{"mode":"remote-zlm"}`, `{"mode":"bad","confirm":true}`, `{"mode":"native-zlm","confirm":false}`} {
		call("PUT", path, body, true, 400)
	}
	if h := driver.hook.Load(); h == nil || !strings.HasPrefix(*h, "http://127.0.0.1:15123/webhook?owl_secret=") {
		t.Fatal("wrong callback")
	}
	out := call("GET", path, "", true, 200)
	var status sms.EngineStatus
	if json.Unmarshal([]byte(out), &status) != nil || status.Active != sms.EngineGoZLM || !status.Online || strings.Contains(out, "original") {
		t.Fatal(out)
	}
	call("PUT", "/media_servers/local", `{"ip":"remote.invalid","hook_ip":"owl.invalid","sdp_ip":"receive.example.org","secret":"original","type":"zlm","engine":"lal","is_default":true}`, true, 200)
	list := call("GET", "/media_servers", "", true, 200)
	if !strings.Contains(list, "remote.invalid") || core.PlaybackMedia(cfg.MediaSnapshot()).IP != "127.0.0.1" {
		t.Fatal("settings and playback address mixed")
	}
	if starts != 1 || core.EngineStatus().Active != sms.EngineGoZLM {
		t.Fatal("settings switched runtime")
	}
	before, err := os.ReadFile(cfg.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	out = call("PUT", path, `{"mode":"native-zlm","confirm":true}`, true, 400)
	after, err := os.ReadFile(cfg.ConfigPath)
	if err != nil || string(before) != string(after) || owned != 1 || starts != 1 || !core.EngineStatus().Online {
		t.Fatal("rollback", out, err)
	}
	call("PUT", path, `{"mode":"remote-zlm","confirm":true}`, true, 200)
	if owned != 0 {
		t.Fatal("local runtime retained")
	}
	var saved conf.Bootstrap
	if err := conf.SetupConfig(&saved, cfg.ConfigPath); err != nil || saved.Media.Engine != "remote-zlm" || saved.Media.IP != "remote.invalid" || saved.Media.Secret != "original" {
		t.Fatal("persistence", err)
	}
	call("PUT", path, `{"mode":"go-zlm","confirm":true}`, true, 200)
	cancel()
	call("PUT", path, `{"mode":"remote-zlm","confirm":true}`, true, 500)
}

// TestEngineLateRemote 验证旧配置优先，首次失败后继续重试，成功才发布在线状态。
func TestEngineLateRemote(t *testing.T) {
	cfg := conf.DefaultConfig()
	cfg.Media.IP = "zlm"
	cfg.ConfigPath = filepath.Join(t.TempDir(), "config.toml")
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&sms.MediaServer{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&sms.MediaServer{ID: "secondary", IP: "unused.invalid", Type: sms.ProtocolZLMediaKit}).Error; err != nil {
		t.Fatal(err)
	}
	core := sms.NewCore(smsdb.NewDB(db))
	defer core.Close()
	var d engineDriver
	core.RegisterDriver(sms.ProtocolZLMediaKit, &d)
	if err := core.Run(&cfg); err != nil {
		t.Fatal(err)
	}
	core.StartEngine(sms.EngineHost{Context: t.Context()})
	deadline := time.Now().Add(4 * time.Second)
	for d.attempts.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if s := core.EngineStatus(); s.Online || s.Active != sms.EngineRemoteZLM || s.Preferred != "auto" {
		t.Fatal(s)
	}
	d.ready.Store(true)
	for !core.EngineStatus().Online && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if d.attempts.Load() < 2 || d.hook.Load() == nil || !core.EngineStatus().Online {
		t.Fatal("no retry")
	}
	if d.other.Load() != 0 || core.IsOnline("secondary") {
		t.Fatal("connected to a second saved node")
	}
	if _, err := core.GetMediaServer(t.Context(), "secondary"); !errors.Is(err, reason.ErrNotFound) {
		t.Fatalf("secondary lookup should be rejected: %v", err)
	}
	if _, err := core.UpdateMediaServer(t.Context(), &sms.EditMediaServerInput{}, "secondary"); !errors.Is(err, reason.ErrNotFound) {
		t.Fatalf("secondary update should be rejected: %v", err)
	}
	var old sms.MediaServer
	if err := db.Where("id = ?", "secondary").Take(&old).Error; err != nil || old.IP != "unused.invalid" {
		t.Fatalf("saved secondary row was modified: %+v, %v", old, err)
	}
	if _, err := core.SwitchEngine(sms.EngineRemoteZLM, true); err != nil || cfg.MediaSnapshot().Engine != "remote-zlm" {
		t.Fatal("same-mode persistence", err)
	}
}
