package gbalarm

import (
	"context"
	"log/slog"
	"time"

	"github.com/ixugo/goddd/pkg/orm"
	"github.com/ixugo/goddd/pkg/reason"
	"github.com/jinzhu/copier"
)

// GBAlarmStorer 报警事件持久化接口
type GBAlarmStorer interface {
	WithTx(orm.Tx) (GBAlarmStorer, error)
	Create(context.Context, *GBAlarm) error
	List(context.Context, *ListGBAlarmInput) ([]*GBAlarm, int64, error)
	GetByID(context.Context, int64) (*GBAlarm, error)
	// DeleteBefore 删除 created_at 早于 before 的报警记录，返回删除行数
	DeleteBefore(context.Context, time.Time) (int64, error)
}

// Storer 持久层聚合入口
type Storer interface {
	Begin() (orm.Tx, error)
	GBAlarm() GBAlarmStorer
}

// Core 报警事件领域核心
type Core struct {
	store Storer
}

// NewCore 创建领域核心
func NewCore(store Storer) Core {
	return Core{store: store}
}

// CreateGBAlarm 新增报警事件记录
func (c Core) CreateGBAlarm(ctx context.Context, in *CreateGBAlarmInput) (*GBAlarm, error) {
	var out GBAlarm
	if err := copier.Copy(&out, in); err != nil {
		slog.ErrorContext(ctx, "Copy", "err", err)
	}
	if err := c.store.GBAlarm().Create(ctx, &out); err != nil {
		return nil, reason.ErrDB.Withf("Create err[%s]", err.Error())
	}
	return &out, nil
}

// ListGBAlarms 分页查询报警事件列表
func (c Core) ListGBAlarms(ctx context.Context, in *ListGBAlarmInput) ([]*GBAlarm, int64, error) {
	items, total, err := c.store.GBAlarm().List(ctx, in)
	if err != nil {
		return nil, 0, reason.ErrDB.Withf("Find in[%+v] err[%s]", in, err.Error())
	}
	if items == nil {
		items = []*GBAlarm{}
	}
	return items, total, nil
}

// GetGBAlarm 根据 ID 查询单条报警事件
func (c Core) GetGBAlarm(ctx context.Context, id int64) (*GBAlarm, error) {
	out, err := c.store.GBAlarm().GetByID(ctx, id)
	if err != nil {
		if orm.IsErrRecordNotFound(err) {
			return nil, reason.ErrNotFound.Withf("Get id[%v] err[%s]", id, err.Error())
		}
		return nil, reason.ErrDB.Withf("Get id[%v] err[%s]", id, err.Error())
	}
	return out, nil
}

// DeleteBefore 按时间清理历史报警记录（保留策略由调用方按配置决定）
func (c Core) DeleteBefore(ctx context.Context, before time.Time) (int64, error) {
	n, err := c.store.GBAlarm().DeleteBefore(ctx, before)
	if err != nil {
		return 0, reason.ErrDB.Withf("DeleteBefore[%s] err[%s]", before.Format(time.RFC3339), err.Error())
	}
	return n, nil
}
