package ipc

import (
	"context"
	"strings"

	"github.com/ixugo/goddd/pkg/orm"
	"github.com/ixugo/goddd/pkg/web"
)

// CatalogChange carries only fields present in a NOTIFY, never a full snapshot.
type CatalogChange struct {
	ID           string `xml:"DeviceID"`
	Event        string `xml:"Event"`
	Name         string `xml:"Name"`
	Manufacturer string `xml:"Manufacturer"`
	Model        string `xml:"Model"`
	Status       string `xml:"Status"`
	PTZ          *int   `xml:"PTZType"`
	InfoPTZ      *int   `xml:"Info>PTZType"`
}

func (m CatalogChange) apply(c *Channel) {
	event := strings.ToUpper(m.Event)
	status := event
	if event == "ADD" || event == "UPDATE" {
		if m.Name != "" {
			c.Name = m.Name
		}
		if m.Manufacturer != "" {
			c.Ext.Manufacturer = m.Manufacturer
		}
		if m.Model != "" {
			c.Ext.Model = m.Model
		}
		if m.PTZ != nil {
			c.PTZ = *m.PTZ
		} else if m.InfoPTZ != nil {
			c.PTZ = *m.InfoPTZ
		}
		status = strings.ToUpper(m.Status)
	}
	switch status {
	case "ON", "OK", "ONLINE":
		c.IsOnline = true
	case "OFF", "OFFLINE", "VLOST", "DEFECT":
		c.IsOnline = false
	}
}

func (g Adapter) ApplyCatalogChanges(deviceID string, items []CatalogChange) error {
	ctx := context.Background()
	store := g.store.Channel()
	dev, err := g.store.Device().GetByDeviceID(ctx, deviceID)
	if err != nil {
		return err
	}
	recount := false
	for _, m := range items {
		if m.ID == "" {
			continue
		}
		m.Event = strings.ToUpper(strings.TrimSpace(m.Event))
		switch m.Event {
		case "ADD", "DEL", "UPDATE", "ON", "OFF", "VLOST", "DEFECT":
		default:
			continue
		}
		ch, err := store.GetByDeviceIDAndChannelID(ctx, deviceID, m.ID)
		if err != nil && !orm.IsErrRecordNotFound(err) {
			return err
		}
		if m.Event == "DEL" {
			recount = true
			if ch != nil && err == nil {
				if err := store.Delete(ctx, ch); err != nil {
					return err
				}
			}
			continue
		}
		if err != nil {
			if m.Event != "ADD" && m.Event != "UPDATE" {
				continue
			}
			ch = &Channel{DeviceID: deviceID, ChannelID: m.ID, Type: TypeGB28181, DID: dev.ID}
			ch.ID = GenerateChannelID(ch, g.uni)
			m.apply(ch)
			if err := store.Create(ctx, ch); err != nil {
				return err
			}
			recount = true
		} else {
			if err := store.Update(ctx, ch, func(c *Channel) error { m.apply(c); return nil }); err != nil {
				return err
			}
		}
	}
	if !recount {
		return nil
	}
	filter := web.NewPagerFilterMaxSize()
	filter.Size = 1
	_, n, err := store.List(ctx, &FindChannelInput{DeviceID: deviceID, PagerFilter: filter})
	if err != nil {
		return err
	}
	return g.store.Device().Update(ctx, dev, func(d *Device) error { d.Channels = int(n); return nil })
}
