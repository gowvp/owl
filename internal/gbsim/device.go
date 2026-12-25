// Package gbsim implements a standalone GB28181 test device. It has no access
// to Owl's database and communicates with the platform only over the network.
package gbsim

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"html"
	"net"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

type Config struct {
	Server, Platform, Device, Password string
	SubscriptionSeconds                int
}
type Channel struct {
	ID, Name string
	SourceID string
	Online   bool
}
type State struct {
	Registered, Subscribed bool
	Channels               []Channel
	Log                    []string
	Streams                int
}
type Device struct {
	mu                              sync.Mutex
	cfg                             Config
	source                          source
	sources                         map[string]source
	workers                         sync.WaitGroup
	closed                          bool
	conn                            *net.UDPConn
	state                           State
	call, tag, auth                 string
	seq                             uint32
	expires, nextRegister, nextBeat time.Time
	sub                             textproto.MIMEHeader
	streams                         map[string]*stream
}

var validID = regexp.MustCompile(`^[0-9]{20}$`)

func token() string { return rand.Text()[:16] }
func Start(cfg Config) (*Device, error) {
	return start(cfg, nil, nil)
}

func nonNilSource(src source) source {
	if src == nil {
		return nil
	}
	if v, ok := src.(*MP4); ok && v == nil {
		return nil
	}
	if v, ok := src.(*Live); ok && v == nil {
		return nil
	}
	return src
}

func start(cfg Config, channels []Channel, src source) (*Device, error) {
	return startSources(cfg, channels, nil, src)
}

func startSources(cfg Config, channels []Channel, sources map[string]source, fallback source) (*Device, error) {
	fallback = nonNilSource(fallback)
	if !validID.MatchString(cfg.Platform) || !validID.MatchString(cfg.Device) || cfg.Device == cfg.Platform {
		return nil, errors.New("平台与设备编号应为不同的 20 位数字")
	}
	target, err := net.ResolveUDPAddr("udp4", cfg.Server)
	if err != nil || target.Port == 0 || target.IP.IsUnspecified() || target.IP.IsMulticast() {
		return nil, errors.New("请输入有效的平台 IPv4 地址和端口")
	}
	conn, err := net.DialUDP("udp4", nil, target)
	if err != nil {
		return nil, err
	}
	d := &Device{cfg: cfg, conn: conn, tag: token(), call: token(), streams: make(map[string]*stream), sources: make(map[string]source)}
	for id, src := range sources {
		if s := nonNilSource(src); s != nil {
			d.sources[id] = s
		}
	}
	d.source = fallback
	d.state.Channels = channels
	if channels == nil {
		d.state.Channels = []Channel{{ID: cfg.Device[:10] + "1320000001", Name: "模拟摄像机 01", Online: true}}
	}
	d.register(3600)
	go d.run()
	return d, nil
}
func (d *Device) log(f string, args ...any) {
	d.state.Log = append(d.state.Log, time.Now().Format("15:04:05")+"  "+fmt.Sprintf(f, args...))
	if len(d.state.Log) > 80 {
		d.state.Log = d.state.Log[1:]
	}
}
func (d *Device) State() State {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.state
	s.Subscribed = s.Registered && time.Now().Before(d.expires)
	s.Log = append([]string{}, s.Log...)
	s.Channels = append([]Channel{}, s.Channels...)
	s.Streams = len(d.streams)
	return s
}

// SetSource affects new INVITEs only. Existing sessions keep their own source.
func (d *Device) SetSource(src source) {
	src = nonNilSource(src)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.source = src
}

// SetChannelSource 为指定通道绑定或解绑媒体源，只影响后续 INVITE。
func (d *Device) SetChannelSource(id string, src source) {
	src = nonNilSource(src)
	d.mu.Lock()
	defer d.mu.Unlock()
	if src == nil {
		delete(d.sources, id)
		return
	}
	d.sources[id] = src
}

// SourceLabel 返回当前推流源标签，供状态展示。
func (d *Device) SourceLabel() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.source == nil {
		return ""
	}
	return d.source.Label()
}

