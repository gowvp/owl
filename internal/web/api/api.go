package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-contrib/cors"
	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/gowvp/owl/internal/core/metadata/metadataapi"
	"github.com/gowvp/owl/internal/core/sms"
	"github.com/gowvp/owl/internal/web/onvifserver"
	"github.com/gowvp/owl/internal/webui"
	"github.com/ixugo/goddd/domain/version/versionapi"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/system"
	"github.com/ixugo/goddd/pkg/web"
)

var startRuntime = time.Now()

func setupRouter(r *gin.Engine, uc *Usecase) {
	uc.GB28181API.uc = uc
	uc.SMSAPI.uc = uc
	uc.WebHookAPI.uc = uc
	// uc.MediaAPI.uc = uc // 已移除 push 模块
	const staticPrefix = "/web"

	// go stat.LoadTop(system.Getwd()) // 与 /stats 一起停用
	r.Use(
		web.Recover(),
		web.Metrics(),
		web.Logger(
			web.IgnorePrefix(staticPrefix),
			web.IgnoreMethod(http.MethodOptions),
			web.IgnorePrefix("/events/image"),
			web.IgnorePrefix("/recordings/channels"), // m3u8 播放列表
			web.IgnorePrefix("/static/recordings"),   // 录像文件
			web.IgnorePrefix("/proxy/sms"),           // 媒体代理 query 含播放 token，不写日志
		),
		web.LoggerWithBody(
			web.DefaultBodyLimit,
			web.IgnorePrefix(pushPath, "/webhook/on_publish", "/webhook/on_play", "/webhook/on_stream_changed"), // 回调体可能含预览内部密钥
			web.IgnoreBool(uc.Conf.Debug),
			web.IgnoreMethod(http.MethodOptions),
			web.IgnorePrefix("/events/image"),
			web.IgnorePrefix("/recordings/channels"),
			web.IgnorePrefix("/static/recordings"),
		),
	)

	r.Use(cors.New(cors.Config{
		AllowMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"},
		AllowHeaders: []string{
			"Accept", "Content-Length", "Content-Type", "Range", "Accept-Language",
			"Origin", "Authorization", "Referer", "User-Agent",
			"Accept-Encoding",
			"Cache-Control", "Pragma", "X-Requested-With",
			"Sec-Fetch-Mode", "Sec-Fetch-Site", "Sec-Fetch-Dest",
			"Sec-Ch-Ua", "Sec-Ch-Ua-Mobile", "Sec-Ch-Ua-Platform",
			"Dnt", "X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host",
			"X-Real-IP", "X-Request-ID", "X-Request-Start", "X-Request-Time",
		},
		// 安全审计：本平台鉴权走 Authorization 头 / 播放 token（非 Cookie），关闭跨源携带凭证；
		// 允许来源收紧为同源（Origin host 与请求 Host 一致）与本机（桌面端桥）。
		AllowCredentials: false,
		MaxAge:           12 * time.Hour,
		AllowOriginWithContextFunc: func(c *gin.Context, origin string) bool {
			u, err := url.Parse(origin)
			if err != nil || u.Host == "" {
				return false
			}
			return u.Host == c.Request.Host || u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
		},
	}))

	staticDir := uc.Conf.WebDir
	if staticDir == "" {
		staticDir = filepath.Join(system.Getwd(), "www")
	}
	admin := r.Group(staticPrefix, gzip.Gzip(gzip.DefaultCompression))
	// index.html 不缓存：前端发版后客户端立即拿到新入口（asset 带内容哈希，可长期缓存）
	admin.Use(func(c *gin.Context) {
		p := c.Request.URL.Path
		if p == staticPrefix || p == staticPrefix+"/" || strings.HasSuffix(p, "/index.html") {
			c.Header("Cache-Control", "no-cache")
		}
		c.Next()
	})
	r.GET(webui.ScriptPath, func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache")
		c.Data(200, "application/javascript; charset=utf-8", webui.SettingsJS)
	})
	serveIndex := func(c *gin.Context) {
		html, err := os.ReadFile(filepath.Join(staticDir, "index.html"))
		if err != nil {
			c.AbortWithStatus(404)
			return
		}
		c.Header("Cache-Control", "no-cache")
		c.Data(200, "text/html; charset=utf-8", webui.WithSettings(html))
	}
	admin.Use(func(c *gin.Context) {
		if c.Request.URL.Path == staticPrefix+"/" || c.Request.URL.Path == staticPrefix+"/index.html" {
			serveIndex(c)
			c.Abort()
		}
	})
	admin.Static("/", staticDir)
	r.NoRoute(func(c *gin.Context) {
		// react-router 路由指向前端资源
		if strings.HasPrefix(c.Request.URL.Path, staticPrefix) {
			serveIndex(c)
			return
		}
		c.JSON(404, gin.H{"msg": "来到了无人的荒漠"})
	})
	// 访问根路径时重定向到前端资源
	r.GET("/", func(ctx *gin.Context) {
		ctx.Redirect(http.StatusPermanentRedirect, staticPrefix+"/"+"index.html")
	})
	// gin Static 对 /web（无尾斜杠）不会自动重定向，显式 301 到 /web/，
	// 与 ZLM 的 public base URL 行为一致，避免相对路径资源解析错乱
	r.GET(staticPrefix, func(ctx *gin.Context) {
		ctx.Redirect(http.StatusPermanentRedirect, staticPrefix+"/")
	})

	auth := uc.UserAPI.requireInitialized(AuthMiddleware(uc.Conf.Server.HTTP.JwtSecret, uc.Conf.Server.HTTP.APISecret, uc.Conf.Server.HTTP.AuthURL, uc.Conf.Server.Username))
	if err := setAPITokenDB(uc.DB); err != nil {
		slog.Error("API Token 初始化失败，旧客户端可能无法鉴权", "err", err)
	}
	// 令牌管理只允许已登录管理员会话（JWT 登录 / APISecret），集成令牌不可自管理
	adminSession := func(c *gin.Context) {
		if c.GetString("auth_type") == "api_token" {
			web.Fail(c, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg("令牌管理仅限管理员登录会话"))
			c.Abort()
			return
		}
		c.Next()
	}
	atGroup := r.Group("/api_tokens", auth, adminSession)
	atGroup.GET("", web.WrapH(uc.listAPITokens))
	atGroup.POST("", web.WrapH(uc.createAPIToken))
	atGroup.POST("/:id/revoke", web.WrapH(uc.revokeAPIToken))
	atGroup.DELETE("/:id", web.WrapH(uc.deleteAPIToken))
	onvifserver.Register(r, uc.GB28181API.ipc, uc.SMSAPI.smsCore, uc.Conf)
	r.Any("/health", web.WrapH(uc.getHealth))
	// r.GET("/app/metrics/api", web.WrapH(uc.getMetricsAPI))
	uc.registerUpgrade(r, auth)

	versionapi.Register(r, uc.Version, auth)
	// statapi.Register(r)
	registerZLMWebhookAPI(r, uc.WebHookAPI)
	registerGB28181(r, uc.GB28181API, auth)
	uc.ConfigAPI.uc = uc
	registerConfig(r, uc.ConfigAPI, auth)
	registerSms(r, uc.SMSAPI, auth)
	userAPI := uc.UserAPI
	userAPI.mediaPorts = func() (int, int, bool) {
		node, err := uc.SMSAPI.smsCore.GetDefaultMediaServer()
		if err != nil || !node.Status {
			return 0, 0, false
		}
		return node.Ports.RTSP, node.Ports.RTMP, true
	}
	RegisterUser(r, userAPI, auth)

	registerWS(r, uc.Conf.Server.HTTP.JwtSecret)
	registerDevicePush(r, uc.Conf, auth)

	// 反向代理流媒体数据
	r.Any("/proxy/sms/*path", uc.proxySMS)

	// 注册 AI 分析服务回调接口，/ai/events 是 /webhook/events 的别名
	registerAIWebhookAPI(r, uc.AIWebhookAPI, uc.WebHookAPI)
	// 启动 AI 任务同步协程，每 5 分钟检测一次数据库与内存状态差异
	uc.AIWebhookAPI.StartAISyncLoop(context.Background(), uc.SMSAPI.smsCore)
	RegisterEvent(r, uc.EventAPI, auth)
	RegisterGBAlarm(r, uc.GBAlarmAPI, auth)
	RegisterRecording(r, uc.RecordingAPI, auth)
	metadataapi.RegisterMetadata(r, uc.MetadataAPI.WithInitializationStatus(uc.Conf.NeedsInit), auth)
}

