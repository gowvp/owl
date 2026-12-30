package gbs

import (
	"encoding/xml"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs/sip"
)

var errSentinel = errors.New("sentinel")

// TestMessageAlarmResponseParse 验证标准报警事件通知命令的解析
// （GB/T 28181-2022 9.4.3.1 / A.2.5.3 字段：CmdType/SN/DeviceID/AlarmPriority/
// AlarmTime/AlarmMethod/Longitude/Latitude/AlarmType/AlarmTypeParam）。
func TestMessageAlarmResponseParse(t *testing.T) {
	body := []byte(`<?xml version="1.0"?>
<Response>
<CmdType>Alarm</CmdType>
<SN>940320</SN>
<DeviceID>32010200001200000001</DeviceID>
<AlarmPriority>2</AlarmPriority>
<AlarmTime>2026-12-15T16:30:00</AlarmTime>
<AlarmMethod>2</AlarmMethod>
<AlarmType>1</AlarmType>
<Longitude>118.78</Longitude>
<Latitude>32.04</Latitude>
</Response>`)
	var msg MessageAlarmResponse
	if err := xml.Unmarshal(body, &msg); err != nil {
		t.Fatalf("xml.Unmarshal: %v", err)
	}
	if msg.CmdType != "Alarm" {
		t.Errorf("CmdType = %q, want Alarm", msg.CmdType)
	}
	if msg.SN != 940320 {
		t.Errorf("SN = %d, want 940320", msg.SN)
	}
	if msg.DeviceID != "32010200001200000001" {
		t.Errorf("DeviceID = %q", msg.DeviceID)
	}
	if msg.AlarmPriority != "2" || msg.AlarmMethod != "2" || msg.AlarmType != "1" {
		t.Errorf("priority/method/type = %s/%s/%s, want 2/2/1", msg.AlarmPriority, msg.AlarmMethod, msg.AlarmType)
	}
	if msg.AlarmTime != "2026-12-15T16:30:00" {
		t.Errorf("AlarmTime = %q", msg.AlarmTime)
	}
	if msg.Longitude != "118.78" || msg.Latitude != "32.04" {
		t.Errorf("lon/lat = %s/%s", msg.Longitude, msg.Latitude)
	}
}

// TestGetAlarmResponseXML 验证报警通知应答命令格式（GB/T 28181-2022 A.2.6.3：
// CmdType 固定 Alarm、SN/DeviceID 回显、Result 取值 OK/ERROR）。
func TestGetAlarmResponseXML(t *testing.T) {
	out := string(sip.GetAlarmResponseXML(940320, "32010200001200000001", "OK"))
	for _, want := range []string{
		"<CmdType>Alarm</CmdType>",
		"<SN>940320</SN>",
		"<DeviceID>32010200001200000001</DeviceID>",
		"<Result>OK</Result>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("应答 XML 缺少 %s，实际：\n%s", want, out)
		}
	}
	errOut := string(sip.GetAlarmResponseXML(1, "dev", "ERROR"))
	if !strings.Contains(errOut, "<Result>ERROR</Result>") {
		t.Errorf("ERROR 应答格式错误：\n%s", errOut)
	}
}

// TestDispatchAlarm 验证分发函数注册与调用（wsnotify 同模式：atomic.Value + 类型断言）。
func TestDispatchAlarm(t *testing.T) {
	var got *AlarmEvent
	SetAlarmFunc(func(ev *AlarmEvent) error {
		got = ev
		return errSentinel
	})
	err := dispatchAlarm(&AlarmEvent{DeviceID: "32010200001200000001", AlarmMethod: "2"})
	if got == nil || got.DeviceID != "32010200001200000001" {
		t.Fatalf("分发函数未被调用或参数丢失: %+v", got)
	}
	if err != errSentinel {
		t.Errorf("分发函数错误未透传: %v", err)
	}
}

// alarmSourceStorer 内存设备存储：仅一台在线设备，带一个 NVR 子通道（用于报警源回溯测试）。
type alarmSourceStorer struct {
	fakeMemoryStorer
	dev *Device
}

func (s alarmSourceStorer) Load(deviceID string) (*Device, bool) {
	if s.dev != nil && deviceID == "32010200001180000001" {
		return s.dev, true
	}
	return nil, false
}

func (s alarmSourceStorer) RangeDevices(fn func(key string, value *Device) bool) {
	if s.dev != nil {
		fn("32010200001180000001", s.dev)
	}
}

