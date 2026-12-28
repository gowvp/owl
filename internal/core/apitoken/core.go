package apitoken

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"
	"time"
)

var (
	ErrNotFound   = errors.New("令牌不存在或已作废")
	ErrMustRevoke = errors.New("请先作废令牌")
	ErrExpiry     = errors.New("请选择未来的有效期")
	ErrIP         = errors.New("IP 白名单须为合法 IP 或 CIDR")
)

type Token struct {
	ID          int64      `gorm:"primaryKey"`
	Name        string     `gorm:"column:name;notNull;default:''"`
	Token       string     `gorm:"column:token;notNull;default:''" json:"-"`
	LastUsedAt  *time.Time `gorm:"column:last_used_at"`
	CreatedAt   time.Time  `gorm:"column:created_at;autoCreateTime"`
	RevokedAt   *time.Time `gorm:"column:revoked_at"`
	ExpiresAt   *time.Time `gorm:"column:expires_at"`
	IPWhitelist []string   `gorm:"column:ip_whitelist;serializer:json"`
}

func (*Token) TableName() string { return "api_tokens" }

type Item struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Masked      string     `json:"token_masked"`
	LastUsedAt  *time.Time `json:"last_used_at"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	IPWhitelist []string   `json:"ip_whitelist"`
	Revoked     bool       `json:"revoked"`
	Expired     bool       `json:"expired"`
}
type CreateInput struct {
	Name        string    `json:"name"`
	ExpiresAt   time.Time `json:"expires_at"`
	IPWhitelist []string  `json:"ip_whitelist"`
}
type Created struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Token string `json:"token"`
}

// Repository is the persistence contract, without cache policy.
type Repository interface {
	List(context.Context) ([]Token, error)
	Create(context.Context, *Token) error
	Find(context.Context, string) (Token, error)
	Revoke(context.Context, int64, time.Time) error
	Delete(context.Context, int64) error
	BatchLastUsed(context.Context, map[int64]time.Time) error
}

// Storer is the cached business storage contract.
type Storer interface {
	List(context.Context) ([]Token, error)
	Create(context.Context, *Token) error
	Revoke(context.Context, int64, time.Time) error
	Delete(context.Context, int64) error
	Validate(context.Context, string, netip.Addr, time.Time) bool
}

type Core struct {
	store Storer
	now   func() time.Time
}

func NewCore(s Storer) Core                                { return NewCoreWithClock(s, time.Now) }
func NewCoreWithClock(s Storer, now func() time.Time) Core { return Core{s, now} }
func (c Core) List(ctx context.Context) ([]Item, error) {
	rows, err := c.store.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(rows))
	for _, r := range rows {
		masked := "****"
		if len(r.Token) > 12 {
			masked = r.Token[:8] + "****" + r.Token[len(r.Token)-4:]
		}
		out = append(out, Item{r.ID, r.Name, masked, r.LastUsedAt, r.CreatedAt, r.ExpiresAt, append([]string{}, r.IPWhitelist...), r.RevokedAt != nil, r.ExpiresAt != nil && !c.now().Before(*r.ExpiresAt)})
	}
	return out, nil
}
func (c Core) Create(ctx context.Context, in *CreateInput) (Created, error) {
	now := c.now()
	if !in.ExpiresAt.After(now) {
		return Created{}, ErrExpiry
	}
	whitelist, err := NormalizeWhitelist(in.IPWhitelist)
	if err != nil {
		return Created{}, err
	}
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return Created{}, err
	}
	expiry := in.ExpiresAt.UTC()
	t := Token{Name: in.Name, Token: "owl-" + hex.EncodeToString(b[:]), ExpiresAt: &expiry, IPWhitelist: whitelist}
	if err = c.store.Create(ctx, &t); err != nil {
		return Created{}, err
	}
	return Created{t.ID, t.Name, t.Token}, nil
}
func (c Core) Revoke(ctx context.Context, id int64) error {
	return c.store.Revoke(ctx, id, c.now().UTC())
}
func (c Core) Delete(ctx context.Context, id int64) error { return c.store.Delete(ctx, id) }
func (c Core) Validate(ctx context.Context, token string, ip netip.Addr) bool {
	return c.store != nil && strings.HasPrefix(token, "owl-") && c.store.Validate(ctx, token, ip, c.now().UTC())
}

func NormalizeWhitelist(values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		raw := strings.TrimSpace(value)
		if raw == "" {
			return nil, ErrIP
		}
		if ip, err := netip.ParseAddr(raw); err == nil && ip.Zone() == "" {
			raw = ip.Unmap().String()
		} else {
			prefix, err := netip.ParsePrefix(raw)
			if err != nil || prefix.Addr().Zone() != "" {
				return nil, ErrIP
			}
			if prefix.Addr().Is4In6() {
				if prefix.Bits() < 96 {
					return nil, ErrIP
				}
				prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
			}
			raw = prefix.Masked().String()
		}
		if !seen[raw] {
			seen[raw] = true
			out = append(out, raw)
		}
	}
	return out, nil
}

func (t Token) Allows(ip netip.Addr, now time.Time) bool {
	if t.RevokedAt != nil || t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) {
		return false
	}
	if len(t.IPWhitelist) == 0 {
		return true
	}
	if !ip.IsValid() {
		return false
	}
	ip = ip.WithZone("").Unmap()
	for _, v := range t.IPWhitelist {
		if addr, err := netip.ParseAddr(v); err == nil && addr.Unmap() == ip {
			return true
		}
		if prefix, err := netip.ParsePrefix(v); err == nil && prefix.Contains(ip) {
			return true
		}
	}
	return false
}
