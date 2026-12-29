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
	Transport                          string // UDP or TCP SIP signaling; independent of RTP.
	Version                            string // 2011, 2016 or 2022; only the advertised X-GB-Ver changes.
}
type Channel struct {
	ID, Name string
	Online   bool
}
type State struct {
	Registered, Subscribed bool
	Channels               []Channel
	Log                    []string
	Streams                int
	PTZ                    []PTZState          `json:"ptz"`
	Position               PositionState       `json:"position"`
	Basic                  BasicParameters     `json:"basic"`
	Subscriptions          []SubscriptionState `json:"subscriptions"`
}
type Device struct {
	mu                              sync.Mutex
	cfg                             Config
	source                          *MP4
	workers                         sync.WaitGroup
	closed                          bool
	conn                            net.Conn
	sipDone                         chan struct{}
	ctx                             context.Context
	cancel                          context.CancelFunc
	registerSeq                     uint32
	registerPending                 bool
	heartbeatCall                   string
	heartbeatMisses                 int
	connectionFailed                bool
	retryDelay                      time.Duration
	state                           State
	call, tag, auth                 string
	seq                             uint32
	expires, nextRegister, nextBeat time.Time
	sub                             textproto.MIMEHeader
	streams                         map[string]*stream
	controls                        map[string]*channelControl
	subscriptions                   map[string]*subscription
	basic                           BasicParameters
	position                        PositionState
	positionAt                      time.Time
}

const defaultVersion = "2022"

// normalizeVersion keeps legacy simulator.toml files usable while rejecting
// unsupported years before opening a socket or persisting a new selection.
func (c *Config) normalizeVersion() error {
	switch c.Version {
	case "":
		c.Version = defaultVersion
	case "2011", "2016", "2022":
	default:
		return errors.New("国标协议版本仅支持 2011、2016 或 2022")
	}
	return nil
}

func (c Config) versionHeader() string {
	switch c.Version {
	case "2011":
		return "X-GB-Ver: 1.0\r\n"
	case "2016":
		return "X-GB-Ver: 2.0\r\n"
	default:
		return "X-GB-Ver: 3.0\r\n"
	}
}

var validID = regexp.MustCompile(`^[0-9]{20}$`)

func token() string { return rand.Text()[:16] }
func Start(cfg Config) (*Device, error) {
	return start(cfg, nil, nil)
}

func start(cfg Config, channels []Channel, source *MP4) (*Device, error) {
	return startAt(cfg, channels, source, PositionState{})
}

func startAt(cfg Config, channels []Channel, source *MP4, position PositionState) (*Device, error) {
	if err := cfg.normalizeVersion(); err != nil {
		return nil, err
	}
	if !validID.MatchString(cfg.Platform) || !validID.MatchString(cfg.Device) || cfg.Device == cfg.Platform {
		return nil, errors.New("平台与设备编号应为不同的 20 位数字")
	}
	if err := cfg.normalizeTransport(); err != nil {
		return nil, err
	}
	target, err := net.ResolveUDPAddr("udp4", cfg.Server)
	if err != nil || target.Port == 0 || target.IP.IsUnspecified() || target.IP.IsMulticast() {
		return nil, errors.New("请输入有效的平台 IPv4 地址和端口")
	}
	conn, err := net.DialTimeout(strings.ToLower(cfg.Transport)+"4", target.String(), 5*time.Second)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := &Device{cfg: cfg, conn: conn, sipDone: make(chan struct{}), tag: token(), call: token(), streams: make(map[string]*stream), ctx: ctx, cancel: cancel}
	d.initControl()
	d.position = position
	d.source = source
	d.state.Channels = channels
	if channels == nil {
		d.state.Channels = []Channel{{cfg.Device[:10] + "1320000001", "模拟摄像机 01", true}}
	}
	d.register(d.registrationTTL())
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
	s.PTZ = d.controlSnapshot()
	s.Position = d.position
	s.Basic = d.basic
	s.Subscriptions = d.subscriptionSnapshot(time.Now())
	return s
}

// SetSource affects new INVITEs only. Existing sessions keep their own source.
func (d *Device) SetSource(source *MP4) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.source = source
}

func (d *Device) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		<-d.sipDone
		d.workers.Wait()
		return
	}
	d.closed = true
	d.resetSubscriptions()
	if d.state.Registered && d.conn != nil {
		d.register(0)
	}
	for k, s := range d.streams {
		s.cancel()
		delete(d.streams, k)
	}
	if d.cancel != nil {
		d.cancel()
	}
	if d.conn != nil {
		d.conn.Close()
	}
	d.state.Registered = false
	d.mu.Unlock()
	<-d.sipDone
	d.workers.Wait()
	d.mu.Lock()
	d.log("模拟器已停止")
	d.mu.Unlock()
}

