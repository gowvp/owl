package apitokendb

import (
	"context"
	"errors"
	"time"

	"github.com/gowvp/owl/internal/core/apitoken"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type DB struct{ db *gorm.DB }

func NewDB(db *gorm.DB) (*DB, error) {
	// Do not log SQL arguments containing raw bearer credentials.
	db = db.Session(&gorm.Session{Logger: logger.Default.LogMode(logger.Silent)})
	if err := db.AutoMigrate(&apitoken.Token{}); err != nil {
		return nil, err
	}
	return &DB{db}, nil
}
func (d *DB) List(ctx context.Context) ([]apitoken.Token, error) {
	var rows []apitoken.Token
	err := d.db.WithContext(ctx).Order("id DESC").Find(&rows).Error
	return rows, err
}
func (d *DB) Create(ctx context.Context, t *apitoken.Token) error {
	return d.db.WithContext(ctx).Create(t).Error
}
func (d *DB) Find(ctx context.Context, token string) (apitoken.Token, error) {
	var t apitoken.Token
	err := d.db.WithContext(ctx).Where("token = ? AND revoked_at IS NULL", token).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = apitoken.ErrNotFound
	}
	return t, err
}
func (d *DB) Revoke(ctx context.Context, id int64, now time.Time) error {
	r := d.db.WithContext(ctx).Model(&apitoken.Token{}).Where("id = ? AND revoked_at IS NULL", id).UpdateColumn("revoked_at", now)
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return apitoken.ErrNotFound
	}
	return nil
}
func (d *DB) Delete(ctx context.Context, id int64) error {
	db := d.db.WithContext(ctx)
	r := db.Where("id = ? AND revoked_at IS NOT NULL", id).Delete(&apitoken.Token{})
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected != 0 {
		return nil
	}
	var n int64
	if err := db.Model(&apitoken.Token{}).Where("id = ?", id).Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return apitoken.ErrNotFound
	}
	return apitoken.ErrMustRevoke
}
func (d *DB) BatchLastUsed(ctx context.Context, updates map[int64]time.Time) error {
	if len(updates) == 0 {
		return nil
	}
	return d.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for id, at := range updates {
			if err := tx.Model(&apitoken.Token{}).Where("id = ? AND (last_used_at IS NULL OR last_used_at < ?)", id, at).UpdateColumn("last_used_at", at).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

var _ apitoken.Repository = (*DB)(nil)
