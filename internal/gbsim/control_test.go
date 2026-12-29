package gbsim

import (
	"fmt"
	"github.com/gowvp/owl/pkg/gbs"
	"net"
	"strings"
	"testing"
	"time"
)

func TestControlWire(t *testing.T) {
	c, e := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	d, e := Start(Config{Server: c.LocalAddr().String(), Platform: "34010000002000000001", Device: "34010000001110000001"})
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	const dev = "34010000001110000001"
	const ch = "34010000001320000001"
	read := func() (string, *net.UDPAddr) {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(4 * time.Second))
		b := make([]byte, 65535)
		n, a, e := c.ReadFromUDP(b)
		if e != nil {
			t.Fatal(e)
		}
		return string(b[:n]), a
	}
	reg, a := read()
	var hdr strings.Builder
	for _, l := range strings.Split(reg, "\r\n") {
		if strings.HasPrefix(l, "Call-ID:") || strings.HasPrefix(l, "CSeq:") {
			hdr.WriteString(l + "\r\n")
		}
	}
	write := func(msg string) {
		t.Helper()
		if _, e := c.WriteToUDP([]byte(msg), a); e != nil {
			t.Fatal(e)
		}
	}
	write("SIP/2.0 200 OK\r\n" + hdr.String() + "Content-Length: 0\r\n\r\n")
	seq := 0
	send := func(method, id, kind, body, extra, call string) {
		t.Helper()
		seq++
		if call == "" {
			call = fmt.Sprintf("test-%d", seq)
		}
		x := fmt.Sprintf("<%s><CmdType>%s</CmdType><SN>%d</SN><DeviceID>%s</DeviceID>%s</%s>", kind, body[:strings.Index(body, "|")], seq, id, body[strings.Index(body, "|")+1:], kind)
		write(fmt.Sprintf("%s sip:%s@127.0.0.1 SIP/2.0\r\nVia: SIP/2.0/UDP 127.0.0.1;branch=z9hG4bK%d\r\nFrom: <sip:34010000002000000001@127.0.0.1>;tag=platform\r\nTo: <sip:%s@127.0.0.1>\r\nCall-ID: %s\r\nCSeq: %d %s\r\n%sContent-Length: %d\r\n\r\n%s", method, id, seq, id, call, seq, method, extra, len(x), x))
	}
	wait := func(want ...string) string {
		t.Helper()
		for range 8 {
			s, _ := read()
			ok := true
			for _, v := range want {
				if !strings.Contains(s, v) {
					ok = false
					break
				}
			}
			if ok {
				return s
			}
		}
		t.Fatalf("did not receive %v", want)
		return ""
	}
	command := func(code string) {
		t.Helper()
		send("MESSAGE", ch, "Control", "DeviceControl|<PTZCmd>"+code+"</PTZCmd>", "", "")
		wait("SIP/2.0 200 OK")
	}
	send("MESSAGE", ch, "Control", "DeviceControl|<PTZPreciseCtrl><Pan>42</Pan><Tilt>12</Tilt><Zoom>3</Zoom></PTZPreciseCtrl>", "", "")
	wait("SIP/2.0 200 OK")
	command(gbs.FrontEndCommand(0x81, 1, 4, 0))
	send("MESSAGE", ch, "Query", "PresetQuery|", "", "")
	wait("<CmdType>PresetQuery</CmdType>", "<PresetID>4</PresetID>")
	command(gbs.FrontEndCommand(0x84, 1, 4, 0))
	send("MESSAGE", ch, "Query", "CruiseTrackQuery|<Number>1</Number>", "", "")
	wait("<CmdType>CruiseTrackQuery</CmdType>", "<PresetIndex>4</PresetIndex>")
	send("MESSAGE", ch, "Control", "DeviceControl|<HomePosition><Enabled>1</Enabled><ResetTime>1</ResetTime><PresetIndex>4</PresetIndex></HomePosition>", "", "")
	wait("<CmdType>DeviceControl</CmdType>", "<Result>OK</Result>")
	send("MESSAGE", ch, "Query", "PTZPosition|", "", "")
	wait("<CmdType>PTZPosition</CmdType>", "<Pan>42.00</Pan>", "<Zoom>3.00</Zoom>")
	send("MESSAGE", dev, "Control", "DeviceConfig|<BasicParam><Name>Updated</Name><HeartBeatInterval>5</HeartBeatInterval></BasicParam>", "", "")
	wait("<CmdType>DeviceConfig</CmdType>", "<Result>OK</Result>")
	send("MESSAGE", dev, "Query", "ConfigDownload|<ConfigType>BasicParam</ConfigType>", "", "")
	wait("<CmdType>ConfigDownload</CmdType>", "<Name>Updated</Name>", "<HeartBeatInterval>5</HeartBeatInterval>")
	send("SUBSCRIBE", dev, "Query", "MobilePosition|<Interval>1</Interval>", "Event: presence\r\nExpires: 3\r\n", "mobile")
	wait("NOTIFY", "Call-ID: mobile", "<CmdType>MobilePosition</CmdType>")
	send("SUBSCRIBE", ch, "Query", "PTZPosition|<Interval>1</Interval>", "Event: PTZPosition\r\nExpires: 3\r\n", "ptz")
	wait("NOTIFY", "Call-ID: ptz", "<CmdType>PTZPosition</CmdType>")
	wait("NOTIFY", "Call-ID: mobile", "<CmdType>MobilePosition</CmdType>")
	if err := d.SetPosition(PositionState{Longitude: 117.2, Latitude: 31.8, Altitude: 45}); err != nil {
		t.Fatal(err)
	}
	send("MESSAGE", dev, "Query", "MobilePosition|", "", "")
	wait("<CmdType>MobilePosition</CmdType>", "<Longitude>117.200000</Longitude>", "<Latitude>31.800000</Latitude>")
	send("MESSAGE", dev, "Control", "DeviceConfig|<BasicParam><Name>Should not change</Name><HeartBeatInterval>0</HeartBeatInterval></BasicParam>", "", "")
	wait("<CmdType>DeviceConfig</CmdType>", "<Result>ERROR</Result>")
	send("MESSAGE", dev, "Control", "DeviceConfig|<BasicParam><Name>Should not change</Name></BasicParam><OSDConfig/>", "", "")
	wait("<CmdType>DeviceConfig</CmdType>", "<Result>ERROR</Result>")
	send("MESSAGE", dev, "Query", "ConfigDownload|<ConfigType>BasicParam</ConfigType>", "", "")
	wait("<Name>Updated</Name>", "<HeartBeatInterval>5</HeartBeatInterval>")
	send("SUBSCRIBE", dev, "Query", "MobilePosition|<Interval>1</Interval>", "Event: presence\r\nExpires: 5\r\n", "mobile")
	wait("NOTIFY", "Call-ID: mobile", "<Longitude>117.200000</Longitude>")
	send("SUBSCRIBE", dev, "Query", "MobilePosition|", "Event: presence\r\nExpires: 0\r\n", "mobile")
	wait("NOTIFY", "Call-ID: mobile", "Subscription-State: terminated")
	wait("NOTIFY", "Call-ID: ptz", "Subscription-State: terminated")
	if len(d.State().Subscriptions) != 0 {
		t.Fatalf("active subscriptions after expiration: %+v", d.State().Subscriptions)
	}
}

