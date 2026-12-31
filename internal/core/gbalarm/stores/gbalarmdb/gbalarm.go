package gbalarmdb

import (
	"context"
	"fmt"
	"time"

	"github.com/gowvp/owl/internal/core/gbalarm"
	"github.com/ixugo/goddd/pkg/orm"
	"gorm.io/gorm"
)

var _ gbalarm.GBAlarmStorer = GBAlarmDB{}

// GBAlarmDB 报警事件实体持久化实现
type GBAlarmDB struct {
	db *gorm.DB
}

// WithTx 返回使用指定事务的 Store 副本
func (d GBAlarmDB) WithTx(tx orm.Tx) (gbalarm.GBAlarmStorer, error) {
	return GBAlarmDB{db: orm.GormDB(tx)}, nil
}

// GetByID 按主键查询单条记录
func (d GBAlarmDB) GetByID(ctx context.Context, id int64) (*gbalarm.GBAlarm, error) {
	if id == 0 {
		panic("gbalarm: GetByID called with zero ID")
	}
	model := gbalarm.GBAlarm{ID: id}
	if err := d.db.WithContext(ctx).Take(&model).Error; err != nil {
		return nil, err
	}
	return &model, nil
}

// Create 创建记录
func (d GBAlarmDB) Create(ctx context.Context, model *gbalarm.GBAlarm) error {
	return d.db.WithContext(ctx).Create(model).Error
}

// List 分页查询，过滤条件从 ListGBAlarmInput 构建
func (d GBAlarmDB) List(ctx context.Context, in *gbalarm.ListGBAlarmInput) ([]*gbalarm.GBAlarm, int64, error) {
	db := d.db.Model(new(gbalarm.GBAlarm)).WithContext(ctx)
	if in.DID != "" {
		db = db.Where("did = ?", in.DID)
	}
	if in.DeviceID != "" {
		db = db.Where("device_id = ?", in.DeviceID)
	}
	if in.AlarmMethod != "" {
		db = db.Where("alarm_method = ?", in.AlarmMethod)
	}
	if in.AlarmPriority != "" {
		if in.AlarmPriority == gbalarm.PriorityUnknown {
			// unknown 表示未分级：筛选设备未填或取值不在 1~4 的记录
			db = db.Where("alarm_priority NOT IN ?", []string{"1", "2", "3", "4"})
		} else {
			db = db.Where("alarm_priority = ?", in.AlarmPriority)
		}
	}
	if !in.StartAt.IsZero() && !in.EndAt.IsZero() {
		db = db.Where("created_at >= ? AND created_at <= ?", in.StartAt.Time, in.EndAt.Time)
	}
	db = db.Order("id DESC")

	var total int64
	if err := db.Count(&total).Error; err != nil || total <= 0 {
		return nil, total, err
	}
	var out []*gbalarm.GBAlarm
	return out, total, db.Limit(in.Limit()).Offset(in.Offset()).Find(&out).Error
}

func (d GBAlarmDB) DeleteBefore(ctx context.Context, cutoff time.Time, limit int) (int64, error) {
	if limit <= 0 {
		return 0, fmt.Errorf("invalid alarm cleanup batch size")
	}
	var threshold any = cutoff
	if d.db.Dialector.Name() == "sqlite" {
		// Platform-generated CURRENT_TIMESTAMP is UTC with second resolution.
		// A matching text representation preserves exact-equality boundaries
		// and enables the created_at index (unlike wrapping the column in datetime()).
		threshold = cutoff.UTC().Format(time.DateTime)
	}
	db := d.db.WithContext(ctx)
	var ids []int64
	if err := db.Model(new(gbalarm.GBAlarm)).Where("created_at < ?", threshold).
		Order("created_at, id").Limit(limit).Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res := db.Where("id IN ? AND created_at < ?", ids, threshold).Delete(new(gbalarm.GBAlarm))
	return res.RowsAffected, res.Error
}
