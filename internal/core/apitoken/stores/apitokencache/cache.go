package apitokencache

import (
	"context"
	"log/slog"
	"maps"
	"net/netip"
	"sync"
	"time"

	"github.com/gowvp/owl/internal/core/apitoken"
)

const FlushInterval = 10 * time.Minute

type Cache struct {
	repo    apitoken.Repository
	mu      sync.Mutex
	entries map[string]apitoken.Token
	pending map[int64]time.Time
	flushMu sync.Mutex
}

func NewCache(repo apitoken.Repository) *Cache {
	return &Cache{repo: repo, entries: map[string]apitoken.Token{}, pending: map[int64]time.Time{}}
}
func (c *Cache) Validate(ctx context.Context, token string, ip netip.Addr, now time.Time) bool {
	// Serialize cold fill and mutations so a revoked token cannot reappear.
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.entries[token]
	if !ok {
		var err error
		t, err = c.repo.Find(ctx, token)
		if err != nil {
			return false
		}
		c.entries[token] = t
	}
	if !t.Allows(ip, now) {
		return false
	}
	if now.After(c.pending[t.ID]) {
		c.pending[t.ID] = now
	}
	return true
}
func (c *Cache) Create(ctx context.Context, t *apitoken.Token) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.repo.Create(ctx, t); err != nil {
		return err
	}
	c.entries[t.Token] = *t
	return nil
}
func (c *Cache) List(ctx context.Context) ([]apitoken.Token, error) {
	// Prevent a flush from completing between the DB read and overlay snapshot.
	c.flushMu.Lock()
	defer c.flushMu.Unlock()
	rows, err := c.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range rows {
		if at, ok := c.pending[rows[i].ID]; ok && (rows[i].LastUsedAt == nil || at.After(*rows[i].LastUsedAt)) {
			rows[i].LastUsedAt = &at
		}
	}
	return rows, nil
}
func (c *Cache) Revoke(ctx context.Context, id int64, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.repo.Revoke(ctx, id, now); err != nil {
		return err
	}
	for key, t := range c.entries {
		if t.ID == id {
			delete(c.entries, key)
		}
	}
	return nil
}
func (c *Cache) Delete(ctx context.Context, id int64) error {
	// Serialize with any in-flight flush so a deleted ID cannot be resurrected.
	c.flushMu.Lock()
	defer c.flushMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.repo.Delete(ctx, id); err != nil {
		return err
	}
	for key, t := range c.entries {
		if t.ID == id {
			delete(c.entries, key)
		}
	}
	delete(c.pending, id)
	return nil
}
func (c *Cache) Flush(ctx context.Context) error {
	c.flushMu.Lock()
	defer c.flushMu.Unlock()
	c.mu.Lock()
	snapshot := maps.Clone(c.pending)
	c.mu.Unlock()
	if len(snapshot) == 0 {
		return nil
	}
	if err := c.repo.BatchLastUsed(ctx, snapshot); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, at := range snapshot {
		if !c.pending[id].After(at) {
			delete(c.pending, id)
		}
	}
	return nil
}

// Start installs the periodic batch worker. Cleanup stops the worker and
// performs a final bounded flush after HTTP requests have drained.
func (c *Cache) Start(parent context.Context, interval time.Duration) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				run, stop := context.WithTimeout(ctx, 15*time.Second)
				err := c.Flush(run)
				stop()
				if err != nil {
					slog.Warn("API Token last-used flush failed", "err", err)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
			run, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			// Retry transient shutdown writes within the bounded shutdown budget.
			for attempt := 0; attempt < 3; attempt++ {
				if err := c.Flush(run); err == nil {
					return
				} else {
					slog.Warn("API Token final last-used flush failed", "err", err)
				}
				if run.Err() != nil {
					return
				}
				select {
				case <-run.Done():
					return
				case <-time.After(200 * time.Millisecond):
				}
			}
		})
	}
}

var _ apitoken.Storer = (*Cache)(nil)
