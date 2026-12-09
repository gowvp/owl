package gbs

import (
	"strings"
	"testing"

	"github.com/gowvp/owl/internal/core/ipc"
)

func TestBuildPlaybackSDP(t *testing.T) {
	const (
		devID = "34020000002000000001"
		chID  = "34020000002000020001"
		ssrc  = "1320000001" // 首位 1 = 历史回放流（GB28181）
	)
	body := string(buildPlaybackSDP(devID, chID, "192.168.1.100", 5060, 1, ssrc, 1765000000, 1765003600))

	// 1. 会话名 Playback
	if !strings.Contains(body, "s=Playback") {
		t.Fatalf("SDP 应包含 s=Playback：\n%s", body)
	}
	// 2. t= 行为 Unix 秒（GB28181 对 RFC4566 NTP 秒的偏离）
	if !strings.Contains(body, "t=1765000000 1765003600") {
		t.Fatalf("SDP 应包含 Unix 秒 t= 行：\n%s", body)
	}
	// 3. t= 行位于 m= 行之前（SDP 结构合法）
	tIdx := strings.Index(body, "t=1765000000")
	mIdx := strings.Index(body, "m=")
	if tIdx < 0 || mIdx < 0 || tIdx > mIdx {
		t.Fatalf("t= 行应位于 m= 行之前：\n%s", body)
	}
	// 4. SSRC 写入
	if !strings.Contains(body, ssrc) {
		t.Fatalf("SDP 应包含 SSRC %s：\n%s", ssrc, body)
	}
	// 5. 不携带实时的 f= 字段
	if strings.Contains(body, "f=v/////a/1/8/1") {
		t.Fatalf("回放 SDP 不应携带实时 f= 字段：\n%s", body)
	}
	// 6. TCP 被动模式的属性
	if !strings.Contains(body, "a=setup:passive") {
		t.Fatalf("streamMode=1 应包含 a=setup:passive：\n%s", body)
	}
	// 7. 收流地址与设备 ID
	if !strings.Contains(body, "192.168.1.100") || !strings.Contains(body, devID) {
		t.Fatalf("SDP 应包含收流 IP 与设备 ID：\n%s", body)
	}
}

func TestInsertTimingLine(t *testing.T) {
	// 常规：插入到首个 m= 行之前
	body := []byte("v=0\no=1 2 3 IN IP4 1.2.3.4\ns=Playback\nc=IN IP4 1.2.3.4\nm=video 5060 RTP/AVP 96\n")
	out := string(insertTimingLine(body, 100, 200))
	if !strings.Contains(out, "t=100 200\nm=video") {
		t.Fatalf("t= 行应紧邻 m= 行之前：\n%s", out)
	}
	// 无 m= 行：追加到末尾
	out = string(insertTimingLine([]byte("v=0\ns=Playback\n"), 1, 2))
	if !strings.HasSuffix(out, "t=1 2\n") {
		t.Fatalf("无 m= 行时 t= 应追加到末尾：\n%s", out)
	}
}

func TestPlayRangeValidation(t *testing.T) {
	// 非法时段在触达设备流程之前即被拒绝
	api := &GB28181API{}
	if err := api.Play(&PlayInput{T: 1, StartTime: 100, EndTime: 50}); err != ErrRecordRangeInvalid {
		t.Fatalf("T=1 且 EndTime<StartTime 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}
	if err := api.Play(&PlayInput{T: 1, StartTime: 100, EndTime: 100}); err != ErrRecordRangeInvalid {
		t.Fatalf("T=1 且 EndTime==StartTime 应返回 ErrRecordRangeInvalid，实际: %v", err)
	}

	// 实时播放（T=0）不受时段校验影响，走正常设备流程（fake store 无通道 → ErrChannelNotExist）
	apiWithStore := &GB28181API{svr: &Server{memoryStorer: fakeMemoryStorer{}}}
	err := apiWithStore.Play(&PlayInput{
		T:       0,
		Channel: &ipc.Channel{DeviceID: "dev1", ChannelID: "ch1"},
	})
	if err == ErrRecordRangeInvalid {
		t.Fatal("实时播放不应触发时段校验")
	}
	if err != ErrChannelNotExist {
		t.Fatalf("fake store 无通道应返回 ErrChannelNotExist，实际: %v", err)
	}
}
