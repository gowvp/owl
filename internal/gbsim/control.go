package gbsim

import (
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"html"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

// Pose is an explicitly simulated camera pose, independent of the media source.
type Pose struct {
	Pan  float64 `json:"pan"`
	Tilt float64 `json:"tilt"`
	Zoom float64 `json:"zoom"`
}
type PresetState struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Pose
}
type CruiseState struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	Points   []int  `json:"points"`
	Speed    int    `json:"speed"`
	StayTime int    `json:"stay_time"`
}
type HomeState struct {
	Enabled     int `xml:"Enabled" json:"enabled"`
	ResetTime   int `xml:"ResetTime" json:"reset_time"`
	PresetIndex int `xml:"PresetIndex" json:"preset_index"`
}
type PTZState struct {
	ChannelID string `json:"channel_id"`
	Pose
	PanSpeed     float64       `json:"pan_speed"`
	TiltSpeed    float64       `json:"tilt_speed"`
	ZoomSpeed    float64       `json:"zoom_speed"`
	Presets      []PresetState `json:"presets"`
	Cruise       []CruiseState `json:"cruise"`
	Home         HomeState     `json:"home"`
	ActiveCruise int           `json:"active_cruise"`
}
type PositionState struct {
	Longitude float64 `json:"longitude"`
	Latitude  float64 `json:"latitude"`
	Speed     float64 `json:"speed"` // km/h, the wire unit
	Direction float64 `json:"direction"`
	Altitude  float64 `json:"altitude"`
}
type BasicParameters struct {
	Name              string `json:"name"`
	Expiration        int    `json:"expiration"`
	HeartBeatInterval int    `json:"heartbeat_interval"`
	HeartBeatCount    int    `json:"heartbeat_count"`
}
type channelControl struct {
	PTZState
	presets                        map[int]PresetState
	cruises                        map[int]CruiseState
	lastTick, lastMove, nextCruise time.Time
	cruiseIndex                    int
}
type controlMessage struct {
	XMLName                                         xml.Name
	CmdType, DeviceID, TeleBoot, PTZCmd, ConfigType string
	SN                                              uint64
	Number                                          *int
	Precise                                         *struct{ Pan, Tilt, Zoom *float64 }             `xml:"PTZPreciseCtrl"`
	Home                                            *struct{ Enabled, ResetTime, PresetIndex *int } `xml:"HomePosition"`
	Params                                          struct{ PresetName, CruiseTrackName string }    `xml:"PTZCmdParams"`
	Basic                                           *basicPatch                                     `xml:"BasicParam"`
}
type basicPatch struct {
	Name                                          *string
	Expiration, HeartBeatInterval, HeartBeatCount *int
}

func defaultBasic() BasicParameters { return BasicParameters{"Owl Simulator", 3600, 30, 3} }

func (d *Device) controlFor(id string) *channelControl {
	if !slices.ContainsFunc(d.state.Channels, func(c Channel) bool { return c.ID == id && c.Online }) {
		return nil
	}
	if d.controls == nil {
		d.controls = make(map[string]*channelControl)
	}
	c := d.controls[id]
	if c == nil {
		c = &channelControl{PTZState: PTZState{ChannelID: id, Pose: Pose{Zoom: 1}}, presets: make(map[int]PresetState), cruises: make(map[int]CruiseState), lastTick: time.Now(), lastMove: time.Now()}
		d.controls[id] = c
	}
	return c
}
func (d *Device) controlSnapshot() []PTZState {
	out := make([]PTZState, 0, len(d.state.Channels))
	for _, ch := range d.state.Channels {
		c := d.controls[ch.ID]
		if c == nil {
			out = append(out, PTZState{ChannelID: ch.ID, Pose: Pose{Zoom: 1}, Presets: []PresetState{}, Cruise: []CruiseState{}})
			continue
		}
		s := c.PTZState
		s.Presets = make([]PresetState, 0, len(c.presets))
		for _, id := range slices.Sorted(maps.Keys(c.presets)) {
			s.Presets = append(s.Presets, c.presets[id])
		}
		s.Cruise = make([]CruiseState, 0, len(c.cruises))
		for _, id := range slices.Sorted(maps.Keys(c.cruises)) {
			r := c.cruises[id]
			r.Points = slices.Clone(r.Points)
			s.Cruise = append(s.Cruise, r)
		}
		out = append(out, s)
	}
	return out
}
func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func (p PositionState) valid() bool {
	return finite(p.Longitude) && p.Longitude >= -180 && p.Longitude <= 180 && finite(p.Latitude) && p.Latitude >= -90 && p.Latitude <= 90 && finite(p.Speed) && p.Speed >= 0 && p.Speed <= 1000 && finite(p.Direction) && p.Direction >= 0 && p.Direction < 360 && finite(p.Altitude) && p.Altitude >= -12000 && p.Altitude <= 100000
}
func (p PositionState) Validate() error {
	if !p.valid() {
		return fmt.Errorf("无效模拟位置")
	}
	return nil
}
func (d *Device) SetPosition(p PositionState) error {
	if err := p.Validate(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return fmt.Errorf("模拟器已停止")
	}
	d.position = p
	d.positionAt = time.Now()
	return nil
}