type playOutput struct {
	App    string               `json:"app"`
	Stream string               `json:"stream"`
	Items  []sms.StreamLiveAddr `json:"items"`
}

func (uc *Usecase) proxySMS(c *gin.Context) {
	defer func() {
		_ = recover()
	}()

	path := c.Param("path")

	// P0 白名单：禁止通过本反代访问 ZLM 管理 API（/index/api/*），仅放行 WebRTC 拉流
	// 为什么: ZLM 的 HTTP 端口同时承载拉流路径和管理 API，合法观众持 playToken 可构造
	// /proxy/sms/index/api/close_streams?app=X&stream=Y&token=T 越权调用管理接口
	if err := checkProxyPathAllowed(c, path); err != nil {
		web.AbortWithStatusJSON(c, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg(err.Error()))
		return
	}

	// 播放流鉴权：校验 token 中的 app+stream 与请求路径的包含关系
	if err := uc.verifyPlayToken(c, path); err != nil {
		web.AbortWithStatusJSON(c, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg(err.Error()))
		return
	}

	// 转码只改变 ZLM 供给的流，播放权限仍按上面的原通道 token 校验。
	previewStream, previewKey, err := uc.preparePreview(c, path)
	if err != nil {
		web.AbortWithStatusJSON(c, reason.ErrServer.WithHTTPStatus(http.StatusBadGateway).WithMsg(err.Error()))
		return
	}

	rc := http.NewResponseController(c.Writer)
	exp := time.Now().AddDate(99, 0, 0)
	_ = rc.SetReadDeadline(exp)
	_ = rc.SetWriteDeadline(exp)

	media := uc.Conf.MediaSnapshot()
	addr, err := url.JoinPath(fmt.Sprintf("http://%s:%d", media.IP, media.HTTPPort), path)
	if err != nil {
		web.Fail(c, err)
		return
	}
	fullAddr, _ := url.Parse(addr)
	c.Request.URL.Path = ""
	proxy := httputil.NewSingleHostReverseProxy(fullAddr)

	proxy.Director = func(req *http.Request) {
		req.URL.Scheme = "http"
		req.URL.Host = fmt.Sprintf("%s:%d", media.IP, media.HTTPPort)
		req.URL.Path = path
		if previewStream != "" {
			query := req.URL.Query()
			query.Set("app", previewApp)
			query.Set("stream", previewStream)
			query.Set(previewKeyParam, previewKey)
			req.URL.RawQuery = query.Encode()
		}
	}
	proxy.ModifyResponse = func(r *http.Response) error {
		// 清理 ZLM 自带 CORS 头，统一由本代理输出干净 CORS：
		// token-URL 端点无 cookie 鉴权 → 反射请求 Origin、ACAC=false，避免重复/矛盾头
		r.Header.Del("Access-Control-Allow-Credentials")
		r.Header.Del("Access-Control-Allow-Origin")
		r.Header.Del("Access-Control-Allow-Headers")
		r.Header.Del("Access-Control-Allow-Methods")
		if origin := c.GetHeader("Origin"); origin != "" {
			r.Header.Set("Access-Control-Allow-Origin", origin)
			r.Header.Add("Vary", "Origin")
		}
		if r.StatusCode >= 300 && r.StatusCode < 400 {
			if l := r.Header.Get("Location"); l != "" {
				if !strings.HasPrefix(l, "http") {
					r.Header.Set("Location", "/proxy/sms/"+strings.TrimPrefix(l, "/"))
				}
			}
		}
		// P2：m3u8 响应重写，给切片 URL 拼上 token，使切片请求也受 playToken 约束
		// 为什么: 原实现豁免 .mp4/.m4s/.ts 后缀，导致 HLS 切片无鉴权永久可拉，token 过期机制失效
		if isM3U8Response(r) {
			return rewriteM3U8WithToken(r, c.Query("token"), c.GetHeader("Host"))
		}
		return nil
	}
	proxy.ServeHTTP(c.Writer, c.Request)
}

