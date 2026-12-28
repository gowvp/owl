package api

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/conf"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/ixugo/goddd/pkg/web"
	"golang.org/x/time/rate"
)

type UserAPI struct {
	conf       *conf.Bootstrap
	secret     *Secret
	guard      *loginGuard
	mediaPorts func() (rtsp, rtmp int, known bool)
}

type Secret struct {
	privateKey *rsa.PrivateKey
	publicKey  *rsa.PublicKey
	expiredAt  time.Time
	m          sync.RWMutex
}

// TODO: 有概率存在过期导致登录解密识别
func (s *Secret) GetOrCreatePublicKey() (*rsa.PublicKey, error) {
	s.m.RLock()
	if s.publicKey != nil && time.Now().Before(s.expiredAt) {
		s.m.RUnlock()
		return s.publicKey, nil
	}
	s.m.RUnlock()

	s.m.Lock()
	defer s.m.Unlock()

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	s.privateKey = privateKey
	s.publicKey = &privateKey.PublicKey
	s.expiredAt = time.Now().Add(1 * time.Hour)
	return s.publicKey, nil
}

func (s *Secret) MarshalPKIXPublicKey(key *rsa.PublicKey) []byte {
	publicKeyBytes, _ := x509.MarshalPKIXPublicKey(key)
	return pem.EncodeToMemory(&pem.Block{
		Type:  "PUBLIC KEY",
		Bytes: publicKeyBytes,
	})
}

func (s *Secret) Decrypt(ciphertext string) ([]byte, error) {
	s.m.RLock()
	pri := s.privateKey
	s.m.RUnlock()
	if pri == nil {
		return nil, fmt.Errorf("请刷新页面后重试")
	}
	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return nil, err
	}
	plaintext, err := rsa.DecryptOAEP(sha256.New(), rand.Reader, pri, data, nil)
	if err != nil {
		return nil, err
	}
	return plaintext, nil
}

// NewUserAPI 创建独立的登录防护状态，值复制时仍共享同一账号的失败记录。
func NewUserAPI(conf *conf.Bootstrap) UserAPI {
	return UserAPI{
		conf:   conf,
		secret: &Secret{},
		guard:  &loginGuard{now: time.Now},
	}
}

// RegisterUser 在登录绑定前检查账号锁定，并限制公开密钥接口的请求数量。
func RegisterUser(r gin.IRouter, api UserAPI, mid ...gin.HandlerFunc) {
	r.POST("/login", api.guard.middleware, web.WrapH(api.login))
	r.GET("/init", web.WrapH(api.getInitialization))
	r.GET("/init/receive-addresses", web.RateLimiter(rate.Every(2*time.Second), 5), web.WrapH(api.initialReceiveAddresses))
	r.POST("/init", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
		c.Next()
	}, web.WrapH(api.initialize))
	// 全局共享令牌桶：初始/最大容量 20，每 10 秒补 1 个令牌，允许突发 20 次。
	r.GET("/login/key", web.RateLimiter(rate.Every(10*time.Second), 20), web.WrapH(api.getPublicKey))

	group := r.Group("/users", mid...)
	group.PUT("", func(c *gin.Context) {
		if c.GetString("auth_type") == "api_token" {
			web.AbortWithStatusJSON(c, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg("API Token 不允许修改管理员账号或密码"))
			return
		}
		c.Next()
	}, web.WrapH(api.updateCredentials))
}

// 登录请求结构体
type loginInput struct {
	// Username string `json:"username" binding:"required"`
	// Password string `json:"password" binding:"required"`
	Data string `json:"data" binding:"required"`
}

// 登录响应结构体
type loginOutput struct {
	Token string `json:"token"`
	User  string `json:"user"`
}

// login 校验加密凭据并签发令牌，任一配置凭据为空时拒绝登录，避免恢复默认密码。
func (api UserAPI) login(_ *gin.Context, in *loginInput) (*loginOutput, error) {
	body, err := api.secret.Decrypt(in.Data)
	if err != nil {
		return nil, reason.ErrServer.WithMsg(err.Error())
	}
	var credentials struct {
		Username  string `json:"username"`
		Password  string `json:"password"`
		AutoLogin bool   `json:"auto_login"`
	}
	if err := json.Unmarshal(body, &credentials); err != nil {
		return nil, reason.ErrServer.WithMsg(err.Error())
	}

	// 验证用户名和密码
	username, password := api.conf.Credentials()
	if username == "" || password == "" ||
		credentials.Username != username || credentials.Password != password {
		return nil, reason.ErrNameOrPasswd
	}

	data := web.NewClaimsData().SetUsername(credentials.Username)

	// 勾选短期自动登录时，token 有效期延长至第 15 天凌晨 5 点（服务端本地时区），
	// 供前端免密自动登录使用；否则维持默认 3 天
	expiresAt := time.Now().Add(3 * 24 * time.Hour)
	if credentials.AutoLogin {
		day15 := time.Now().Add(15 * 24 * time.Hour)
		expiresAt = time.Date(day15.Year(), day15.Month(), day15.Day(), 5, 0, 0, 0, time.Local)
	}

	token, err := web.NewToken(data, api.conf.Server.HTTP.JwtSecret, web.WithExpiresAt(expiresAt))
	if err != nil {
		return nil, reason.ErrServer.WithMsg("生成token失败: " + err.Error())
	}

	return &loginOutput{
		Token: token,
		User:  credentials.Username,
	}, nil
}

// 修改凭据请求结构体（加密传输）
type updateCredentialsInput struct {
	Data string `json:"data" binding:"required"`
}

// 修改凭据接口，需旧密码校验通过才允许修改
func (api UserAPI) updateCredentials(c *gin.Context, in *updateCredentialsInput) (gin.H, error) {
	if c != nil && c.GetString("auth_type") == "api_token" {
		return nil, reason.ErrPermissionDenied.WithHTTPStatus(http.StatusForbidden).WithMsg("API Token 不允许修改管理员账号或密码")
	}
	body, err := api.secret.Decrypt(in.Data)
	if err != nil {
		return nil, reason.ErrServer.WithMsg(err.Error())
	}
	var credentials struct {
		OldPassword string `json:"old_password"`
		Username    string `json:"username"`
		Password    string `json:"password"`
	}
	if err := json.Unmarshal(body, &credentials); err != nil {
		return nil, reason.ErrServer.WithMsg(err.Error())
	}

	if credentials.Username == "" || credentials.Password == "" {
		return nil, reason.ErrServer.WithMsg("账号和密码不能为空")
	}

	if err := api.conf.Update(func(next *conf.Bootstrap) error {
		if next.Server.Username == "" || next.Server.Password == "" || credentials.OldPassword != next.Server.Password {
			return reason.ErrBadRequest.WithMsg("旧密码错误")
		}
		next.Server.Username, next.Server.Password = credentials.Username, credentials.Password
		return nil
	}); err != nil {
		return nil, err
	}

	return gin.H{"msg": "凭据更新成功"}, nil
}

func (api UserAPI) getPublicKey(_ *gin.Context, _ *struct{}) (gin.H, error) {
	publicKey, err := api.secret.GetOrCreatePublicKey()
	if err != nil {
		return nil, reason.ErrServer.WithMsg(err.Error())
	}
	result := api.secret.MarshalPKIXPublicKey(publicKey)
	return gin.H{"key": base64.StdEncoding.EncodeToString(result)}, nil
}