func (d *Device) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		d.workers.Wait()
		return
	}
	d.closed = true
	if d.state.Registered {
		d.register(0)
	}
	for k, s := range d.streams {
		s.cancel()
		delete(d.streams, k)
	}
	d.conn.Close()
	d.state.Registered = false
	d.mu.Unlock()
	d.workers.Wait()
	d.mu.Lock()
	d.log("模拟器已停止")
	d.mu.Unlock()
}
func (d *Device) run() {
	buf := make([]byte, 65535)
	for {
		d.conn.SetReadDeadline(time.Now().Add(time.Second))
		n, err := d.conn.Read(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		if err == nil {
			d.receive(string(buf[:n]))
		}
		if time.Now().After(d.nextRegister) {
			d.register(3600)
		}
		if d.state.Registered && time.Now().After(d.nextBeat) {
			d.sendXML("Notify", "Keepalive", uint64(d.seq+1), d.cfg.Device, "<Status>OK</Status>")
			d.nextBeat = time.Now().Add(30 * time.Second)
		}
		d.mu.Unlock()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			time.Sleep(200 * time.Millisecond)
		}
	}
}
func (d *Device) platform() string { return "sip:" + d.cfg.Platform + "@" + d.cfg.Platform[:10] }
func (d *Device) contact() string {
	return "<sip:" + d.cfg.Device + "@" + d.conn.LocalAddr().String() + ">"
}
func (d *Device) register(ttl int) {
	d.nextRegister = time.Now().Add(10 * time.Second)
	purpose := "注册"
	if ttl == 0 {
		purpose = "注销"
	} else if d.auth != "" {
		purpose = "Digest"
	}
	d.request("REGISTER", d.call, fmt.Sprintf("Expires: %d\r\n", ttl)+d.auth, "", purpose)
}
func (d *Device) request(method, call, extra, body, purpose string) {
	d.seq++
	from := d.contact() + ";tag=" + d.tag
	to := "<" + d.platform() + ">"
	if method == "REGISTER" {
		to = d.contact()
	}
	if method == "NOTIFY" {
		from = d.sub.Get("To")
		to = d.sub.Get("From")
	}
	if body != "" {
		extra += "Content-Type: Application/MANSCDP+xml\r\n"
	}
	msg := fmt.Sprintf("%s %s SIP/2.0\r\nVia: SIP/2.0/UDP %s;rport;branch=z9hG4bK%s\r\nFrom: %s\r\nTo: %s\r\nContact: %s\r\nCall-ID: %s\r\nCSeq: %d %s\r\nMax-Forwards: 70\r\n%sContent-Length: %d\r\n\r\n%s", method, d.platform(), d.conn.LocalAddr(), token(), from, to, d.contact(), call, d.seq, method, extra, len(body), body)
	if _, err := d.conn.Write([]byte(msg)); err != nil {
		d.log("SIP 发送失败 · %s", method)
	} else {
		d.traceSIP("→", fmt.Sprintf("%d %s", d.seq, method), call, "", purpose)
	}
}
func (d *Device) reply(h textproto.MIMEHeader, status, extra, body string) {
	if !strings.Contains(h.Get("To"), ";tag=") {
		h.Set("To", h.Get("To")+";tag="+d.tag)
	}
	msg := "SIP/2.0 " + status + "\r\n"
	for _, name := range []string{"Via", "From", "To", "Call-ID", "CSeq"} {
		msg += name + ": " + h.Get(name) + "\r\n"
	}
	msg += "Contact: " + d.contact() + "\r\n" + extra + fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	if _, err := d.conn.Write([]byte(msg)); err != nil {
		d.log("SIP 响应发送失败")
	} else {
		d.traceSIP("→", h.Get("CSeq"), h.Get("Call-ID"), status, "")
	}
}
func (d *Device) receive(raw string) {
	header, body, ok := strings.Cut(raw, "\r\n\r\n")
	if !ok {
		d.log("SIP ← 无效报文")
		return
	}
	lines := strings.Split(header, "\r\n")
	fields := strings.Fields(lines[0])
	if len(fields) < 2 {
		d.log("SIP ← 无效报文")
		return
	}
	h := make(textproto.MIMEHeader)
	for _, line := range lines[1:] {
		k, v, _ := strings.Cut(line, ":")
		h.Set(k, strings.TrimSpace(v))
	}
	call := h.Get("Call-ID")
	if call == "" {
		return
	}
	if fields[0] == "SIP/2.0" {
		d.traceSIP("←", h.Get("CSeq"), call, fields[1], "")
		if call != d.call || !strings.HasSuffix(h.Get("CSeq"), " REGISTER") {
			return
		}
		switch fields[1] {
		case "401":
			if d.auth != "" {
				d.auth = ""
				d.state.Registered = false
				d.log("请检查注册密码")
				return
			}
			challenge := h.Get("WWW-Authenticate")
			if strings.Contains(challenge, "qop=") {
				challenge += `,nc=00000001,cnonce="` + token() + `"`
			}
			auth := sip.AuthFromValue(challenge).SetUsername(d.cfg.Device).SetURI(d.platform()).SetPassword(d.cfg.Password).SetMethod("REGISTER")
			auth.CalcResponse()
			d.auth = "Authorization: " + auth.String() + "\r\n"
			d.register(3600)
		case "200":
			if !d.state.Registered {
				d.nextBeat = time.Now().Add(15 * time.Second)
			}
			d.state.Registered = true
			d.nextRegister = time.Now().Add(50 * time.Minute)
		}
		return
	}
	d.traceSIP("←", h.Get("CSeq"), call, "", "")
	if !d.state.Registered {
		d.reply(h, "480 Temporarily Unavailable", "", "")
		return
	}
	switch fields[0] {
	case "SUBSCRIBE":
		if !strings.EqualFold(strings.Split(h.Get("Event"), ";")[0], "Catalog") {
			d.reply(h, "489 Bad Event", "", "")
			return
		}
		secs, err := strconv.Atoi(h.Get("Expires"))
		if err != nil || secs < 0 {
			d.reply(h, "400 Bad Request", "", "")
			return
		}
		secs = min(3600, secs)
		if ttl := d.cfg.SubscriptionSeconds; ttl > 0 {
			secs = min(secs, ttl)
		}
		d.reply(h, "200 OK", fmt.Sprintf("Expires: %d\r\n", secs), "")
		d.sub = h
		d.expires = time.Now().Add(time.Duration(secs) * time.Second)
		d.log("目录订阅 · %d 秒", secs)
		if secs > 0 {
			d.notify(nil, "")
		} else {
			d.request("NOTIFY", call, "Event: "+h.Get("Event")+"\r\nSubscription-State: terminated;reason=timeout\r\n", "", "Catalog")
			d.sub = nil
		}
	case "MESSAGE":
		var q struct {
			CmdType, DeviceID, TeleBoot, PTZCmd string
			StartTime, EndTime, Type            string
			SN                                  uint64
		}
		if sip.XMLDecode([]byte(body), &q) != nil || !validID.MatchString(q.DeviceID) {
			d.reply(h, "400 Bad Request", "", "")
			return
		}
		if q.CmdType == "RecordInfo" {
			d.recordInfo(h, q.DeviceID, q.SN, q.StartTime, q.EndTime, q.Type)
			return
		}
		d.reply(h, "200 OK", "", "")
		d.log("收到 %s", traceCommand(q.CmdType))
		if q.CmdType == "DeviceControl" && q.PTZCmd != "" {
			d.log("收到 DeviceControl · PTZ")
		}
		payload := "<Result>OK</Result>"
		switch q.CmdType {
		case "Catalog":
			payload = catalog(d.state.Channels, "")
		case "DeviceInfo":
			payload += "<DeviceName>Owl Simulator</DeviceName><Manufacturer>GoWVP</Manufacturer><Model>GB-SIM</Model><Firmware>1.0</Firmware>"
		case "DeviceStatus":
			payload += "<Online>ONLINE</Online><Status>OK</Status><DeviceTime>" + time.Now().Format("2006-01-02T15:04:05") + "</DeviceTime><Record>OFF</Record>"
		case "ConfigDownload":
			payload += "<BasicParam><Name>Owl Simulator</Name><Expiration>3600</Expiration><HeartBeatInterval>30</HeartBeatInterval><HeartBeatCount>3</HeartBeatCount></BasicParam>"
		case "DeviceControl":
			if q.TeleBoot == "Boot" {
				d.log("远程重启 · 3 秒后重新注册")
				d.register(0)
				d.state.Registered = false
				d.expires = time.Time{}
				d.call = token()
				d.auth = ""
				d.nextRegister = time.Now().Add(3 * time.Second)
				for id, s := range d.streams {
					s.cancel()
					delete(d.streams, id)
				}
			}
			return
		default:
			return
		}
		d.sendXML("Response", q.CmdType, q.SN, q.DeviceID, payload)
	case "INVITE":
		d.invite(h, fields[1], body)
	case "ACK":
		if s := d.streams[call]; s != nil && !s.started {
			s.started = true
			d.workers.Add(1)
			go func() { defer d.workers.Done(); d.push(call, s) }()
		}
	case "INFO":
		if s := d.streams[call]; s != nil && s.playback {
			d.reply(h, "501 Not Implemented", "", "")
			d.log("Playback · 不支持暂停、倍速或跳转控制")
		} else {
			d.reply(h, "405 Method Not Allowed", "", "")
		}
	case "BYE":
		if s := d.streams[call]; s != nil {
			s.cancel()
			delete(d.streams, call)
			d.log("BYE · 停止推流")
		}
		d.reply(h, "200 OK", "", "")
	default:
		d.reply(h, "405 Method Not Allowed", "", "")
	}
}