func TestSimulatedPTZAndPositionMotion(t *testing.T) {
	now := time.Now()
	c := &channelControl{PTZState: PTZState{Pose: Pose{Zoom: 1}}, presets: map[int]PresetState{}, cruises: map[int]CruiseState{}, lastTick: now, lastMove: now}
	if !c.command(controlMessage{PTZCmd: gbs.FrontEndCommand(1, 255, 0, 0)}, now) {
		t.Fatal("move rejected")
	}
	c.tick(now.Add(time.Second))
	if c.Pan != 90 {
		t.Fatalf("pan %v", c.Pan)
	}
	if !c.command(controlMessage{PTZCmd: gbs.FrontEndCommand(0, 0, 0, 0)}, now.Add(time.Second)) {
		t.Fatal("stop rejected")
	}
	c.tick(now.Add(2 * time.Second))
	if c.Pan != 90 {
		t.Fatal("stop ineffective")
	}
	if !c.command(controlMessage{PTZCmd: gbs.FrontEndCommand(0x81, 1, 1, 0)}, now.Add(2*time.Second)) {
		t.Fatal("set preset")
	}
	c.setPose(Pose{Pan: 10, Zoom: 1})
	c.Home = HomeState{1, 2, 1}
	c.tick(now.Add(5 * time.Second))
	if c.Pan != 90 {
		t.Fatal("home did not return to preset")
	}
	c.setPose(Pose{Pan: 0, Zoom: 1})
	c.cruises[1] = CruiseState{ID: 1, Points: []int{1}, StayTime: 2, Speed: 4095}
	if !c.command(controlMessage{PTZCmd: gbs.FrontEndCommand(0x88, 1, 0, 0)}, now.Add(5*time.Second)) {
		t.Fatal("cruise not accepted")
	}
	c.tick(now.Add(6 * time.Second))
	if c.Pan <= 0 || c.ActiveCruise != 1 {
		t.Fatal("cruise not moving")
	}
	if c.command(controlMessage{PTZCmd: "A50F018101010000"}, now.Add(6*time.Second)) {
		t.Fatal("invalid checksum accepted")
	}
	d := &Device{}
	d.initControl()
	d.position = PositionState{Longitude: 117, Latitude: 31, Speed: 36, Direction: 90}
	d.positionAt = now
	d.advancePosition(now.Add(time.Minute))
	if d.position.Longitude <= 117 || d.position.Longitude >= 117.01 {
		t.Fatalf("position not advanced: %+v", d.position)
	}
	if (PositionState{Latitude: 91}).Validate() == nil {
		t.Fatal("bad latitude accepted")
	}
}