// run owns the connection and its framing state. Dial occurs outside the
// device lock and is canceled by Close; the old socket is never reused.
func (d *Device) run() {
	defer close(d.sipDone)
	buf := make([]byte, 65535)
	var framing sipStream
	for {
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		conn := d.conn
		if conn == nil {
			delay := d.retryDelay
			if delay == 0 {
				delay = time.Second
			}
			d.retryDelay = min(30*time.Second, delay*2)
			d.mu.Unlock()
			timer := time.NewTimer(delay)
			select {
			case <-d.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			dial := net.Dialer{Timeout: 5 * time.Second}
			next, err := dial.DialContext(d.ctx, strings.ToLower(d.cfg.Transport)+"4", d.cfg.Server)
			d.mu.Lock()
			if d.closed {
				if next != nil {
					next.Close()
				}
				d.mu.Unlock()
				return
			}
			if err != nil {
				d.log("SIP 重新连接失败，稍后重试")
				d.mu.Unlock()
				continue
			}
			d.conn = next
			framing = sipStream{}
			d.call, d.tag, d.auth = token(), token(), ""
			d.register(d.registrationTTL())
			d.log("SIP 已重新连接，正在注册")
			d.mu.Unlock()
			continue
		}
		d.mu.Unlock()
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		n, err := conn.Read(buf)
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return
		}
		if n > 0 {
			if d.cfg.Transport == "TCP" {
				framing.pending = append(framing.pending, buf[:n]...)
				for {
					raw, frameErr := framing.next()
					if frameErr != nil {
						err = frameErr
						break
					}
					if raw == "" {
						break
					}
					d.receive(raw)
				}
			} else if err == nil {
				d.receive(string(buf[:n]))
			}
		}
		var netErr net.Error
		if d.connectionFailed || (err != nil && !(errors.As(err, &netErr) && netErr.Timeout())) {
			d.disconnect()
			d.mu.Unlock()
			continue
		}
		now := time.Now()
		d.tickControl(now)
		if now.After(d.nextRegister) {
			if d.registerPending {
				d.disconnect()
				d.mu.Unlock()
				continue
			}
			d.auth = ""
			d.register(d.registrationTTL())
		}
		if d.state.Registered && now.After(d.nextBeat) {
			if d.heartbeatCall != "" {
				d.heartbeatMisses++
			}
			if d.heartbeatMisses >= d.heartbeatLimit() {
				d.disconnect()
				d.mu.Unlock()
				continue
			}
			d.heartbeatCall = token()
			body := fmt.Sprintf("<Notify><CmdType>Keepalive</CmdType><SN>%d</SN><DeviceID>%s</DeviceID><Status>OK</Status></Notify>", d.seq+1, d.cfg.Device)
			d.request("MESSAGE", d.heartbeatCall, "", body, "Keepalive")
			d.nextBeat = now.Add(d.heartbeatInterval())
		}
		d.mu.Unlock()
	}
}

// disconnect is called with mu held. Clear subscriptions and all media
// dialogs before re-registering; the platform must request a new stream.
func (d *Device) disconnect() {
	if d.conn != nil {
		_ = d.conn.Close()
		d.conn = nil
	}
	d.state.Registered = false
	d.resetSubscriptions()
	d.registerPending = false
	d.connectionFailed = false
	d.heartbeatCall = ""
	d.heartbeatMisses = 0
	for id, s := range d.streams {
		s.cancel()
		delete(d.streams, id)
	}
	d.log("SIP 连接或心跳异常，自动重新注册")
}

func (d *Device) platform() string { return "sip:" + d.cfg.Platform + "@" + d.cfg.Platform[:10] }
func (d *Device) contact() string {
	transport := ""
	if d.cfg.Transport == "TCP" {
		transport = ";transport=tcp"
	}
	return "<sip:" + d.cfg.Device + "@" + d.conn.LocalAddr().String() + transport + ">"
}