// verifyPlayToken 校验播放 token：解析 JWT，确认 token 中的 app+stream 被请求路径包含
// HLS 切片 URL 已在 m3u8 重写阶段拼上 token，故所有请求均需携带 token
func (uc *Usecase) verifyPlayToken(c *gin.Context, path string) error {
	tokenStr := c.Query("token")
	if tokenStr == "" {
		return fmt.Errorf("缺少播放鉴权 token")
	}

	secret := uc.Conf.Server.HTTP.JwtSecret + "_play"
	claims, err := web.ParseToken(tokenStr, secret)
	if err != nil {
		// 区分过期与其他无效，便于客户端提示用户重新获取播放地址
		if errors.Is(err, jwt.ErrTokenExpired) {
			return fmt.Errorf("播放 token 已过期")
		}
		return fmt.Errorf("无效的播放 token")
	}

	app, _ := claims.Data["app"].(string)
	stream, _ := claims.Data["stream"].(string)
	if stream == "" {
		return fmt.Errorf("播放 token 缺少 stream 信息")
	}

	// webrtc 的 path 是 /index/api/webrtc，stream 在 query 中，精确比对
	if path == "/index/api/webrtc" {
		if c.Query("stream") == stream && c.Query("app") == app {
			return nil
		}
		return fmt.Errorf("播放 token 与请求流不匹配")
	}

	// 精确匹配：按 path 段拆分，stream 独立成段或作为文件名前缀（FLV），app 若存在须精确等于首段
	// 为什么: strings.Contains 匹配过宽，stream=live 时 /other/live2 也通过，可跨 app 越权
	if matchStreamPath(path, app, stream) {
		return nil
	}

	return fmt.Errorf("播放 token 与请求流不匹配")
}

