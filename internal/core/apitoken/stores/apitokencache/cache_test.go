package apitokencache_test

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/gowvp/owl/internal/core/apitoken"
	"github.com/gowvp/owl/internal/core/apitoken/stores/apitokencache"
	"github.com/gowvp/owl/internal/core/apitoken/stores/apitokendb"
	"gorm.io/gorm"
)

type legacyToken struct {
	ID         int64  `gorm:"primaryKey"`
	Name       string `gorm:"notNull;default:''"`
	Token      string `gorm:"notNull;default:''"`
	CallCount  int64  `gorm:"notNull;default:0"`
	LastUsedAt *time.Time
	CreatedAt  time.Time `gorm:"autoCreateTime"`
	RevokedAt  *time.Time
}

func (*legacyToken) TableName() string { return "api_tokens" }

func setup(t *testing.T) (*gorm.DB, *apitokendb.DB, legacyToken) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "legacy.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { conn.Close() })
	if err = db.AutoMigrate(&legacyToken{}); err != nil {
		t.Fatal(err)
	}
	past := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	old := legacyToken{Name: "existing", Token: "owl-legacy-fixture", CallCount: 73, LastUsedAt: &past, CreatedAt: past}
	if err = db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	repo, err := apitokendb.NewDB(db)
	if err != nil {
		t.Fatal(err)
	}
	return db, repo, old
}

func TestLegacyMigrationExpiryIPAndBatch(t *testing.T) {
	db, repo, old := setup(t)
	ctx := t.Context()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	cache := apitokencache.NewCache(repo)
	core := apitoken.NewCoreWithClock(cache, func() time.Time { return now })
	if !core.Validate(ctx, old.Token, netip.MustParseAddr("203.0.113.4")) {
		t.Fatal("legacy ceased working")
	}
	rows, err := core.List(ctx)
	if err != nil || len(rows) != 1 || rows[0].ExpiresAt != nil || len(rows[0].IPWhitelist) != 0 || rows[0].Expired || !rows[0].LastUsedAt.Equal(now) {
		t.Fatalf("wrong legacy row: %v %v", rows, err)
	}
	var stored legacyToken
	if err = db.Take(&stored, old.ID).Error; err != nil || stored.CallCount != 73 || !stored.LastUsedAt.Equal(*old.LastUsedAt) {
		t.Fatal("per-request DB update or legacy count changed", err)
	}
	if err = cache.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if err = db.Take(&stored, old.ID).Error; err != nil || stored.CallCount != 73 || !stored.LastUsedAt.Equal(now) {
		t.Fatal("batch did not update only last-used", err)
	}
	for _, in := range []apitoken.CreateInput{{Name: "missing"}, {ExpiresAt: now}, {ExpiresAt: now.Add(-time.Second)}, {ExpiresAt: now.Add(time.Hour), IPWhitelist: []string{"invalid"}}, {ExpiresAt: now.Add(time.Hour), IPWhitelist: []string{"fe80::1%en0"}}} {
		if _, err = core.Create(ctx, &in); err == nil {
			t.Fatal("accepted invalid token criteria", in)
		}
	}
	exp := now.Add(time.Hour)
	issued, err := core.Create(ctx, &apitoken.CreateInput{Name: "new", ExpiresAt: exp, IPWhitelist: []string{"192.0.2.129/24", "192.0.2.0/24", "::ffff:127.0.0.1", "2001:db8::123/64"}})
	if err != nil {
		t.Fatal(err)
	}
	rows, err = core.List(ctx)
	if err != nil || len(rows) != 2 || len(rows[0].IPWhitelist) != 3 || rows[0].IPWhitelist[0] != "192.0.2.0/24" || rows[0].IPWhitelist[1] != "127.0.0.1" || rows[0].IPWhitelist[2] != "2001:db8::/64" || !rows[0].ExpiresAt.Equal(exp) {
		t.Fatal("canonical whitelist/expiry not saved", rows, err)
	}
	for _, ip := range []string{"192.0.2.5", "127.0.0.1", "::ffff:127.0.0.1", "2001:db8::beef"} {
		if !core.Validate(ctx, issued.Token, netip.MustParseAddr(ip)) {
			t.Fatal("allowed IP rejected", ip)
		}
	}
	for _, ip := range []string{"192.0.3.5", "2001:db9::beef"} {
		if core.Validate(ctx, issued.Token, netip.MustParseAddr(ip)) {
			t.Fatal("outside IP accepted", ip)
		}
	}
	now = exp
	if core.Validate(ctx, issued.Token, netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("exact expiry accepted")
	}
	if err = core.Delete(ctx, issued.ID); !errors.Is(err, apitoken.ErrMustRevoke) {
		t.Fatal("delete active token did not block", err)
	}
	if err = core.Revoke(ctx, issued.ID); err != nil {
		t.Fatal(err)
	}
	if core.Validate(ctx, issued.Token, netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("revoked authorized")
	}
	if err = core.Delete(ctx, issued.ID); err != nil {
		t.Fatal(err)
	}
	if err = core.Delete(ctx, issued.ID); !errors.Is(err, apitoken.ErrNotFound) {
		t.Fatal("deleted token error", err)
	}
	// Reopen the real SQLite DB through a fresh cache; legacy remains indefinite.
	reopened := apitoken.NewCoreWithClock(apitokencache.NewCache(repo), func() time.Time { return now.AddDate(20, 0, 0) })
	if !reopened.Validate(ctx, old.Token, netip.MustParseAddr("198.51.100.4")) {
		t.Fatal("legacy expiry added on migration")
	}
}