func (d *Device) sendXML(root, cmd string, sn uint64, id, payload string) {
	msg := fmt.Sprintf("<%s><CmdType>%s</CmdType><SN>%d</SN><DeviceID>%s</DeviceID>%s</%s>", root, cmd, sn, id, payload, root)
	method, call, extra := "MESSAGE", token(), ""
	if root == "Notify" && cmd == "Catalog" {
		method = "NOTIFY"
		call = d.sub.Get("Call-ID")
		extra = fmt.Sprintf("Event: %s\r\nSubscription-State: active;expires=%d\r\n", d.sub.Get("Event"), max(1, int(time.Until(d.expires).Seconds())))
	}
	d.request(method, call, extra, msg, traceCommand(cmd))
}
func catalog(list []Channel, event string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<SumNum>%d</SumNum><DeviceList Num=\"%d\">", len(list), len(list))
	for _, ch := range list {
		status := "OFF"
		if ch.Online {
			status = "ON"
		}
		fmt.Fprintf(&b, "<Item><DeviceID>%s</DeviceID><Name>%s</Name><Manufacturer>GoWVP</Manufacturer><Model>Simulator</Model><Parental>0</Parental><RegisterWay>1</RegisterWay><Secrecy>0</Secrecy><Status>%s</Status>", ch.ID, html.EscapeString(ch.Name), status)
		if event != "" {
			fmt.Fprintf(&b, "<Event>%s</Event>", event)
		}
		b.WriteString("</Item>")
	}
	return b.String() + "</DeviceList>"
}
func (d *Device) notify(channels []Channel, event string) {
	if d.state.Registered && time.Now().Before(d.expires) {
		d.sendXML("Notify", "Catalog", uint64(d.seq+1), d.cfg.Device, catalog(channels, event))
		d.log("NOTIFY · Catalog %s", event)
	} else {
		d.log("目录已修改，等待平台查询或订阅")
	}
}
func (d *Device) Change(event, id, name string) error {
	return d.change(event, id, name, nil)
}

