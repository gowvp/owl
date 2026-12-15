package gbs

import (
	"strings"
	"testing"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

// TestRequestFromResponseHasContentLength 回归测试：ACK/BYE 等无体对话内请求必须
// 显式携带 Content-Length: 0。TCP 信令下的严格 SIP 栈（真机 TPSEE TS8864G）缺少
// 它会拒收 ACK、持续重传 200 OK、最终主动 BYE 终止推流（2026-12-15 二楼大门）。
func TestRequestFromResponseHasContentLength(t *testing.T) {
	parseOne := func(t *testing.T, line string) sip.Header {
		t.Helper()
		hs, err := sip.ParseHeader(line)
		if err != nil || len(hs) == 0 {
			t.Fatalf("ParseHeader(%q) failed: %v", line, err)
		}
		return hs[0]
	}
	recip, err := sip.ParseURI("sip:32010200001200000101@58.212.214.239:6195")
	if err != nil {
		t.Fatal(err)
	}
	invite := sip.NewRequest("", sip.MethodInvite, recip, sip.DefaultSipVersion,
		[]sip.Header{
			parseOne(t, "Via: SIP/2.0/TCP 192.168.1.10:15060;branch=z9hG4bKTESTBRANCH;rport"),
			parseOne(t, "From: <sip:32010200002000000001@3201020000>;tag=localtag"),
			parseOne(t, "To: <sip:32010200001200000101@58.212.214.239:6195>"),
			parseOne(t, "Call-ID: test-call-id-001"),
			parseOne(t, "CSeq: 47 INVITE"),
			parseOne(t, "Contact: <sip:32010200002000000001@180.101.149.207:15060>"),
			parseOne(t, "Max-Forwards: 70"),
		},
		[]byte("v=0\r\no=test\r\n"))

	resp := sip.NewResponseFromRequest("", invite, 200, "OK", []byte("v=0\r\no=answer\r\n"))

	for _, method := range []string{sip.MethodACK, sip.MethodBYE} {
		req := sip.NewRequestFromResponse(method, resp)
		cl, ok := req.ContentLength()
		if !ok {
			t.Fatalf("%s: 缺少 Content-Length 头", method)
		}
		if int(*cl) != 0 {
			t.Errorf("%s: Content-Length = %d, want 0", method, *cl)
		}
		if !strings.Contains(req.String(), "Content-Length: 0") {
			t.Errorf("%s: 序列化报文缺少 Content-Length: 0:\n%s", method, req.String())
		}
	}
}

// TestPlayReusable 覆盖并发守卫的三态判定：进行中 / 刚应答（宽限期）/ 僵尸。
// 背景：2026-12-15 真机回归，钩子风暴让同一通道 6 秒内被 4 次 Play "先停止再播放"，
// 每次都把刚成功的 INVITE 协商 BYE 掉，设备最终主动放弃推流。
func TestPlayReusable(t *testing.T) {
	now := time.Now()
	resp := &sip.Response{}
	tests := []struct {
		name string
		s    *Streams
		want bool
	}{
		{"nil 条目", nil, false},
		{"从未发起（invitedAt 零值）", &Streams{}, false},
		{"INVITE 进行中 10s", &Streams{invitedAt: now.Add(-10 * time.Second)}, true},
		{"INVITE 进行中 24s（窗口内）", &Streams{invitedAt: now.Add(-24 * time.Second)}, true},
		{"INVITE 26s 无应答（僵尸）", &Streams{invitedAt: now.Add(-26 * time.Second)}, false},
		{"已应答 5s（媒体宽限期内）", &Streams{invitedAt: now.Add(-5 * time.Second), Resp: resp}, true},
		{"已应答 16s 未收到流（宽限期过）", &Streams{invitedAt: now.Add(-16 * time.Second), Resp: resp}, false},
		{"已应答 60s 但 ZLM 已确认收流（健康长流）", &Streams{invitedAt: now.Add(-60 * time.Second), Resp: resp, Stream: true}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := playReusable(tt.s, now); got != tt.want {
				t.Errorf("playReusable() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestMatchStopTarget 回归防护：T=nil 只能停"该通道"的全部类型流，
// 不能误伤同设备其他通道（旧实现按 DeviceID 前缀匹配整个设备）。
func TestMatchStopTarget(t *testing.T) {
	const prefix = "play:dev1:"
	t0, t1, t2 := 0, 1, 2
	tests := []struct {
		name string
		key  string
		t    *int
		want bool
	}{
		{"T=nil 命中本通道实时", prefix + "chX", nil, true},
		{"T=nil 命中本通道回放", prefix + "chX_playback", nil, true},
		{"T=nil 命中本通道下载", prefix + "chX_download", nil, true},
		{"T=nil 不误伤兄弟通道实时", prefix + "chY", nil, false},
		{"T=nil 不误伤兄弟通道回放", prefix + "chY_playback", nil, false},
		{"T=0 只命中实时", prefix + "chX", &t0, true},
		{"T=0 不命中回放", prefix + "chX_playback", &t0, false},
		{"T=1 只命中回放", prefix + "chX_playback", &t1, true},
		{"T=2 只命中下载", prefix + "chX_download", &t2, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matchStopTarget(tt.key, prefix, "chX", tt.t); got != tt.want {
				t.Errorf("matchStopTarget(%q, T=%v) = %v, want %v", tt.key, tt.t, got, tt.want)
			}
		})
	}
}

// TestBuildPlaySDPStreamNumber 验证主码流沿用默认 SDP，子码流包含 pro1 使用的三种标识。
func TestBuildPlaySDPStreamNumber(t *testing.T) {
	const deviceID = "34020000001320060101"
	const channelID = "34020000001320060102"
	mainSDP := string(buildPlaySDP(deviceID, channelID, "192.0.2.1", 30000, 1, "0200000001", false))
	subSDP := string(buildPlaySDP(deviceID, channelID, "192.0.2.1", 30000, 1, "0200000001", true))

	for _, attribute := range []string{"stream", "streamnumber", "streamprofile"} {
		line := "a=" + attribute + ":1\r\n"
		if strings.Contains(mainSDP, line) || !strings.Contains(subSDP, line) {
			t.Errorf("属性 %q 应仅出现在子码流 SDP 中", attribute)
		}
	}
}
