# Owl 开发约定

所有 Go 代码必须遵循项目锁定版本的 goddd 技能与六边形架构。开发前执行 `go list -m -f '{{.Dir}}' github.com/ixugo/goddd`，阅读该目录下的 `.cursor/skills/goddd/SKILL.md` 和对应 references。修改 API 时同时阅读 goddd-api-doc 技能，更新 docs/api 与 gb28181_web 的类型、调用及示例。

- HTTP 层负责绑定、鉴权和响应，业务规则放在 Core，数据库访问放在 Store，通过接口注入依赖。
- 业务处理使用 web.WrapH、指针输入和 (output, error)。返回裸实体或 web.PageOutput，禁止新增 code/data/msg 信封或业务 code。
- 返回 reason 类型错误，使用 web.Fail 或 web.AbortWithStatusJSON。以 HTTP 状态和 reason 表达错误，保留 msg 和可选 trace_id。禁止使用 200 表达失败。
- 对外时间范围参数统一推荐 start_at 和 end_at，使用 orm.Time。旧参数保留兼容并在文档标记弃用。保留已有响应时间格式和精度。无需添加 /v1。
- ZLM 等外部协议适配器保留协议必需字段，与 Owl 业务 API 分开。修改后验证正常、鉴权失败和非法参数路径，并执行相关 Go 测试与前端构建。

- 界面只保留必要的字段标签、操作、状态及反馈。不要主动添加习惯性的说明、提示或重复描述；只有安全、错误、前置条件或用户无法从界面推断的必要信息才保留文案。
