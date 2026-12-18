package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/ixugo/goddd/pkg/web"
)

// #79 下载直链短时令牌：只放行限定资源的 GET，其它路径/方法/过期后一律拒绝。
func TestDownloadTokenScope(t *testing.T) {
	const secret = "jwt-secret-unit"
	const ch, name = "ch5m55b", "2026-12-09-17-13-25-0.mp4"

	tok, err := signDownloadToken(secret, ch, name)
	if err != nil {
		t.Fatalf("签发失败: %v", err)
	}
	gotCh, gotName, err := parseDownloadToken(secret, tok)
	if err != nil || gotCh != ch || gotName != name {
		t.Fatalf("解析错误: ch=%q name=%q err=%v", gotCh, gotName, err)
	}
	wantPath := "/channels/" + url.PathEscape(ch) + "/download/files/" + url.PathEscape(name)
	if !downloadTokenMatchesPath(http.MethodGet, wantPath, ch, name) {
		t.Fatal("应放行令牌声明的 GET 下载路径")
	}
	// 其它通道 / 其它文件 / 非 GET 都要拒
	if downloadTokenMatchesPath(http.MethodGet, "/channels/other/download/files/"+name, ch, name) {
		t.Fatal("不应放行其它通道")
	}
	if downloadTokenMatchesPath(http.MethodGet, "/channels/"+ch+"/download/files/other.mp4", ch, name) {
		t.Fatal("不应放行其它文件")
	}
	if downloadTokenMatchesPath(http.MethodDelete, wantPath, ch, name) {
		t.Fatal("不应放行非 GET")
	}
	// 用登录密钥/错密钥验签必须失败
	if _, _, err := parseDownloadToken("wrong-secret", tok); err == nil {
		t.Fatal("错密钥不应通过")
	}
	// 过期令牌应拒绝
	expired, _ := web.NewToken(
		map[string]any{downloadTokenChannelKey: ch, downloadTokenNameKey: name},
		downloadTokenSecret(secret),
		web.WithExpiresAt(time.Now().Add(-time.Hour)),
	)
	if _, _, err := parseDownloadToken(secret, expired); err == nil {
		t.Fatal("过期下载令牌应被拒")
	}
}
