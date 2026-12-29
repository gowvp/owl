package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/gbsim"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/web"
)

func (uc *Usecase) registerSimulator(r *gin.Engine, auth gin.HandlerFunc) {
	cfg := uc.Conf
	defaultConfig := func() gbsim.Config {
		sip := cfg.Snapshot().Sip
		defaults := gbsim.Config{
			Server:   fmt.Sprintf("127.0.0.1:%d", sip.Port),
			Platform: sip.ID,
			Device:   "34010000001110000001",
		}
		if len(sip.ID) == 20 {
			defaults.Device = sip.ID[:10] + "1110000001"
			if defaults.Device == defaults.Platform {
				defaults.Device = sip.ID[:10] + "1110000002"
			}
		}
		return defaults
	}
	sim, loadErr := gbsim.OpenSession(filepath.Join(cfg.ConfigDir, "simulator.toml"), defaultConfig())
	if loadErr != nil {
		slog.Error("加载模拟器配置失败", "err", loadErr)
	}
	uc.simulator = sim
	group := r.Group("/simulator", auth)
	group.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		username, _ := cfg.Credentials()
		if username == "" || c.GetHeader("Authorization") == "" || c.GetString("username") != username {
			web.AbortWithStatusJSON(c, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg("仅管理员可使用国标模拟器"))
			return
		}
		if loadErr != nil {
			web.AbortWithStatusJSON(c, reason.ErrServer.WithHTTPStatus(http.StatusServiceUnavailable).WithMsg("无法读取 simulator.toml，请检查配置文件"))
		}
	})
	type simulatorResponse struct {
		gbsim.SessionState
		HasPassword     bool
		DefaultServer   string
		DefaultPlatform string
	}
	snapshot := func() simulatorResponse {
		state := sim.Status()
		defaults := defaultConfig()
		if state.Local {
			state.Config.Server = defaults.Server
			state.Config.Platform = defaults.Platform
		}
		hasPassword := state.Config.Password != ""
		state.Config.Password = ""
		return simulatorResponse{state, hasPassword, defaults.Server, defaults.Platform}
	}
	respond := func(c *gin.Context, err error) {
		if err != nil {
			web.Fail(c, reason.ErrBadRequest.WithHTTPStatus(http.StatusBadRequest).WithMsg(err.Error()))
			return
		}
		c.JSON(http.StatusOK, snapshot())
	}
	tool := func() string {
		if cfg.SimulatorFFmpeg != "" {
			return cfg.SimulatorFFmpeg
		}
		if bin := cfg.MediaSnapshot().PreviewFFmpeg; bin != "" {
			return bin
		}
		if bin, err := exec.LookPath("ffmpeg"); err == nil {
			return bin
		}
		if runtime.GOOS == "darwin" {
			for _, path := range []string{"/opt/homebrew/bin/ffmpeg", "/usr/local/bin/ffmpeg"} {
				if bin, err := exec.LookPath(path); err == nil {
					return bin
				}
			}
		}
		return "ffmpeg"
	}
	group.GET("", func(c *gin.Context) { respond(c, nil) })
	group.PUT("/config", func(c *gin.Context) {
		var in struct {
			Device    string
			Server    string
			Platform  string
			Local     *bool
			Password  *string
			Version   string
			Transport string
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		next := gbsim.Config{Device: in.Device, Server: in.Server, Platform: in.Platform, Transport: in.Transport, Version: in.Version}
		respond(c, sim.SaveEmbeddedConfig(next, in.Password, in.Local, defaultConfig()))
	})
	group.PUT("/version", func(c *gin.Context) {
		var in struct {
			Version string
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		respond(c, sim.SetVersion(in.Version))
	})
	group.PUT("/transport", func(c *gin.Context) {
		var in struct{ Transport string }
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		respond(c, sim.SetTransport(in.Transport))
	})
	group.PUT("/position", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
	}, web.WrapH(func(c *gin.Context, in *struct {
		Longitude *float64 `json:"longitude"`
		Latitude  *float64 `json:"latitude"`
		Speed     float64  `json:"speed"`
		Direction float64  `json:"direction"`
		Altitude  float64  `json:"altitude"`
	}) (simulatorResponse, error) {
		if in.Longitude == nil || in.Latitude == nil {
			return simulatorResponse{}, reason.ErrBadRequest.WithMsg("请填写经纬度")
		}
		if err := sim.SetPosition(gbsim.PositionState{Longitude: *in.Longitude, Latitude: *in.Latitude, Speed: in.Speed, Direction: in.Direction, Altitude: in.Altitude}); err != nil {
			return simulatorResponse{}, reason.ErrBadRequest.WithMsg(err.Error())
		}
		return snapshot(), nil
	}))
	group.POST("/start", func(c *gin.Context) {
		defaults := defaultConfig()
		respond(c, sim.StartLocal(tool(), defaults.Server, defaults.Platform))
	})
	group.POST("/stop", func(c *gin.Context) { sim.Stop(); respond(c, nil) })
	group.POST("/channel", func(c *gin.Context) {
		var in struct{ Event, ID, Name string }
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		respond(c, sim.Change(in.Event, in.ID, in.Name))
	})
	group.POST("/video", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 257<<20)
		reader, err := c.Request.MultipartReader()
		if err != nil {
			respond(c, err)
			return
		}
		part, err := reader.NextPart()
		if err != nil {
			respond(c, err)
			return
		}
		if part.FormName() != "video" || part.FileName() == "" {
			respond(c, fmt.Errorf("请选择 MP4 视频"))
			return
		}
		respond(c, sim.Upload(tool(), part.FileName(), part))
	})
}
