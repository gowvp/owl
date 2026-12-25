package api

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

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
	respond := func(c *gin.Context, err error) {
		if err != nil {
			web.Fail(c, reason.ErrBadRequest.WithHTTPStatus(http.StatusBadRequest).WithMsg(err.Error()))
			return
		}
		state := sim.Status()
		defaults := defaultConfig()
		// Embedded mode only registers to this Owl instance, never arbitrary hosts.
		state.Config.Server = defaults.Server
		state.Config.Platform = defaults.Platform
		hasPassword := state.Config.Password != ""
		state.Config.Password = ""
		c.JSON(http.StatusOK, struct {
			gbsim.SessionState
			HasPassword bool
		}{state, hasPassword})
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
			Device   string
			Password *string
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		next := defaultConfig()
		next.Device = in.Device
		respond(c, sim.SaveConfig(next, in.Password))
	})
	group.POST("/start", func(c *gin.Context) {
		defaults := defaultConfig()
		respond(c, sim.StartLocal(tool(), defaults.Server, defaults.Platform))
	})
	group.POST("/stop", func(c *gin.Context) { sim.Stop(); respond(c, nil) })
	group.POST("/channel", func(c *gin.Context) {
		var in struct{ Event, ID, Name, SourceID string }
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		respond(c, sim.ChangeSource(in.Event, in.ID, in.Name, in.SourceID))
	})
	group.POST("/live", func(c *gin.Context) {
		var in struct {
			URL, Name string
			Transcode bool
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		respond(c, sim.AddLive(tool(), in.URL, in.Name, in.Transcode))
	})
	group.POST("/source/transcode", func(c *gin.Context) {
		var in struct {
			ID        string
			Transcode bool
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		respond(c, sim.SetSourceTranscode(tool(), in.ID, in.Transcode))
	})
	group.POST("/video", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, int64(2)<<30)
		reader, err := c.Request.MultipartReader()
		if err != nil {
			respond(c, err)
			return
		}
		transcode, _ := strconv.ParseBool(c.Query("transcode"))
		added := 0
		for {
			part, err := reader.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				respond(c, err)
				return
			}
			if part.FormName() == "Transcode" && part.FileName() == "" {
				var raw [16]byte
				n, _ := io.ReadFull(part, raw[:])
				if v, parseErr := strconv.ParseBool(strings.TrimSpace(string(raw[:n]))); parseErr == nil {
					transcode = v
				}
				part.Close()
				continue
			}
			if part.FormName() != "video" || part.FileName() == "" {
				part.Close()
				continue
			}
			uploadErr := sim.Upload(tool(), part.FileName(), part, transcode)
			part.Close()
			if uploadErr != nil {
				respond(c, uploadErr)
				return
			}
			added++
		}
		if added == 0 {
			respond(c, fmt.Errorf("请选择 MP4 视频"))
			return
		}
		respond(c, nil)
	})
	group.POST("/source/reprobe", func(c *gin.Context) {
		var in struct{ ID string }
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		respond(c, sim.Reprobe(tool(), in.ID))
	})
	group.POST("/source/delete", func(c *gin.Context) {
		var in struct{ ID string }
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
		if err := c.ShouldBindJSON(&in); err != nil {
			respond(c, err)
			return
		}
		respond(c, sim.DeleteSource(in.ID))
	})
}