// TestAlarmTargetFallbackToChannel 报警事件 DeviceID 为 NVR 子通道编码时，
// 内存路由表只有设备编码，需按通道归属回溯到通道目标再回送报警应答（9.4.3.2）。
func TestAlarmTargetFallbackToChannel(t *testing.T) {
	dev := &Device{IsOnline: true, Address: "127.0.0.1:5060"}
	dev.LoadChannels(&ipc.Channel{ChannelID: "34020000001320000005"})
	api := &GB28181API{svr: &Server{memoryStorer: alarmSourceStorer{dev: dev}}}

	// 设备编码直接命中设备
	if target, ok := api.alarmTarget(nil, "32010200001180000001"); !ok || target != dev {
		t.Fatalf("设备编码应直接命中设备，实际 ok=%v target=%+v", ok, target)
	}
	// 通道编码回溯到通道目标（To URI 为通道编码）
	target, ok := api.alarmTarget(nil, "34020000001320000005")
	if !ok {
		t.Fatal("通道编码应回溯到所属设备的通道目标")
	}
	if ch, ok := target.(*Channel); !ok || ch.ChannelID != "34020000001320000005" {
		t.Fatalf("应返回通道目标，实际 %T %+v", target, target)
	}
	// 未知编码不命中，不阻断 SIP 200 OK
	if target, ok := api.alarmTarget(nil, "34020000001320000005x"); ok {
		t.Fatalf("未知编码不应命中，实际 %+v", target)
	}
}

// alarmMultiStorer 多设备内存存储：按设备编码索引、RangeDevices 遍历全部在线/离线设备。
type alarmMultiStorer struct {
	fakeMemoryStorer
	devices map[string]*Device
}

func (s alarmMultiStorer) Load(deviceID string) (*Device, bool) {
	d, ok := s.devices[deviceID]
	return d, ok
}

func (s alarmMultiStorer) RangeDevices(fn func(key string, value *Device) bool) {
	for k, d := range s.devices {
		if !fn(k, d) {
			return
		}
	}
}

// alarmCaptureConn 捕获 SIP 请求/应答写入内容（模拟设备侧 UDP 连接）。
type alarmCaptureConn struct {
	net.Conn
	mu     sync.Mutex
	data   strings.Builder
	local  net.Addr
	remote net.Addr
}

func (c *alarmCaptureConn) Network() string                        { return "udp" }
func (c *alarmCaptureConn) LocalAddr() net.Addr                    { return c.local }
func (c *alarmCaptureConn) RemoteAddr() net.Addr                   { return c.remote }
func (c *alarmCaptureConn) ReadFrom([]byte) (int, net.Addr, error) { panic("unexpected read") }
func (c *alarmCaptureConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data.Write(p)
	return len(p), nil
}
func (c *alarmCaptureConn) written() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.String()
}

func newAlarmTestDevice(t *testing.T, deviceID, sourceAddr string, channels ...string) (*Device, *alarmCaptureConn) {
	t.Helper()
	src, err := net.ResolveUDPAddr("udp", sourceAddr)
	if err != nil {
		t.Fatal(err)
	}
	conn := &alarmCaptureConn{local: &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5060}, remote: src}
	uri, err := sip.ParseURI("sip:" + deviceID + "@127.0.0.1:5060")
	if err != nil {
		t.Fatal(err)
	}
	d := &Device{
		IsOnline: true,
		Address:  "127.0.0.1:5060",
		region:   "127.0.0.1:5060",
		conn:     conn,
		source:   src,
		to:       &sip.Address{URI: uri, Params: sip.NewParams()},
	}
	for _, id := range channels {
		d.LoadChannels(&ipc.Channel{ChannelID: id})
	}
	return d, conn
}

// 同一通道编码出现在多台设备下时，必须按请求来源地址选中实际发送者的通道。
func TestAlarmTargetPrefersRequestSource(t *testing.T) {
	devA, _ := newAlarmTestDevice(t, "32010200001180000001", "127.0.0.1:6001", "34020000001320000005")
	devB, _ := newAlarmTestDevice(t, "32010200001180000002", "127.0.0.1:6002", "34020000001320000005")
	api := &GB28181API{svr: &Server{memoryStorer: alarmMultiStorer{devices: map[string]*Device{
		"32010200001180000001": devA,
		"32010200001180000002": devB,
	}}}}
	target, ok := api.alarmTarget(&sip.Context{Source: devB.Source()}, "34020000001320000005")
	if !ok {
		t.Fatal("应命中通道目标")
	}
	ch, ok := target.(*Channel)
	if !ok || ch.device != devB {
		t.Fatalf("应按请求来源选到 devB 的通道，实际 %T %+v", target, target)
	}
}