func (d *Device) register(ttl int) {
	d.nextRegister = time.Now().Add(10 * time.Second)
	d.registerSeq = d.seq + 1
	d.registerPending = ttl != 0
	purpose := "注册"
	if ttl == 0 {
		purpose = "注销"
	} else if d.auth != "" {
		purpose = "Digest"
	}
	d.request("REGISTER", d.call, fmt.Sprintf("Expires: %d\r\n", ttl)+d.auth, "", purpose)
}
func (d *Device) request(method, call, extra, body, purpose string) {
	d.requestWithDialog(method, call, extra, body, purpose, d.sub)
}
func (d *Device) requestWithDialog(method, call, extra, body, purpose string, dialog textproto.MIMEHeader) {
	d.seq++
	from := d.contact() + ";tag=" + d.tag
	to := "<" + d.platform() + ">"
	if method == "REGISTER" {
		to = d.contact()
	}
	if method == "NOTIFY" {
		from = dialog.Get("To")
		to = dialog.Get("From")
	}
	extra += d.cfg.versionHeader()
	if body != "" {
		extra += "Content-Type: Application/MANSCDP+xml\r\n"
	}
	msg := fmt.Sprintf("%s %s SIP/2.0\r\nVia: SIP/2.0/%s %s;rport;branch=z9hG4bK%s\r\nFrom: %s\r\nTo: %s\r\nContact: %s\r\nCall-ID: %s\r\nCSeq: %d %s\r\nMax-Forwards: 70\r\n%sContent-Length: %d\r\n\r\n%s", method, d.platform(), d.cfg.Transport, d.conn.LocalAddr(), token(), from, to, d.contact(), call, d.seq, method, extra, len(body), body)
	if err := d.writeSIP(msg); err != nil {
		d.connectionFailed = true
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
	msg += "Contact: " + d.contact() + "\r\n" + d.cfg.versionHeader() + extra + fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(body), body)
	if err := d.writeSIP(msg); err != nil {
		d.connectionFailed = true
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
		if call == d.heartbeatCall && fields[1] == "200" && strings.HasSuffix(h.Get("CSeq"), " MESSAGE") {
			d.heartbeatCall = ""
			d.heartbeatMisses = 0
			return
		}
		if call != d.call || h.Get("CSeq") != fmt.Sprintf("%d REGISTER", d.registerSeq) || !d.registerPending {
			return
		}
		switch fields[1] {
		case "401":
			if d.auth != "" {
				d.auth = ""
				d.connectionFailed = true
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
			d.register(d.registrationTTL())
		case "200":
			d.registerPending = false
			d.retryDelay = 0
			d.heartbeatMisses = 0
			if !d.state.Registered {
				d.nextBeat = time.Now().Add(min(15*time.Second, d.heartbeatInterval()))
			}
			d.state.Registered = true
			ttl := d.registrationTTL()
			if v, err := strconv.Atoi(h.Get("Expires")); err == nil && v > 0 {
				ttl = min(ttl, v)
			}
			d.nextRegister = time.Now().Add(time.Duration(ttl) * time.Second * 5 / 6)
		default:
			if code, err := strconv.Atoi(fields[1]); err == nil && code >= 300 {
				d.connectionFailed = true
			}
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
		d.subscribe(h, body)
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
		if ctl, payload, handled := d.controlResponse(body); handled {
			d.reply(h, "200 OK", "", "")
			d.log("收到 %s", traceCommand(ctl.CmdType))
			if payload != "" {
				d.sendXML("Response", ctl.CmdType, ctl.SN, ctl.DeviceID, payload)
			}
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
			payload += "<DeviceName>" + html.EscapeString(d.basic.Name) + "</DeviceName><Manufacturer>GoWVP</Manufacturer><Model>owl</Model><Firmware>1.0</Firmware>"
		case "DeviceStatus":
			payload += "<Online>ONLINE</Online><Status>OK</Status><DeviceTime>" + time.Now().Format("2006-01-02T15:04:05") + "</DeviceTime><Record>OFF</Record>"
		case "DeviceControl":
			if q.TeleBoot == "Boot" {
				d.log("远程重启 · 3 秒后重新注册")
				d.register(0)
				d.registerPending = false
				d.state.Registered = false
				d.resetSubscriptions()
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
			cmd, err := parsePlaybackCommand(body)
			if err == nil {
				err = s.control.apply(cmd)
			}
			if err != nil {
				d.reply(h, "400 Bad Request", "", "")
			} else {
				d.reply(h, "200 OK", "", "")
				d.log("Playback · 回放控制")
			}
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
		fmt.Fprintf(&b, "<Item><DeviceID>%s</DeviceID><Name>%s</Name><Manufacturer>GoWVP</Manufacturer><Model>owl</Model><Parental>0</Parental><RegisterWay>1</RegisterWay><Secrecy>0</Secrecy><Status>%s</Status>", ch.ID, html.EscapeString(ch.Name), status)
		if event != "" {
			fmt.Fprintf(&b, "<Event>%s</Event>", event)
		}
		b.WriteString("</Item>")
	}
	return b.String() + "</DeviceList>"
}
func (d *Device) notify(channels []Channel, event string) {
	sent := false
	for _, sub := range d.subscriptions {
		if d.state.Registered && sub.Kind == "Catalog" && time.Now().Before(sub.ExpiresAt) {
			d.notifySubscription(sub, catalog(channels, event), "")
			sent = true
		}
	}
	if sent {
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
	channels, ch, err := channelChange(d.state.Channels, event, id, name)
	if err != nil {
		return err
	}
	if save != nil {
		if err := save(channels); err != nil {
			return err
		}
	}
	d.state.Channels = channels
	if event == "DEL" {
		delete(d.controls, id)
	} else if event == "OFF" {
		if c := d.controls[id]; c != nil {
			c.stop()
		}
	}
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

func channelChange(previous []Channel, event, id, name string) ([]Channel, Channel, error) {
	name = strings.TrimSpace(name)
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
			channels[i] = ch
		default:
			return nil, Channel{}, errors.New("通道编号重复或操作无效")
		}
		return channels, ch, nil
	}
	if event != "ADD" || len(channels) >= 32 {
		return nil, Channel{}, errors.New("通道不存在或已达到 32 路上限")
	}
	ch := Channel{id, name, true}
	return append(channels, ch), ch, nil
}
