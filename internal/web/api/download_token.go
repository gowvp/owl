package api

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/ixugo/goddd/pkg/web"
)

// 下载直链短时凭证（#79）：浏览器直链下载无法设置 Authorization 请求头，
// 不能把长期管理员登录 JWT 塞进 URL；改发短时、限定「通道+文件名」的下载令牌。
const (
	downloadTokenTTL         = 10 * time.Minute
	downloadTokenSecretSuf   = "_download"
	downloadTokenChannelKey  = "dl_channel"
	downloadTokenNameKey     = "dl_name"
	downloadTokenAuthTypeKey = "download"
)

// downloadTokenSecret 下载令牌签名密钥，与登录 JWT / 播放 token 密钥区分
func downloadTokenSecret(jwtSecret string) string {
	return jwtSecret + downloadTokenSecretSuf
}

// signDownloadToken 生成短时、限定资源的下载直链令牌
func signDownloadToken(jwtSecret, channelID, name string) (string, error) {
	return web.NewToken(
		map[string]any{
			downloadTokenChannelKey: channelID,
			downloadTokenNameKey:    name,
		},
		downloadTokenSecret(jwtSecret),
		web.WithExpiresAt(time.Now().Add(downloadTokenTTL)),
	)
}

// downloadTokenMatchesPath 校验下载令牌是否只用于本资源：仅放行
// GET /channels/<id>/download/files/<name> 且 id/name 与令牌声明完全一致。
func downloadTokenMatchesPath(method, path, channelID, name string) bool {
	if method != "GET" {
		return false
	}
	want := "/channels/" + url.PathEscape(channelID) + "/download/files/" + url.PathEscape(name)
	return path == want
}

// parseDownloadToken 解析下载直链令牌，返回通道与文件名
func parseDownloadToken(jwtSecret, token string) (channelID, name string, err error) {
	claims, err := web.ParseToken(token, downloadTokenSecret(jwtSecret))
	if err != nil {
		if strings.Contains(err.Error(), "expired") {
			return "", "", fmt.Errorf("下载 token 已过期")
		}
		return "", "", fmt.Errorf("无效的下载 token")
	}
	ch, _ := claims.Data[downloadTokenChannelKey].(string)
	n, _ := claims.Data[downloadTokenNameKey].(string)
	if ch == "" || n == "" {
		return "", "", fmt.Errorf("下载 token 缺少资源信息")
	}
	return ch, n, nil
}
