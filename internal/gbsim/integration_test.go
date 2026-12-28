package gbsim

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/ipc"
	"github.com/gowvp/owl/internal/core/ipc/stores/ipccache"
	"github.com/gowvp/owl/internal/core/ipc/stores/ipcdb"
	"github.com/gowvp/owl/internal/core/sms"

	"github.com/gowvp/owl/pkg/gbs"
	"github.com/ixugo/goddd/domain/uniqueid"
	"github.com/ixugo/goddd/domain/uniqueid/store/uniqueiddb"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestCatalogOverUDP(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sql, _ := db.DB()
	sql.SetMaxOpenConns(1)
	defer sql.Close()
	if err = db.AutoMigrate(&ipc.Device{}, &ipc.Channel{}); err != nil {
		t.Fatal(err)
	}
	cfg := conf.DefaultConfig()
	cfg.Sip = conf.SIP{ID: "34010000002000000001", Host: "127.0.0.1", Password: "test"}
	store := ipccache.NewCache(ipcdb.NewDB(db))
	uni := uniqueid.NewCore(uniqueiddb.NewDB(db).AutoMigrate(true), 5)
	srv, stop := gbs.NewServer(&cfg, ipc.NewAdapter(store, uni), sms.Core{})
	defer stop()
	const id = "34010000001110000001"
	dev, err := Start(Config{SubscriptionSeconds: 3, Server: fmt.Sprintf("127.0.0.1:%d", srv.UDPConn().LocalAddr().(*net.UDPAddr).Port), Platform: cfg.Sip.ID, Device: id, Password: cfg.Sip.Password})
	if err != nil {
		t.Fatal(err)
	}
	defer dev.Close()
	wait := func(check func() bool) {
		t.Helper()
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(40 * time.Millisecond) {
			if check() {
				return
			}
		}
		t.Fatalf("timeout: %+v", dev.State())
	}
	wait(func() bool { return dev.State().Subscribed })
	dev.mu.Lock()
	call := dev.sub.Get("Call-ID")
	dev.mu.Unlock()
	wait(func() bool {
		dev.mu.Lock()
		defer dev.mu.Unlock()
		return dev.sub.Get("Call-ID") == call && dev.sub.Get("CSeq") == "2 SUBSCRIBE"
	})
	const second = "34010000001320000002"
	change := func(event, name string, online bool) {
		t.Helper()
		if err := dev.Change(event, second, name); err != nil {
			t.Fatal(err)
		}
		wait(func() bool {
			var ch ipc.Channel
			err := db.Where("device_id=? AND channel_id=?", id, second).Take(&ch).Error
			_, cached := store.GetChannel(id, second)
			if event == "DEL" {
				return err == gorm.ErrRecordNotFound && !cached
			}
			return err == nil && cached && ch.Name == name && ch.IsOnline == online
		})
	}
	// Multiple changes can arrive before the first transaction has finished.
	for _, event := range []string{"ADD", "UPDATE", "OFF", "ON", "DEL"} {
		if err := dev.Change(event, second, "快速变化"); err != nil {
			t.Fatal(err)
		}
	}
	change("ADD", "门口 & 车库", true)
	change("UPDATE", "东门", true)
	change("OFF", "东门", false)
	change("ON", "东门", true)
	change("DEL", "东门", false)
	// A delayed ADD with the last accepted CSeq must not resurrect the channel.
	dev.mu.Lock()
	dev.seq--
	dev.notify([]Channel{{ID: second, Name: "stale", Online: true}}, "ADD")
	dev.mu.Unlock()
	wait(func() bool {
		dev.mu.Lock()
		defer dev.mu.Unlock()
		return dev.sub.Get("CSeq") == "3 SUBSCRIBE"
	})
	var count int64
	db.Model(&ipc.Channel{}).Where("device_id=? and is_online=?", id, true).Count(&count)
	if count != 1 {
		t.Fatalf("untouched online channels = %d", count)
	}

	if err := srv.TeleBoot(id); err != nil {
		t.Fatal(err)
	}
	wait(func() bool { return !dev.State().Registered })
	wait(func() bool {
		dev.mu.Lock()
		defer dev.mu.Unlock()
		return dev.state.Registered && dev.sub.Get("Call-ID") != "" && dev.sub.Get("Call-ID") != call
	})
	dev.Close()
	wait(func() bool {
		var device ipc.Device
		return db.Where("device_id=?", id).Take(&device).Error == nil && !device.IsOnline
	})
}

// Both declared protocol years register with the real Owl server, update the
// device information and publish a catalog via the same simulator behavior.
func TestSimulatorVersionRegisteredInOwl(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	sql, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sql.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sql.Close() })
	if err := db.AutoMigrate(&ipc.Device{}, &ipc.Channel{}); err != nil {
		t.Fatal(err)
	}
	cfg := conf.DefaultConfig()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	cfg.Sip = conf.SIP{Port: port, ID: "34010000002000000001", Host: "127.0.0.1", Password: "test"}
	store := ipccache.NewCache(ipcdb.NewDB(db))
	uni := uniqueid.NewCore(uniqueiddb.NewDB(db).AutoMigrate(true), 5)
	// One platform instance avoids unrelated global SIP server teardown races
	// while registering each version as a distinct online device.
	srv, stop := gbs.NewServer(&cfg, ipc.NewAdapter(store, uni), sms.Core{})
	t.Cleanup(stop)
	for i, tc := range []struct{ version, transport string }{{"2022", "UDP"}, {"2016", "UDP"}, {"2011", "UDP"}, {"2022", "TCP"}, {"2016", "TCP"}, {"2011", "TCP"}} {
		version := tc.version
		t.Run(version+"/"+tc.transport, func(t *testing.T) {
			prefix := fmt.Sprintf("340100%04d", i)
			id := prefix + "1110000001"
			dev, err := Start(Config{Version: version, Transport: tc.transport, Server: fmt.Sprintf("127.0.0.1:%d", srv.UDPConn().LocalAddr().(*net.UDPAddr).Port), Platform: cfg.Sip.ID, Device: id, Password: cfg.Sip.Password})
			if err != nil {
				t.Fatal(err)
			}
			defer dev.Close()
			for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(40 * time.Millisecond) {
				var device ipc.Device
				var channel ipc.Channel
				if db.Where("device_id=?", id).Take(&device).Error == nil && db.Where("device_id=?", id).Take(&channel).Error == nil &&
					device.IsOnline && device.Transport == strings.ToLower(tc.transport) && device.Ext.GBVersion == version && device.Ext.Manufacturer == "GoWVP" && device.Ext.Model == "owl" &&
					channel.Ext.Manufacturer == "GoWVP" && channel.Ext.Model == "owl" {
					t.Logf("registered %s/GoWVP/owl; catalog channel metadata matches", version)
					dev.Close()
					for until := time.Now().Add(3 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
						if db.Where("device_id=?", id).Take(&device).Error == nil && !device.IsOnline {
							return
						}
					}
					t.Fatal("device did not unregister")
				}
			}
			var device ipc.Device
			var channel ipc.Channel
			_ = db.Where("device_id=?", id).Take(&device).Error
			_ = db.Where("device_id=?", id).Take(&channel).Error
			t.Fatalf("version/identity mismatch: online=%v device=%+v channel=%+v state=%+v", device.IsOnline, device.Ext, channel.Ext, dev.State())
		})
	}
}
