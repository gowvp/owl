package gbs

import (
	"context"
	"encoding/xml"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/pkg/gbs/sip"
)

// Registration owns the dialog. Keep a snapshot of the transport so renewal
// never switches to a different registration's connection or remote address.
type catalogDialog struct {
	conn                sip.Connection
	source              net.Addr
	to                  *sip.Address
	cancel              context.CancelFunc
	call, local, remote string
	seq, received       uint32
	expires             time.Time
	terminated          chan struct{}
}

func (d *catalogDialog) To() *sip.Address     { return d.to.Clone() }
func (d *catalogDialog) Conn() sip.Connection { return d.conn }
func (d *catalogDialog) Source() net.Addr     { return d.source }

func (d *Device) stopCatalog() {
	d.catalogMu.Lock()
	defer d.catalogMu.Unlock()
	if d.subscription != nil {
		d.subscription.cancel()
		d.subscription = nil
	}
}

func (g *GB28181API) subscribeCatalog(c *sip.Context) {
	dev, ok := g.svr.memoryStorer.Load(c.DeviceID)
	if !ok || g.catalogCtx == nil {
		return
	}
	dev.catalogMu.Lock()
	defer dev.catalogMu.Unlock()
	if !dev.IsOnline || dev.Source() == nil || dev.Source().String() != c.Source.String() || dev.Conn() != c.Request.GetConnection() {
		return
	}
	if old := dev.subscription; old != nil {
		if old.source.String() == c.Source.String() && old.conn == c.Request.GetConnection() && time.Now().Before(old.expires) {
			return
		}
		old.cancel()
	}
	ctx, cancel := context.WithCancel(g.catalogCtx)
	d := &catalogDialog{conn: c.Request.GetConnection(), source: c.Source, to: c.To.Clone(), cancel: cancel, terminated: make(chan struct{}, 1)}
	dev.subscription = d
	go g.runSubscription(ctx, c.DeviceID, dev, d)
}

func (g *GB28181API) runSubscription(ctx context.Context, id string, dev *Device, d *catalogDialog) {
	defer d.cancel()
	delay := time.Duration(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.terminated:
			delay = 5 * time.Second
			continue
		case <-time.After(delay):
		}
		dev.catalogMu.Lock()
		current, present := g.svr.memoryStorer.Load(id)
		if ctx.Err() != nil || dev.subscription != d || !present || current != dev {
			dev.catalogMu.Unlock()
			return
		}
		if !time.Now().Before(d.expires) {
			d.call, d.local, d.remote = sip.RandString(24), sip.RandString(12), ""
			d.seq, d.received = 0, 0
		}
		d.seq++
		var request *sip.Request
		tx, err := g.svr.wrapRequest(d, sip.MethodSubscribe, &sip.ContentTypeXML, sip.GetCatalogXML(id), func(r *sip.Request) {
			request = r
			call, _ := r.CallID()
			*call = sip.CallID(d.call)
			seq, _ := r.CSeq()
			seq.SeqNo = d.seq
			from, _ := r.From()
			from.Params = sip.NewParams().Add("tag", sip.String{Str: d.local})
			to, _ := r.To()
			to.Params = sip.NewParams()
			if d.remote != "" {
				to.Params.Add("tag", sip.String{Str: d.remote})
			}
			r.AppendHeader(&sip.GenericHeader{HeaderName: "Event", Contents: "Catalog"})
			r.AppendHeader(&sip.GenericHeader{HeaderName: "Expires", Contents: "3600"})
		})
		dev.catalogMu.Unlock()
		var response *sip.Response
		if err == nil {
			wait, cancel := context.WithTimeout(ctx, 8*time.Second)
			response, err = tx.WaitResponse(wait, request, 2*time.Second)
			cancel()
		}
		if ctx.Err() != nil {
			return
		}
		delay = time.Minute
		dev.catalogMu.Lock()
		if d.seq == 0 {
			dev.catalogMu.Unlock()
			continue
		}
		if err == nil && response != nil && response.StatusCode() >= 200 && response.StatusCode() < 300 {
			seconds := 3600
			if h := response.GetHeaders("Expires"); len(h) > 0 {
				_, v, _ := strings.Cut(h[0].String(), ":")
				if n, e := strconv.Atoi(strings.TrimSpace(v)); e == nil && n >= 0 {
					seconds = min(n, 3600)
				}
			}
			if to, ok := response.To(); ok && to.Params != nil {
				if t, ok := to.Params.Get("tag"); ok && t != nil {
					d.remote = t.String()
				}
			}
			d.expires = time.Now().Add(time.Duration(seconds) * time.Second)
			if seconds > 0 {
				delay = time.Duration(seconds) * time.Second * 4 / 5
			}
		} else if response != nil {
			if response.StatusCode() == 481 {
				d.expires = time.Time{}
				delay = 5 * time.Second
			}
			if response.StatusCode() == 405 || response.StatusCode() == 489 || response.StatusCode() == 501 {
				delay = time.Hour
			}
			slog.Debug("目录订阅未成功", "device", id, "status", response.StatusCode())
		}
		dev.catalogMu.Unlock()
	}
}

type catalogNotice struct {
	XMLName  xml.Name            `xml:"Notify"`
	DeviceID string              `xml:"DeviceID"`
	Items    []ipc.CatalogChange `xml:"DeviceList>Item"`
}

func (g *GB28181API) notifyCatalog(c *sip.Context) {
	dev, ok := g.svr.memoryStorer.Load(c.DeviceID)
	if !ok {
		c.String(481, "No subscription")
		return
	}
	dev.catalogMu.Lock()
	defer dev.catalogMu.Unlock()
	d := dev.subscription
	call, hasCall := c.Request.CallID()
	seq, hasSeq := c.Request.CSeq()
	event, _, _ := strings.Cut(c.GetHeader("Event"), ";")
	if d == nil || d.call == "" || !hasCall || string(*call) != d.call || !hasSeq || d.source.String() != c.Source.String() || d.conn != c.Request.GetConnection() || !strings.EqualFold(strings.TrimSpace(event), "Catalog") {
		c.String(481, "No subscription")
		return
	}
	if to, ok := c.Request.To(); ok && to.Params != nil {
		if tag, ok := to.Params.Get("tag"); ok && tag != nil && tag.String() != d.local {
			c.String(481, "Invalid dialog")
			return
		}
	}
	if from, ok := c.Request.From(); ok && from.Params != nil && d.remote != "" {
		if tag, ok := from.Params.Get("tag"); ok && tag != nil && tag.String() != d.remote {
			c.String(481, "Invalid dialog")
			return
		}
	}
	if seq.SeqNo <= d.received && d.received != 0 {
		c.String(200, "OK")
		return
	}
	if strings.HasPrefix(strings.ToLower(c.GetHeader("Subscription-State")), "terminated") {
		d.expires = time.Time{}
		d.seq = 0
		d.call = ""
		select {
		case d.terminated <- struct{}{}:
		default:
		}
	} else {
		var msg catalogNotice
		if sip.XMLDecode(c.Request.Body(), &msg) != nil || msg.DeviceID != c.DeviceID {
			c.String(400, "Invalid Catalog")
			return
		}
		if err := g.core.ApplyCatalogChanges(c.DeviceID, msg.Items); err != nil {
			slog.Warn("目录增量更新失败", "device", c.DeviceID, "err", err)
			c.String(500, "Catalog update failed")
			return
		}

	}
	d.received = seq.SeqNo
	c.String(200, "OK")
}