// matchStreamPath 精确校验 path 中的 app/stream 与 token claims 一致
// 兼容两种 driver 路径结构：
//
//	ZLM:    /{app}/{stream}.live.flv、/{app}/{stream}/hls.fmp4.m3u8、/{app}/{stream}/{date}/{seg}.mp4
//	Lalmax: /{stream}.flv、/{stream}/hls.fmp4.m3u8、/{stream}/{seg}.m4s
func matchStreamPath(path, app, stream string) bool {
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) == 0 {
		return false
	}

	// 若 token 指定 app，首段必须精确等于 app（ZLM 结构）；否则首段即 stream 相关（Lalmax 结构）
	streamSegIdx := 0
	if app != "" {
		if segments[0] != app {
			return false
		}
		streamSegIdx = 1
	}
	if streamSegIdx >= len(segments) {
		return false
	}

	streamSeg := segments[streamSegIdx]
	// stream 独立成段（HLS m3u8 及切片路径），或作为文件名前缀带后缀（FLV：{stream}.live.flv、{stream}.flv）
	return streamSeg == stream || strings.HasPrefix(streamSeg, stream+".")
}

// checkProxyPathAllowed 白名单：只放行明确的播放路径，其余一律拒绝
// 覆盖 ZLM 与 Lalmax 两种 driver 的播放 URL 规则：
//   - FLV: /{app}/{stream}.live.flv 或 /{stream}.flv
//   - HLS: /{app}/{stream}/hls.fmp4.m3u8 或 /{stream}/hls.fmp4.m3u8，及切片 *.mp4/*.m4s/*.ts
//   - WebRTC: /index/api/webrtc?type=play
//
// 为什么: 原黑名单只禁 /index/api/*，ZLM 自带录像下载 /record/* 及未来新增路径均被放行
func checkProxyPathAllowed(c *gin.Context, path string) error {
	// ZLM 自带录像下载路径，虽以 .mp4 结尾但非播放路径，明确拒绝
	if strings.HasPrefix(path, "/record/") {
		return fmt.Errorf("禁止访问录像下载路径")
	}
	// WebRTC 拉流信令特例
	if path == "/index/api/webrtc" && c.Query("type") == "play" {
		return nil
	}
	// 播放及切片路径按后缀放行
	for _, suffix := range []string{".flv", ".ts", ".m3u8", ".mp4", ".m4s"} {
		if strings.HasSuffix(path, suffix) {
			return nil
		}
	}
	return fmt.Errorf("路径不在播放白名单内")
}

// isM3U8Response 判断响应是否为 m3u8 播放列表
func isM3U8Response(r *http.Response) bool {
	ct := r.Header.Get("Content-Type")
	return strings.Contains(ct, "application/vnd.apple.mpegurl") ||
		strings.Contains(ct, "application/x-mpegurl") ||
		strings.HasSuffix(r.Request.URL.Path, ".m3u8")
}