func (d *Device) change(event, id, name string, save func([]Channel) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	channels, ch, err := channelChange(d.state.Channels, nil, event, id, name, "")
	if err != nil {
		return err
	}
	if save != nil {
		if err := save(channels); err != nil {
			return err
		}
	}
	return d.applyChangeLocked(event, id, channels, ch)
}

// changeChannels 应用上层预计算的通道变更（含媒体源绑定）并持久化。
func (d *Device) changeChannels(event, id string, channels []Channel, ch Channel, save func([]Channel) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if save != nil {
		if err := save(channels); err != nil {
			return err
		}
	}
	return d.applyChangeLocked(event, id, channels, ch)
}

func (d *Device) applyChangeLocked(event, id string, channels []Channel, ch Channel) error {
	d.state.Channels = channels
	if event == "OFF" || event == "DEL" {
		for call, stream := range d.streams {
			if stream.channel == id {
				stream.cancel()
				delete(d.streams, call)
			}
		}
	}
	d.notify([]Channel{ch}, event)
	return nil
}

func channelChange(previous []Channel, sources []Source, event, id, name, sourceID string) ([]Channel, Channel, error) {
	name = strings.TrimSpace(name)
	sourceID = strings.TrimSpace(sourceID)
	if !validID.MatchString(id) || len(name) > 96 || ((event == "ADD" || event == "UPDATE") && name == "") {
		return nil, Channel{}, errors.New("请填写 20 位通道编号和有效名称")
	}
	channels := append([]Channel{}, previous...)
	for i, ch := range channels {
		if ch.ID != id {
			continue
		}
		switch event {
		case "DEL":
			if len(channels) == 1 {
				return nil, Channel{}, errors.New("至少保留 1 个模拟通道")
			}
			channels = slices.Delete(channels, i, i+1)
		case "ON", "OFF":
			ch.Online = event == "ON"
			channels[i] = ch
		case "UPDATE":
			ch.Name = name
			if sourceID != "" {
				if sourceIndex(sources, sourceID) < 0 {
					return nil, Channel{}, errors.New("所选媒体源不存在")
				}
				ch.SourceID = sourceID
			}
			channels[i] = ch
		default:
			return nil, Channel{}, errors.New("通道编号重复或操作无效")
		}
		return channels, ch, nil
	}
	if event != "ADD" || len(channels) >= 32 {
		return nil, Channel{}, errors.New("通道不存在或已达到 32 路上限")
	}
	if sourceID == "" {
		sourceID = pickDefaultSource(sources)
	} else if sourceIndex(sources, sourceID) < 0 {
		return nil, Channel{}, errors.New("所选媒体源不存在")
	}
	ch := Channel{ID: id, Name: name, SourceID: sourceID, Online: true}
	return append(channels, ch), ch, nil
}
