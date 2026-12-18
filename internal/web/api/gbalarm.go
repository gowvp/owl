package api

import (
	"fmt"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gowvp/owl/internal/conf"
	"github.com/gowvp/owl/internal/core/gbalarm"
	"github.com/gowvp/owl/internal/core/gbalarm/stores/gbalarmdb"
	"github.com/gowvp/owl/internal/notify"
	"github.com/gowvp/owl/pkg/gbs"
	"github.com/ixugo/goddd/pkg/web"
	"gorm.io/gorm"
)

// GBAlarmAPI 为 http 提供 GB28181 报警事件查询方法
type GBAlarmAPI struct {
	gbalarmCore gbalarm.Core
	conf        *conf.Bootstrap
}

// NewGBAlarmCore 创建报警事件领域核心，并注册 GB28181 报警事件分发函数。
// 分发函数（gbs.SetAlarmFunc，与 internal/notify 的广播注入同模式）：
// 解析国标设备编码对应的平台设备 ID（失败不阻断，DID 留空）→ 入库 gb_alarms →
// 经 WebSocket 向用户端广播报警通知（9.4「将报警信息及时分发给相应的用户终端」）。
func NewGBAlarmCore(db *gorm.DB, bc *conf.Bootstrap) gbalarm.Core {
	// 全局开关 orm.EnabledAutoMigrate 默认 false 且 owl 从未开启（既有表来自镜像内置库/
	// 历史迁移），照搬开关会让 gb_alarms 永远建不出来。此处对本核心强制迁移：
	// AutoMigrate 增量且幂等，只涉及 gb_alarms 自身，对其他表无副作用。
	store := gbalarmdb.NewDB(db).AutoMigrate(true)
	core := gbalarm.NewCore(store)

	// 报警通知策略存在 metadatas.gb_alarm_notify，默认全部通知、同类 10 秒合并、
	// 历史告警清理默认关闭（需管理员显式开启）；
	// 短 TTL 缓存（10 秒）避免每条报警都查库，前端保存后最多 10 秒生效。
	policyStore := newAlarmPolicyStore(db, 10*time.Second)
	notifier := newAlarmNotifier(policyStore.Get, notify.IPCInfo)

	// 异步入库队列：按设备上报顺序串行写库，但 SIP 回调会等待「本条已写入数据库」的确认，
	// 返回 nil 仅当数据库提交成功；写库失败/队列满/确认超时都返回错误，
	// SIP 层据此回送 Result=ERROR，设备按 9.4 重发，不会静默丢告警。
	queue := newAlarmPersistQueue(core, db, notifier, alarmQueueSize)
	setAlarmPersistQueueForShutdown(queue)
	startAlarmCleanup(core, policyStore)

	gbs.SetAlarmFunc(func(ev *gbs.AlarmEvent) error {
		if err := queue.enqueue(ev); err != nil {
			return fmt.Errorf("报警事件未保存: %w", err)
		}
		return nil
	})
	return core
}

// NewGBAlarmAPI 创建报警事件 API
func NewGBAlarmAPI(core gbalarm.Core, bc *conf.Bootstrap) GBAlarmAPI {
	return GBAlarmAPI{gbalarmCore: core, conf: bc}
}

// gbAlarmIDInput 报警事件 ID 路径参数
type gbAlarmIDInput = gbalarm.GetGBAlarmInput

// RegisterGBAlarm 注册报警事件查询接口（GB/T 28181-2022 9.4 报警事件的查询面）
func RegisterGBAlarm(g gin.IRouter, api GBAlarmAPI, handler ...gin.HandlerFunc) {
	group := g.Group("/alarms", handler...)
	group.GET("", web.WrapH(api.listGBAlarms))
	group.GET("/:id", web.WrapH(api.getGBAlarm))
}

// listGBAlarms 分页查询报警事件列表
func (a GBAlarmAPI) listGBAlarms(c *gin.Context, in *gbalarm.ListGBAlarmInput) (any, error) {
	if err := bindRange(c, &in.StartAt, &in.EndAt, false); err != nil {
		return nil, err
	}
	ctx := web.WithContext(c.Request)
	items, total, err := a.gbalarmCore.ListGBAlarms(ctx, in)
	return gin.H{"items": items, "total": total}, err
}

// getGBAlarm 获取单条报警事件详情
func (a GBAlarmAPI) getGBAlarm(c *gin.Context, in *gbAlarmIDInput) (*gbalarm.GBAlarm, error) {
	return a.gbalarmCore.GetGBAlarm(c.Request.Context(), in.ID)
}