// rewriteM3U8WithToken 改写 m3u8 body，给每个切片 URL 拼上 token
// m3u8 中以 # 开头的是标签行，其余为切片相对路径；播放器基于 m3u8 URL 解析相对路径时会丢弃原 query，
// 故必须把 token 写进每行切片 URL，否则切片请求无法通过 verifyPlayToken
func rewriteM3U8WithToken(r *http.Response, token string, requestHost string) error {
	if token == "" {
		return nil
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	r.Body.Close()

	lines := strings.Split(string(body), "\n")
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			// 指令行仅处理携带 URI 属性的（#EXT-X-MAP:URI="init.mp4"、#EXT-X-KEY:URI=…、
			// 嵌套播放列表等）：fMP4 的 init 段走 EXT-X-MAP 引用，不拼 token 则相对解析
			// 丢失 query，init.mp4 被鉴权拒绝（403），播放器报禁止标志黑屏。
			if !strings.Contains(trimmed, "URI=\"") {
				continue
			}
			lines[i] = rewriteM3U8URIDirective(trimmed, token, requestHost)
			continue
		}
		// 切片行：URL 解析后仅改写本平台资源（相对/本平台同源），保留原有参数与片段
		lines[i] = rewriteM3U8URI(trimmed, token, requestHost)
	}
	newBody := strings.Join(lines, "\n")

	r.Body = io.NopCloser(strings.NewReader(newBody))
	r.ContentLength = int64(len(newBody))
	r.Header.Set("Content-Length", strconv.Itoa(len(newBody)))
	return nil
}

// rewriteM3U8URI 给单个 m3u8 URI 追加 token（URL 解析方式）：
//   - 相对路径（本平台切片/init 段）→ 解析为 path，追加 token 查询参数，保留原有参数与 #片段；
//   - 绝对地址 → 仅本平台同源（scheme 与 host 匹配请求/未给基准时按相对解析）才改写；
//     外部地址（其他域名/协议）原样返回，不为外部资源附加本平台凭证；
//   - 已含 token 参数不重复追加。
func rewriteM3U8URI(uri string, token string, requestHost string) string {
	if token == "" || uri == "" {
		return uri
	}
	u, err := url.Parse(uri)
	if err != nil {
		return uri
	}
	// 带主机名的地址（含协议相对 //host/…）：仅本平台同源（Host 与当前请求 Host 一致）
	// 才改写；外部域名原样返回，不为外部资源附加本平台凭证。
	if u.Host != "" {
		if requestHost == "" || !strings.EqualFold(u.Host, requestHost) {
			return uri
		}
	}
	q := u.Query()
	if q.Get("token") != "" {
		return uri // 已含 token，不重复追加
	}
	q.Set("token", token)
	u.RawQuery = q.Encode()
	return u.String()
}

// rewriteM3U8URIDirective 给指令行中 URI="..." 的值追加 token（URL 解析方式，
// 保持引号结构不变；保留 URI 原有参数、片段与重复鉴权参数判断）。
func rewriteM3U8URIDirective(line string, token string, requestHost string) string {
	idx := strings.Index(line, "URI=\"")
	if idx < 0 {
		return line
	}
	start := idx + len("URI=\"")
	end := strings.Index(line[start:], "\"")
	if end < 0 {
		return line
	}
	uri := line[start : start+end]
	newURI := rewriteM3U8URI(uri, token, requestHost)
	if newURI == uri {
		return line
	}
	return line[:start] + newURI + line[start+end:]
}

// compareVersion 比较两个版本号
// 返回值: -1 表示 v1 < v2, 0 表示相等, 1 表示 v1 > v2
func compareVersion(v1, v2 string) int {
	v1 = strings.TrimPrefix(v1, "v")
	v2 = strings.TrimPrefix(v2, "v")

	parts1 := strings.Split(v1, ".")
	parts2 := strings.Split(v2, ".")

	maxLen := max(len(parts2), len(parts1))

	for i := 0; i < maxLen; i++ {
		var n1, n2 int
		if i < len(parts1) {
			fmt.Sscanf(parts1[i], "%d", &n1)
		}
		if i < len(parts2) {
			fmt.Sscanf(parts2[i], "%d", &n2)
		}
		if n1 < n2 {
			return -1
		}
		if n1 > n2 {
			return 1
		}
	}
	return 0
}
