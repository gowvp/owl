# 无真实设备调试 GB28181：用 ProtoForge 仿真摄像头/NVR 接入 Owl

调试 GB28181 平台最麻烦的就是手里没有真机：注册不上不知道是平台配置错了还是
摄像头密码错了；想测并发回放更是没有多通道设备可用。

[ProtoForge](https://github.com/suoten/ProtoForge)（MIT 开源）是一个 Docker 化的
工业协议仿真器，内置 **GB28181 多通道 NVR / 摄像头仿真**（注册 → Catalog →
INVITE 点播 → Keepalive → 录像查询），并带实时 SIP/RTP 信令日志——每一帧 REGISTER、
MESSAGE、INVITE 都直接可见，平台侧配错了可以立刻看出是哪一条信令出了问题。

本仓库的 `docker-compose.yml` 已内置可选的 `sim` profile（不加 `--profile sim`
不会启动，不影响正常部署）。

## 1. 启动 Owl + 仿真设备

```bash
# 只启动 Owl（默认，和以前完全一样）
docker compose up -d

# Owl + ProtoForge 仿真设备一起启动
docker compose --profile sim up -d
```

ProtoForge Web 界面：`http://localhost:8000`（默认账号 `admin` / `admin`，
可通过 `PROTOFORGE_ADMIN_PASSWORD` 环境变量修改）。

## 2. 查看 Owl 的 SIP 接入信息

登录 Owl Web（`http://localhost:15123`）→ 监控 → **接入信息**，记下三个参数：

| 参数 | 示例值 |
|---|---|
| 服务器 IP | 初始化时填写的本机地址 |
| 国标 ID | `34020000002000000001` |
| 端口号 | `15060`（UDP/TCP） |
| 密码 | 初始化时设置的 SIP 注册密码 |

## 3. 在 ProtoForge 里创建 GB28181 设备

ProtoForge Web → 设备管理 → **Quick Create** → 搜索模板
`GB28181球机摄像头`（或 `NVR网络录像机` / `DVR硬盘录像机`）→ 命名 → Create & Start。

然后在设备 **Edit** 中配置 SIP 对接参数（compose 网络内直接用服务名 `gowvp`）：

| 配置项 | 值 |
|---|---|
| Upstream SIP Server Address | `gowvp`（compose 网络内服务名） |
| Upstream SIP Port | `15060` |
| Upstream SIP Server ID | Owl 接入信息里的国标 ID |
| SIP Password | Owl 的 SIP 注册密码 |
| Device National Standard Code | 设备自己的 20 位国标编码（默认 `34020000001320000001`） |

保存并启动设备，几秒内完成注册（首次 REGISTER → 401 → Digest 认证 → 200 OK）。

## 4. 验证

- **Owl 侧**：监控页出现 `ProtoForge-Camera` 通道，状态 **在线**；可直接点播/录像回放，
  NVR 模板支持多通道并发；
- **ProtoForge 侧**：调试日志页实时显示 SIP 信令（REGISTER / MESSAGE / INVITE / ACK）
  与 RTP 流参数——平台侧发起的 INVITE 点播请求逐帧可见，排查"切流误停回放"这类
  会话竞态问题时特别有用。

## 5. 常见问题

| 现象 | 原因与处理 |
|---|---|
| 注册无响应 | 确认 Owl 已完成首次初始化（Web 引导流程走完），SIP 服务在初始化后才监听 15060 |
| `403 server id mismatch` | ProtoForge 侧 Server ID 与 Owl 接入信息中的国标 ID 不一致 |
| `401` 循环 | 两边密码不一致；Owl 侧密码为空表示允许任意密码接入 |
| 收流失败/黑屏 | Owl 的媒体收流地址需可达：RTP 端口段 `20000-20100` 已在 compose 中映射 |

> 版本要求：ProtoForge 镜像需为 **2026-12-18 之后构建的 `suoten/protoforge:latest`**（含
> GB28181 REGISTER 对接修复 [3206c86](https://github.com/suoten/ProtoForge/commit/3206c86)：
> 请求行缺 `@host:port`、Digest realm/qop 处理与 compose 服务名解析——此前版本对接
> gosip/WVP 系平台会注册失败，现象为 `403 server id mismatch`）。