// advancePosition integrates explicitly configured simulated motion, not host GPS.
func (d *Device) advancePosition(now time.Time) {
	dt := now.Sub(d.positionAt).Seconds()
	d.positionAt = now
	if dt <= 0 || d.position.Speed == 0 {
		return
	}
	p := &d.position
	rad := math.Pi / 180
	distance := p.Speed / 3.6 * dt / 6371000
	lat, lon, bearing := p.Latitude*rad, p.Longitude*rad, p.Direction*rad
	nextLat := math.Asin(min(1, max(-1, math.Sin(lat)*math.Cos(distance)+math.Cos(lat)*math.Sin(distance)*math.Cos(bearing))))
	nextLon := lon + math.Atan2(math.Sin(bearing)*math.Sin(distance)*math.Cos(lat), math.Cos(distance)-math.Sin(lat)*math.Sin(nextLat))
	p.Latitude = nextLat / rad
	p.Longitude = math.Mod(nextLon/rad+540, 360) - 180
}
func (d *Device) positionXML(now time.Time) string {
	p := d.position
	return fmt.Sprintf("<Time>%s</Time>%s", protocolTime(now), positionFields(p))
}
func protocolTime(t time.Time) string {
	return t.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02T15:04:05")
}
func positionFields(p PositionState) string {
	return fmt.Sprintf("<Longitude>%.6f</Longitude><Latitude>%.6f</Latitude><Speed>%.1f</Speed><Direction>%.1f</Direction><Altitude>%.1f</Altitude>", p.Longitude, p.Latitude, p.Speed, p.Direction, p.Altitude)
}
func (c *channelControl) poseXML() string {
	return fmt.Sprintf("<Pan>%.2f</Pan><Tilt>%.2f</Tilt><Zoom>%.2f</Zoom>", c.Pan, c.Tilt, c.Zoom)
}
func (c *channelControl) stop()          { c.PanSpeed, c.TiltSpeed, c.ZoomSpeed = 0, 0, 0; c.ActiveCruise = 0 }
func (c *channelControl) setPose(p Pose) { c.stop(); c.Pose = p }
func approach(current, target, step float64) float64 {
	if math.Abs(target-current) <= step {
		return target
	}
	return current + math.Copysign(step, target-current)
}
func (c *channelControl) tick(now time.Time) {
	dt := now.Sub(c.lastTick).Seconds()
	c.lastTick = now
	if dt > 0 {
		c.Pan = math.Mod(c.Pan+c.PanSpeed*dt+360, 360)
		if c.Pan < 0 {
			c.Pan += 360
		}
		c.Tilt = min(90, max(-90, c.Tilt+c.TiltSpeed*dt))
		c.Zoom = min(30, max(1, c.Zoom+c.ZoomSpeed*dt))
	}
	if c.ActiveCruise != 0 && !now.Before(c.nextCruise) {
		route := c.cruises[c.ActiveCruise]
		if len(route.Points) == 0 {
			c.ActiveCruise = 0
			return
		}
		p, ok := c.presets[route.Points[c.cruiseIndex%len(route.Points)]]
		if !ok {
			c.ActiveCruise = 0
			return
		}
		// Move towards the current preset at the configured simulated rate.
		// Speed 1..4095 maps to 1..180 degrees/second; zoom uses a relative rate.
		step := max(1, float64(route.Speed)*180/4095) * max(0, dt)
		delta := math.Mod(p.Pan-c.Pan+540, 360) - 180
		if math.Abs(delta) <= step {
			c.Pan = p.Pan
		} else {
			c.Pan = math.Mod(c.Pan+math.Copysign(step, delta)+360, 360)
		}
		c.Tilt = approach(c.Tilt, p.Tilt, step)
		c.Zoom = approach(c.Zoom, p.Zoom, step/12)
		if c.Pose == p.Pose {
			c.cruiseIndex++
			c.nextCruise = now.Add(time.Duration(route.StayTime) * time.Second)
		}
		c.lastMove = now
	}
	if c.ActiveCruise == 0 && c.PanSpeed == 0 && c.TiltSpeed == 0 && c.ZoomSpeed == 0 && c.Home.Enabled == 1 && now.Sub(c.lastMove) >= time.Duration(c.Home.ResetTime)*time.Second {
		if p, ok := c.presets[c.Home.PresetIndex]; ok {
			c.Pose = p.Pose
			c.lastMove = now
		}
	}
}
func (d *Device) tickControl(now time.Time) {
	d.advancePosition(now)
	for _, c := range d.controls {
		c.tick(now)
	}
	d.tickSubscriptions(now)
}
func (c *channelControl) command(q controlMessage, now time.Time) bool {
	c.tick(now)
	if q.Precise != nil {
		p := q.Precise
		if p.Pan == nil || p.Tilt == nil || p.Zoom == nil || !finite(*p.Pan) || *p.Pan < 0 || *p.Pan >= 360 || !finite(*p.Tilt) || *p.Tilt < -90 || *p.Tilt > 90 || !finite(*p.Zoom) || *p.Zoom < 1 || *p.Zoom > 30 {
			return false
		}
		c.setPose(Pose{*p.Pan, *p.Tilt, *p.Zoom})
		c.lastMove = now
		return true
	}
	if q.Home != nil {
		h := q.Home
		if h.Enabled == nil || (*h.Enabled != 0 && *h.Enabled != 1) {
			return false
		}
		if *h.Enabled == 0 {
			c.Home.Enabled = 0
			return true
		}
		if h.ResetTime == nil || *h.ResetTime < 1 || *h.ResetTime > 65535 || h.PresetIndex == nil {
			return false
		}
		if _, ok := c.presets[*h.PresetIndex]; !ok {
			return false
		}
		c.Home = HomeState{*h.Enabled, *h.ResetTime, *h.PresetIndex}
		c.lastMove = now
		return true
	}
	b, e := hex.DecodeString(strings.TrimSpace(q.PTZCmd))
	if e != nil || len(b) != 8 || b[0] != 0xa5 {
		return false
	}
	var check byte
	for _, v := range b[:7] {
		check += v
	}
	if check != b[7] {
		return false
	}
	code, id, point := int(b[3]), int(b[4]), int(b[5])
	switch {
	case code < 0x40:
		if code&3 == 3 || code&12 == 12 || code&48 == 48 {
			return false
		}
		c.stop()
		c.lastMove = now
		if code&1 != 0 {
			c.PanSpeed = float64(b[4]) * 90 / 255
		}
		if code&2 != 0 {
			c.PanSpeed = -float64(b[4]) * 90 / 255
		}
		if code&4 != 0 {
			c.TiltSpeed = -float64(b[5]) * 45 / 255
		}
		if code&8 != 0 {
			c.TiltSpeed = float64(b[5]) * 45 / 255
		}
		if code&16 != 0 {
			c.ZoomSpeed = float64(b[6]>>4) / 5
		}
		if code&32 != 0 {
			c.ZoomSpeed = -float64(b[6]>>4) / 5
		}
		return true
	case code == 0x81:
		if point == 0 {
			return false
		}
		name := strings.TrimSpace(q.Params.PresetName)
		if len(name) > 96 {
			return false
		}
		if name == "" {
			name = fmt.Sprintf("预置位 %d", point)
		}
		c.presets[point] = PresetState{point, name, c.Pose}
		return true
	case code == 0x82:
		p, ok := c.presets[point]
		if !ok {
			return false
		}
		c.setPose(p.Pose)
		c.lastMove = now
		return true
	case code == 0x83:
		if _, ok := c.presets[point]; !ok {
			return false
		}
		delete(c.presets, point)
		if c.Home.PresetIndex == point {
			c.Home = HomeState{}
		}
		for k, r := range c.cruises {
			r.Points = slices.DeleteFunc(r.Points, func(v int) bool { return v == point })
			if len(r.Points) == 0 {
				delete(c.cruises, k)
				if c.ActiveCruise == k {
					c.stop()
				}
			} else {
				c.cruises[k] = r
			}
		}
		return true
	case code >= 0x84 && code <= 0x88:
		if id == 0 {
			return false
		}
		r, ok := c.cruises[id]
		if !ok {
			r = CruiseState{ID: id, Name: fmt.Sprintf("巡航 %d", id), Speed: 128, StayTime: 5}
		}
		switch code {
		case 0x84:
			if _, ok := c.presets[point]; !ok {
				return false
			}
			if !slices.Contains(r.Points, point) {
				r.Points = append(r.Points, point)
			}
			if n := strings.TrimSpace(q.Params.CruiseTrackName); n != "" && len(n) <= 96 {
				r.Name = n
			}
		case 0x85:
			if !ok {
				return false
			}
			if point == 0 {
				delete(c.cruises, id)
				if c.ActiveCruise == id {
					c.stop()
				}
				return true
			}
			r.Points = slices.DeleteFunc(r.Points, func(v int) bool { return v == point })
			if len(r.Points) == 0 {
				delete(c.cruises, id)
				if c.ActiveCruise == id {
					c.stop()
				}
				return true
			}
		case 0x86, 0x87:
			v := point | int(b[6]>>4)<<8
			if v == 0 {
				return false
			}
			if code == 0x86 {
				r.Speed = v
			} else {
				r.StayTime = v
			}
		case 0x88:
			if len(r.Points) == 0 {
				return false
			}
			c.stop()
			c.ActiveCruise = id
			c.cruiseIndex = 0
			c.nextCruise = now
		}
		c.cruises[id] = r
		return true
	}
	return false
}
func (d *Device) basicXML() string {
	b := d.basic
	return fmt.Sprintf("<BasicParam><Name>%s</Name><Expiration>%d</Expiration><HeartBeatInterval>%d</HeartBeatInterval><HeartBeatCount>%d</HeartBeatCount></BasicParam>", html.EscapeString(b.Name), b.Expiration, b.HeartBeatInterval, b.HeartBeatCount)
}
func (d *Device) updateBasic(p *basicPatch, now time.Time) bool {
	if p == nil || p.Name == nil && p.Expiration == nil && p.HeartBeatInterval == nil && p.HeartBeatCount == nil {
		return false
	}
	b := d.basic
	if p.Name != nil {
		b.Name = strings.TrimSpace(*p.Name)
		if b.Name == "" || len(b.Name) > 96 {
			return false
		}
	}
	for _, v := range []*int{p.Expiration, p.HeartBeatInterval, p.HeartBeatCount} {
		if v != nil && (*v < 1 || *v > 65535) {
			return false
		}
	}
	if p.Expiration != nil {
		b.Expiration = *p.Expiration
		d.nextRegister = now
	}
	if p.HeartBeatInterval != nil {
		b.HeartBeatInterval = *p.HeartBeatInterval
		d.nextBeat = now.Add(time.Duration(b.HeartBeatInterval) * time.Second)
	}
	if p.HeartBeatCount != nil {
		b.HeartBeatCount = *p.HeartBeatCount
	}
	d.basic = b
	return true
}
func (d *Device) controlResponse(body string) (controlMessage, string, bool) {
	var q controlMessage
	if sip.XMLDecode([]byte(body), &q) != nil {
		return q, "", false
	}
	now := time.Now()
	ok := "<Result>OK</Result>"
	bad := "<Result>ERROR</Result>"
	switch q.CmdType {
	case "DeviceConfig":
		if q.DeviceID != d.cfg.Device || !onlyBasicConfig(body) || !d.updateBasic(q.Basic, now) {
			return q, bad, true
		}
		return q, ok, true
	case "ConfigDownload":
		if q.DeviceID != d.cfg.Device || q.ConfigType != "" && q.ConfigType != "BasicParam" {
			return q, bad, true
		}
		return q, ok + d.basicXML(), true
	case "MobilePosition":
		if q.DeviceID != d.cfg.Device && d.controlFor(q.DeviceID) == nil {
			return q, bad, true
		}
		return q, ok + d.positionXML(now), true
	case "DeviceControl":
		if q.PTZCmd == "" && q.Precise == nil && q.Home == nil {
			return q, "", false
		}
		c := d.controlFor(q.DeviceID)
		if c == nil || !c.command(q, now) {
			return q, bad, true
		}
		// Continuous/binary control has SIP acknowledgement only; structured home control has application response.
		if q.Home != nil {
			return q, ok, true
		}
		return q, "", true
	case "PTZPosition", "PresetQuery", "HomePositionQuery", "CruiseTrackListQuery", "CruiseTrackQuery":
		c := d.controlFor(q.DeviceID)
		if c == nil {
			return q, bad, true
		}
		c.tick(now)
		var b strings.Builder
		switch q.CmdType {
		case "PTZPosition":
			return q, c.poseXML(), true
		case "PresetQuery":
			fmt.Fprintf(&b, "<SumNum>%d</SumNum><PresetList Num=\"%d\">", len(c.presets), len(c.presets))
			for _, k := range slices.Sorted(maps.Keys(c.presets)) {
				p := c.presets[k]
				fmt.Fprintf(&b, "<Item><PresetID>%d</PresetID><PresetName>%s</PresetName></Item>", k, html.EscapeString(p.Name))
			}
			b.WriteString("</PresetList>")
		case "HomePositionQuery":
			v := c.Home
			fmt.Fprintf(&b, "<HomePosition><Enabled>%d</Enabled><ResetTime>%d</ResetTime><PresetIndex>%d</PresetIndex></HomePosition>", v.Enabled, v.ResetTime, v.PresetIndex)
		case "CruiseTrackListQuery":
			fmt.Fprintf(&b, "<SumNum>%d</SumNum><CruiseTrackList Num=\"%d\">", len(c.cruises), len(c.cruises))
			for _, k := range slices.Sorted(maps.Keys(c.cruises)) {
				fmt.Fprintf(&b, "<CruiseTrack><Number>%d</Number><Name>%s</Name></CruiseTrack>", k, html.EscapeString(c.cruises[k].Name))
			}
			b.WriteString("</CruiseTrackList>")
		case "CruiseTrackQuery":
			if q.Number == nil {
				return q, bad, true
			}
			r, found := c.cruises[*q.Number]
			if !found {
				return q, bad, true
			}
			fmt.Fprintf(&b, "<Number>%d</Number><Name>%s</Name><SumNum>%d</SumNum><CruisePointList Num=\"%d\">", r.ID, html.EscapeString(r.Name), len(r.Points), len(r.Points))
			for _, p := range r.Points {
				fmt.Fprintf(&b, "<CruisePoint><PresetIndex>%d</PresetIndex><StayTime>%d</StayTime><Speed>%d</Speed></CruisePoint>", p, r.StayTime, r.Speed)
			}
			b.WriteString("</CruisePointList>")
		}
		return q, b.String(), true
	}
	return q, "", false
}

func (d *Device) initControl() {
	d.basic = defaultBasic()
	d.positionAt = time.Now()
	d.controls = make(map[string]*channelControl)
	d.subscriptions = make(map[string]*subscription)
}
func (d *Device) registrationTTL() int { return d.basic.Expiration }
func (d *Device) heartbeatInterval() time.Duration {
	return time.Duration(d.basic.HeartBeatInterval) * time.Second
}
func (d *Device) heartbeatLimit() int { return d.basic.HeartBeatCount }

// DeviceConfig supports only BasicParam; never acknowledge unknown/mixed
// hardware configuration blocks as applied.
func onlyBasicConfig(body string) bool {
	var x struct {
		Fields []struct{ XMLName xml.Name } `xml:",any"`
	}
	if sip.XMLDecode([]byte(body), &x) != nil {
		return false
	}
	count := 0
	for _, f := range x.Fields {
		switch f.XMLName.Local {
		case "CmdType", "SN", "DeviceID":
		case "BasicParam":
			count++
		default:
			return false
		}
	}
	return count == 1
}
