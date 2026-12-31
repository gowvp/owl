package ipc

import (
	"context"
	"testing"
)

type deviceChannelsDeviceStore struct {
	DeviceStorer
	items []*Device
}

func (s deviceChannelsDeviceStore) List(context.Context, *FindDeviceInput) ([]*Device, int64, error) {
	return s.items, int64(len(s.items)), nil
}

type deviceChannelsChannelStore struct {
	ChannelStorer
	byDID   map[string][]*Channel
	gotSize int
}

func (s *deviceChannelsChannelStore) List(_ context.Context, in *FindChannelInput) ([]*Channel, int64, error) {
	s.gotSize = in.Size
	list := s.byDID[in.DID]
	if in.Size > 0 && len(list) > in.Size {
		list = list[:in.Size]
	}
	return list, int64(len(list)), nil
}

type deviceChannelsStorer struct {
	Storer
	devices  DeviceStorer
	channels ChannelStorer
}

func (s deviceChannelsStorer) Device() DeviceStorer   { return s.devices }
func (s deviceChannelsStorer) Channel() ChannelStorer { return s.channels }

// TestListChannelsForDeviceReturnsAllChannels 设备通道列表必须返回全部通道：
// 曾固定只取 5 条，导致设备录像等页面只能看到/选择前 5 个通道。
func TestListChannelsForDeviceReturnsAllChannels(t *testing.T) {
	channels := make([]*Channel, 0, 10)
	for i := 0; i < 10; i++ {
		channels = append(channels, &Channel{Name: "ch"})
	}
	channelStore := &deviceChannelsChannelStore{byDID: map[string][]*Channel{"dev-1": channels}}
	core := Core{store: deviceChannelsStorer{
		devices:  deviceChannelsDeviceStore{items: []*Device{{ID: "dev-1", IsOnline: true}}},
		channels: channelStore,
	}}
	items, total, err := core.ListChannelsForDevice(context.Background(), &FindDeviceInput{})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(items) != 1 {
		t.Fatalf("设备列表数量错误: total=%d len=%d", total, len(items))
	}
	if len(items[0].Children) != 10 {
		t.Fatalf("应返回全部 10 个通道，实际 %d", len(items[0].Children))
	}
	if channelStore.gotSize < 10 {
		t.Fatalf("通道查询 size 应覆盖全部通道，实际 %d", channelStore.gotSize)
	}
}