type observeRepo struct {
	apitoken.Repository
	finds   atomic.Int64
	fail    atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (r *observeRepo) Find(ctx context.Context, key string) (apitoken.Token, error) {
	r.finds.Add(1)
	return r.Repository.Find(ctx, key)
}
func (r *observeRepo) BatchLastUsed(ctx context.Context, updates map[int64]time.Time) error {
	if r.fail.Load() {
		return errors.New("injected write failure")
	}
	if r.entered != nil {
		close(r.entered)
		select {
		case <-r.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Repository.BatchLastUsed(ctx, updates)
}

func TestCacheConcurrentRevokeAndFlushRetry(t *testing.T) {
	_, repo, old := setup(t)
	r := &observeRepo{Repository: repo}
	cache := apitokencache.NewCache(r)
	ctx := t.Context()
	ip := netip.MustParseAddr("127.0.0.1")
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			if !cache.Validate(ctx, old.Token, ip, now) {
				t.Error("valid cached token denied")
			}
		})
	}
	wg.Wait()
	if r.finds.Load() != 1 {
		t.Fatalf("cold reads %d want1", r.finds.Load())
	}
	r.fail.Store(true)
	if err := cache.Flush(ctx); err == nil {
		t.Fatal("failed write not surfaced")
	}
	r.fail.Store(false)
	r.entered = make(chan struct{})
	r.release = make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- cache.Flush(ctx) }()
	<-r.entered
	later := now.Add(time.Minute)
	if !cache.Validate(ctx, old.Token, ip, later) {
		t.Fatal("auth blocked by flush")
	}
	close(r.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.entered = nil
	r.release = nil
	rows, err := cache.List(ctx)
	if err != nil || len(rows) != 1 || !rows[0].LastUsedAt.Equal(later) {
		t.Fatal("concurrent later touch lost", rows, err)
	}
	if err = cache.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	stored, err := repo.Find(ctx, old.Token)
	if err != nil || !stored.LastUsedAt.Equal(later) {
		t.Fatal("pending retry not persisted", stored, err)
	}
	for range 64 {
		wg.Go(func() { cache.Validate(ctx, old.Token, ip, later) })
	}
	if err = cache.Revoke(ctx, old.ID, later); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	for range 64 {
		if cache.Validate(ctx, old.Token, ip, later) {
			t.Fatal("revoked cache resurrected")
		}
	}
}

func TestShutdownFlush(t *testing.T) {
	_, repo, old := setup(t)
	cache := apitokencache.NewCache(repo)
	lifetime, cancel := context.WithCancel(t.Context())
	stop := cache.Start(lifetime, time.Hour)
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	if !cache.Validate(t.Context(), old.Token, netip.MustParseAddr("127.0.0.1"), now) {
		t.Fatal("auth failed")
	}
	cancel()
	stop()
	stop()
	stored, err := repo.Find(t.Context(), old.Token)
	if err != nil || !stored.LastUsedAt.Equal(now) {
		t.Fatal("shutdown lost last-used", err)
	}
}
