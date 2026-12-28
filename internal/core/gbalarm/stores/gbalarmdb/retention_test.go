package gbalarmdb

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/gowvp/owl/internal/core/gbalarm"
	"gorm.io/gorm"
)

func TestPurgeExpiredSQLite(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "alarms.db")))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	store := NewDB(db).AutoMigrate(true)
	if !db.Migrator().HasIndex(new(gbalarm.GBAlarm), "idx_gb_alarms_created_at") {
		t.Fatal("missing expiry index")
	}
	core := gbalarm.NewCore(store)
	now := time.Date(2026, 12, 28, 18, 10, 11, 0, time.UTC)
	// Production stamps the platform receipt time using SQLite CURRENT_TIMESTAMP.
	// Explicit fixture strings match that UTC format rather than device alarm_time.
	for _, row := range []struct {
		id  int
		age time.Duration
	}{
		{1, 99 * 24 * time.Hour}, {2, 100 * 24 * time.Hour}, {3, 101 * 24 * time.Hour}, {4, 0}, {5, 100*24*time.Hour + time.Second},
	} {
		if err := db.Exec("INSERT INTO gb_alarms (id,alarm_time,created_at) VALUES (?,?,?)", row.id, "1990-01-01T00:00:00", now.Add(-row.age).Format(time.DateTime)).Error; err != nil {
			t.Fatal(err)
		}
	}
	// More than one batch; new arrivals and boundary rows must stay.
	for i := 10; i < 610; i++ {
		if err := db.Exec("INSERT INTO gb_alarms (id,created_at) VALUES (?,?)", i, now.Add(-101*24*time.Hour).Format(time.DateTime)).Error; err != nil {
			t.Fatal(err)
		}
	}
	n, err := core.PurgeExpired(t.Context(), now.In(time.FixedZone("fixture", 8*60*60)))
	if err != nil || n != 602 {
		t.Fatalf("deleted %d want 602 err=%v", n, err)
	}
	var ids []int64
	if err := db.Model(new(gbalarm.GBAlarm)).Order("id").Pluck("id", &ids).Error; err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ids) != "[1 2 4]" {
		t.Fatalf("remaining %v", ids)
	}
	n, err = core.PurgeExpired(t.Context(), now)
	if err != nil || n != 0 {
		t.Fatalf("not idempotent: %d %v", n, err)
	}
}