// XML DeviceID 未注册/不在通道表时，按请求来源地址回给实际发送设备。
func TestAlarmTargetFallsBackToRequestSource(t *testing.T) {
	devA, _ := newAlarmTestDevice(t, "32010200001180000001", "127.0.0.1:6001")
	api := &GB28181API{svr: &Server{memoryStorer: alarmMultiStorer{devices: map[string]*Device{
		"32010200001180000001": devA,
	}}}}
	target, ok := api.alarmTarget(&sip.Context{Source: devA.Source()}, "34999999999999999999")
	if !ok || target != devA {
		t.Fatalf("未知编码应按来源回到发送设备，实际 ok=%v target=%+v", ok, target)
	}
}

// 真实 SIP 回包测试：MESSAGE CmdType=Alarm 的处理结果应通过 wrapRequest 以 MESSAGE 应答回实际发送设备，
// 不能因为通道编码重复而应答到另一台设备。
func TestSIPMessageAlarmRespondsToActualSender(t *testing.T) {
	cfg := runtimeConfig(t)
	api := &GB28181API{cfg: cfg}
	transport := sip.NewServer(sipFrom(api.sipConfig()))
	defer transport.Close()
	devA, connA := newAlarmTestDevice(t, "32010200001180000001", "127.0.0.1:6001", "34020000001320000005")
	devB, connB := newAlarmTestDevice(t, "32010200001180000002", "127.0.0.1:6002", "34020000001320000005")
	api.svr = &Server{Server: transport, gb: api, memoryStorer: alarmMultiStorer{devices: map[string]*Device{
		"32010200001180000001": devA,
		"32010200001180000002": devB,
	}}}
	oldDispatch, _ := alarmFunc.Load().(func(*AlarmEvent) error)
	SetAlarmFunc(func(ev *AlarmEvent) error { return nil })
	defer func() {
		if oldDispatch != nil {
			SetAlarmFunc(oldDispatch)
		} else {
			alarmFunc.Store((func(*AlarmEvent) error)(nil))
		}
	}()
	body := `<?xml version="1.0"?><Notify><CmdType>Alarm</CmdType><SN>940320</SN><DeviceID>34020000001320000005</DeviceID><AlarmPriority>4</AlarmPriority><AlarmTime>2026-12-17T15:09:48</AlarmTime><AlarmMethod>5</AlarmMethod><AlarmDescription>Local Channel05 Motion</AlarmDescription><Info><AlarmType>2</AlarmType><AlarmTypeParam>Motion</AlarmTypeParam></Info></Notify>`
	inSrc, err := net.ResolveUDPAddr("udp", "127.0.0.1:6002")
	if err != nil {
		t.Fatal(err)
	}
	inbound := &alarmCaptureConn{local: &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5060}, remote: inSrc}
	to := sipFrom(api.sipConfig())
	from := sipFrom(conf.SIP{ID: "34020000001320000005", Host: "127.0.0.1", Port: 6002})
	headers := sip.NewHeaderBuilder().
		SetFrom(from).SetTo(to).SetMethod(sip.MethodMessage).SetContentType(&sip.ContentTypeXML).
		AddVia(&sip.ViaHop{ProtocolName: "SIP", ProtocolVersion: "2.0", Transport: "UDP", Host: "127.0.0.1", Port: sip.NewPort(6002), Params: sip.NewParams()}).
		Build()
	req := sip.NewRequest("", sip.MethodMessage, to.URI, sip.DefaultSipVersion, headers, []byte(body))
	if parsedTo, ok := req.To(); ok && parsedTo.Params == nil {
		parsedTo.Params = sip.NewParams()
	}
	req.SetSource(inSrc)
	req.SetDestination(inbound.LocalAddr())
	req.SetConnection(inbound)
	tx := sip.NewTransaction("alarm-response-test", inbound)
	defer tx.Close()
	ctx := &sip.Context{Request: req, Tx: tx, Source: inSrc, To: to, From: from, Log: slog.Default()}
	api.sipMessageAlarm(ctx)

	waitContains := func(c *alarmCaptureConn, wants ...string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			s := c.written()
			ok := true
			for _, w := range wants {
				if !strings.Contains(s, w) {
					ok = false
					break
				}
			}
			if ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("等待 SIP 报文包含 %v 超时，实际：%q", wants, s)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitContains(inbound, "SIP/2.0 200")
	waitContains(connB, "MESSAGE sip:34020000001320000005@", "<CmdType>Alarm</CmdType>", "<SN>940320</SN>", "<DeviceID>34020000001320000005</DeviceID>", "<Result>OK</Result>")
	if got := connA.written(); got != "" {
		t.Fatalf("不应应答到另一台设备: %q", got)
	}
}
