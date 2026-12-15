package gbalarmdb

import (
	"github.com/gowvp/owl/internal/core/gbalarm"
	"github.com/ixugo/goddd/pkg/orm"
	"gorm.io/gorm"
)

var _ gbalarm.Storer = DB{}

// DB 报警事件持久层聚合
type DB struct {
	db *gorm.DB
}

// NewDB 创建持久层聚合实例
func NewDB(db *gorm.DB) DB {
	return DB{db: db}
}

// Begin 开启事务
func (d DB) Begin() (orm.Tx, error) {
	return orm.Begin(d.db)
}

// GBAlarm 获取报警事件实体 Store
func (d DB) GBAlarm() gbalarm.GBAlarmStorer {
	return GBAlarmDB{db: d.db}
}

// AutoMigrate 同步数据库表结构
func (d DB) AutoMigrate(ok bool) DB {
	if !ok {
		return d
	}
	if err := d.db.AutoMigrate(new(gbalarm.GBAlarm)); err != nil {
		panic(err)
	}
	return d
}
