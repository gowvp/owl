package gbsim

import (
	"fmt"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/owl/pkg/gbs/sip"
)

type SubscriptionState struct {
	Kind      string    `json:"kind"`
	Target    string    `json:"target"`
	ExpiresAt time.Time `json:"expires_at"`
}
type subscription struct {
	SubscriptionState
	header   textproto.MIMEHeader
	interval time.Duration
	next     time.Time
	cseq     uint64
}

func (d *Device) resetSubscriptions() {
	clear(d.subscriptions)
	d.sub = nil
	d.expires = time.Time{}
}
func (d *Device) subscriptionSnapshot(now time.Time) []SubscriptionState {
	out := make([]SubscriptionState, 0, len(d.subscriptions))
	for _, s := range d.subscriptions {
		if now.Before(s.ExpiresAt) {
			out = append(out, s.SubscriptionState)
		}
	}
	return out
}
func (d *Device) subscribe(h textproto.MIMEHeader, body string) {
	event := strings.TrimSpace(strings.Split(h.Get("Event"), ";")[0])
	var q struct {
		CmdType, DeviceID string
		Interval          int
	}
	if body != "" && sip.XMLDecode([]byte(body), &q) != nil {
		d.reply(h, "400 Bad Request", "", "")
		return
	}
	kind := q.CmdType
	if prior := d.subscriptions[h.Get("Call-ID")]; kind == "" && prior != nil {
		kind = prior.Kind
	}
	switch {
	case strings.EqualFold(event, "Catalog"):
		if kind == "" {
			kind = "Catalog"
		}
	case strings.EqualFold(event, "MobilePosition"):
		if kind == "" {
			kind = "MobilePosition"
		}
	case strings.EqualFold(event, "PTZPosition"):
		if kind == "" {
			kind = "PTZPosition"
		}
	case strings.EqualFold(event, "presence"):
	default:
		d.reply(h, "489 Bad Event", "", "")
		return
	}
	if kind != "Catalog" && kind != "MobilePosition" && kind != "PTZPosition" {
		d.reply(h, "489 Bad Event", "", "")
		return
	}
	if !strings.EqualFold(event, "presence") && !strings.EqualFold(event, kind) {
		d.reply(h, "400 Bad Request", "", "")
		return
	}
	secs, e := strconv.Atoi(h.Get("Expires"))
	if e != nil || secs < 0 || q.Interval < 0 {
		d.reply(h, "400 Bad Request", "", "")
		return
	}
	seqFields := strings.Fields(h.Get("CSeq"))
	if len(seqFields) != 2 || seqFields[1] != "SUBSCRIBE" {
		d.reply(h, "400 Bad Request", "", "")
		return
	}
	seq, e := strconv.ParseUint(seqFields[0], 10, 32)
	if e != nil {
		d.reply(h, "400 Bad Request", "", "")
		return
	}
	call := h.Get("Call-ID")
	if d.subscriptions == nil {
		d.subscriptions = make(map[string]*subscription)
	}
	old := d.subscriptions[call]
	if old != nil {
		if old.header.Get("From") != h.Get("From") || old.header.Get("Event") != h.Get("Event") || old.Kind != kind || q.DeviceID != "" && old.Target != q.DeviceID {
			d.reply(h, "481 Call/Transaction Does Not Exist", "", "")
			return
		}
		if seq <= old.cseq {
			d.reply(h, "200 OK", fmt.Sprintf("Expires: %d\r\n", max(0, int(time.Until(old.ExpiresAt).Seconds()))), "")
			return
		}
	}
	if q.DeviceID == "" {
		if old != nil {
			q.DeviceID = old.Target
		} else {
			q.DeviceID = d.cfg.Device
		}
	}
	if kind == "PTZPosition" && d.controlFor(q.DeviceID) == nil || kind != "PTZPosition" && q.DeviceID != d.cfg.Device && d.controlFor(q.DeviceID) == nil {
		d.reply(h, "404 Not Found", "", "")
		return
	}
	if old == nil && secs == 0 {
		d.reply(h, "481 Call/Transaction Does Not Exist", "", "")
		return
	}
	if old == nil && len(d.subscriptions) >= 128 {
		d.reply(h, "503 Service Unavailable", "", "")
		return
	}
	secs = min(secs, 3600)
	if d.cfg.SubscriptionSeconds > 0 {
		secs = min(secs, d.cfg.SubscriptionSeconds)
	}
	d.reply(h, "200 OK", fmt.Sprintf("Expires: %d\r\n", secs), "")
	now := time.Now()
	interval := time.Duration(max(1, min(q.Interval, 3600))) * time.Second
	if q.Interval == 0 {
		if old != nil {
			interval = old.interval
		} else {
			interval = 5 * time.Second
		}
	}
	s := &subscription{SubscriptionState: SubscriptionState{Kind: kind, Target: q.DeviceID, ExpiresAt: now.Add(time.Duration(secs) * time.Second)}, header: h, interval: interval, cseq: seq}
	if secs == 0 {
		d.notifySubscription(s, "", "terminated;reason=deactivated")
		delete(d.subscriptions, call)
		d.syncCatalogSubscription()
		return
	}
	d.subscriptions[call] = s
	d.syncCatalogSubscription()
	d.notifySubscription(s, d.subscriptionPayload(s, now), "")
}
func (d *Device) syncCatalogSubscription() {
	d.sub = nil
	d.expires = time.Time{}
	for _, s := range d.subscriptions {
		if s.Kind == "Catalog" && s.ExpiresAt.After(d.expires) {
			d.sub = s.header
			d.expires = s.ExpiresAt
		}
	}
}
func (d *Device) subscriptionPayload(s *subscription, now time.Time) string {
	switch s.Kind {
	case "Catalog":
		return catalog(d.state.Channels, "")
	case "PTZPosition":
		if c := d.controlFor(s.Target); c != nil {
			return c.poseXML()
		}
		return ""
	case "MobilePosition":
		// 2022 uses a list; 2016 uses the original flat position fields.
		if d.cfg.Version == "2022" {
			return fmt.Sprintf("<Time>%s</Time><SumNum>1</SumNum><DeviceList Num=\"1\"><Item><DeviceID>%s</DeviceID><CaptureTime>%s</CaptureTime>%s</Item></DeviceList>", protocolTime(now), s.Target, protocolTime(now), positionFields(d.position))
		}
		return d.positionXML(now)
	}
	return ""
}
func (d *Device) notifySubscription(s *subscription, payload, state string) {
	if state == "" {
		state = fmt.Sprintf("active;expires=%d", max(1, int(time.Until(s.ExpiresAt).Seconds())))
	}
	var body string
	if payload != "" {
		body = fmt.Sprintf("<Notify><CmdType>%s</CmdType><SN>%d</SN><DeviceID>%s</DeviceID>%s</Notify>", s.Kind, d.seq+1, s.Target, payload)
	}
	d.requestWithDialog("NOTIFY", s.header.Get("Call-ID"), fmt.Sprintf("Event: %s\r\nSubscription-State: %s\r\n", s.header.Get("Event"), state), body, s.Kind, s.header)
	s.next = time.Now().Add(s.interval)
}
func (d *Device) tickSubscriptions(now time.Time) {
	if !d.state.Registered {
		return
	}
	for k, s := range d.subscriptions {
		if !now.Before(s.ExpiresAt) {
			d.notifySubscription(s, "", "terminated;reason=timeout")
			delete(d.subscriptions, k)
			continue
		}
		if s.Kind != "Catalog" && !now.Before(s.next) {
			if payload := d.subscriptionPayload(s, now); payload != "" {
				d.notifySubscription(s, payload, "")
			}
		}
	}
	d.syncCatalogSubscription()
}
