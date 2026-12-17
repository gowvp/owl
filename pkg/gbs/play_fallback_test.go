package gbs

import (
	"net/http"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs/sip"
)

// memStorer 带设备表的最小 MemoryStorer，用于验证内存通道目录补载
type memStorer struct {
	fakeMemoryStorer
	devs map[string]*Device
}

func (m *memStorer) Load(deviceID string) (*Device, bool) {
	d, ok := m.devs[deviceID]
	return d, ok
}

func (m *memStorer) LoadOrStore(deviceID string, value *Device) {
	if _, ok := m.devs[deviceID]; !ok {
		m.devs[deviceID] = value
	}
}

func (m *memStorer) GetChannel(deviceID, channelID string) (*Channel, bool) {
	d, ok := m.devs[deviceID]
	if !ok {
		return nil, false
	}
	return d.GetChannel(channelID)
}

func (m *memStorer) Store(deviceID string, value *Device) { m.devs[deviceID] = value }

// TestMemoryChannelFallback 重启后内存通道目录缺失（Catalog 未到/过期被丢）时，
// 必须用请求携带的数据库通道现场补载，而不是直接 channel not exist。
func TestMemoryChannelFallback(t *testing.T) {
	const devID, chID = "34020000001320000001", "34020000001320000002"
	dev := &Device{region: "3402000000"}
	st := &memStorer{devs: map[string]*Device{devID: dev}}
	api := &GB28181API{svr: &Server{memoryStorer: st}}

	// 内存无通道：应现场补载成功并写入设备缓存
	ch, ok := api.memoryChannel(chID, &ipc.Channel{DeviceID: devID, ChannelID: chID})
	if !ok || ch == nil {
		t.Fatal("内存通道缺失时应回退数据库通道补载，实际失败")
	}
	if ch.ChannelID != chID || ch.device != dev {
		t.Fatalf("补载通道字段错误: %+v", ch)
	}
	if _, ok := dev.GetChannel(chID); !ok {
		t.Fatal("补载的通道应缓存进设备内存")
	}

	// 第二次应直接命中内存（同一指针）
	ch2, ok := api.memoryChannel(chID, &ipc.Channel{DeviceID: devID, ChannelID: chID})
	if !ok || ch2 != ch {
		t.Fatal("第二次应复用已缓存的通道")
	}

	// 设备不在内存：仍返回不存在
	if _, ok := api.memoryChannel(chID, &ipc.Channel{DeviceID: "other-dev", ChannelID: chID}); ok {
		t.Fatal("设备不在内存时不应补载")
	}
}

// TestSlowDeviceInviteWaitWindow 回放/下载的 INVITE 等待窗口必须足以接住
// 慢设备 40s+ 的迟到 200 OK（真机三楼 10:17 实测 44s）。
func TestSlowDeviceInviteWaitWindow(t *testing.T) {
	if playbackInviteIdleTimeout <= 20*time.Second {
		t.Fatalf("回放 INVITE 等待应大于默认 20s 事务超时，实际 %v", playbackInviteIdleTimeout)
	}
	if playbackInviteWaitWindow <= playbackInviteIdleTimeout {
		t.Fatalf("回放僵尸判定窗口(%v) 应大于等待超时(%v)", playbackInviteWaitWindow, playbackInviteIdleTimeout)
	}
	now := time.Now()
	resp := &sip.Response{}
	// 回放 40s 仍在等待（慢设备），不能被判成僵尸
	if !playReusable(&Streams{invitedAt: now.Add(-40 * time.Second), T: 1}, now) {
		t.Fatal("回放流 40s 等待中应视为进行中可复用")
	}
	// 实时（T=0）窗口不变：26s 未应答仍是僵尸
	if playReusable(&Streams{invitedAt: now.Add(-26 * time.Second)}, now) {
		t.Fatal("实时流 26s 未应答应判为僵尸（原行为不变）")
	}
	_ = resp
	_ = http.StatusOK
}
