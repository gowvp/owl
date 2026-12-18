# GoWVP 开发者鉴权方案指南

本文档面向系统集成开发者与前端开发者，详细介绍 GoWVP（OWL）提供的三种接口鉴权机制、设计原理、配置方式及调用示例。

首次访问先请求独立公开接口 `GET /init`。`need_init` 严格按 `Server.Username == "" || Server.Password == ""` 判定。未初始化时，响应同时提供非敏感的 `sip`（host/port/id）、`onvif`（username）、`media`（sdp_ip/type）、`firewall` 端口说明和 `notes`；不返回任何密码、API 秘钥、JWT 秘钥或媒体秘钥。已初始化时只返回 `{need_init:false}`，不公开其他配置。响应禁止缓存。`/metadatas/login_page` 只用于登录页外观；原 need_init 字段保留兼容，前端不再依赖它。状态查询失败时显示重试，不尝试自动登录。

初始化分四步：①国标信息（选填，含收流 IP）②ONVIF（选填）③防火墙与云安全组端口说明④账号、密码及确认密码（必填）。前几步不保存或发送初始化请求，返回上一步保留输入，最后才调用一次 `POST /init`。收流地址对应 `media.sdp_ip`，应为设备可达的 IPv4 或主机名，不是媒体 API 管理地址。

端口页面不展示媒体 HTTP API 与未知端口占位文字。RTSP、RTMP 优先读取已连接默认媒体节点持久化的端口；尚未取得在线节点时，ZLM 分别采用官方及 Compose 默认值 554/TCP、1935/TCP。在线节点明确关闭的端口不回退默认值；其他媒体类型不套用 ZLM 默认值。安全组仍须按实际 Docker Compose 的宿主机映射配置。

`POST /init` 使用 `/login/key` 公钥，仅将 `{username,password}` 以 UTF-8、RSA-OAEP/SHA-256 加密后放入 `data`。确认密码在浏览器校验，不上传；`sip`（host/id/password）、`onvif_password` 和 `media.sdp_ip` 为普通 JSON，部署应使用 HTTPS。RSA-2048 单块最多 190 字节，还需为后续登录的 auto_login 字段预留空间。省略可选项保留已有配置，ONVIF 密码留空也保留原值，SIP 端口沿用部署配置。

初始化在锁内再次检查账号，只有一个请求成功；重复提交返回 400（`msg` 为 `账号已初始化，请登录`），校验失败也返回 400，持久化失败返回 500 且不发布账号。前端仅在已初始化错误时重新检查初始化状态，其余参数错误保留表单。成功返回 `{msg,restart_required}`，不签发 token；网页回到登录页，由用户使用新账号登录。SIP、ONVIF 或收流 IP 变化时提示重启以完整生效。

端口说明根据当前配置推导，不能等同于实际监听或 NAT/容器映射：平台 HTTP 为 TCP，SIP 为 TCP/UDP；ZLM 将 RTP 范围首端口分配给 RTC UDP/TCP，其余为动态 RTP 接收范围；Lalmax 不沿用 ZLM 的首端口策略。RTP UDP/TCP 被动收流为设备入站到媒体节点，TCP 主动模式由媒体节点连接设备。媒体管理 HTTP 是平台到媒体节点的连接，不应因此对公网开放。ONVIF WS-Discovery UDP 3702 为局域网组播；RTSP、RTMP、Lalmax RTC 以及设备协商的动态端口无法仅从平台配置确定时明确标为需核对，不写死端口。此页面不修改防火墙、安全组或系统权限。

新安装及配置样例不再提供默认 Web 账号。已有完整凭据直接登录。登录成功仅返回 `token`、`user`，2026-11-03 移除 `reset_account` 及强制重置；设置页主动修改凭据的 `PUT /users` 保留。受保护管理接口在初始化完成前返回 409，不能通过 APISecret 或第三方鉴权绕过；不改变 SIP、ONVIF、媒体回调等协议端点的既有认证机制。

媒体回调 `/webhook/on_*` 使用启动时通过 `orm.GenerateRandomString(6)` 生成的六位随机值认证。自动下发的 ZLM/LAL 回调 URL 携带 `?owl_secret=xxxxxx`，缺失或不匹配时返回 401；重复参数也会拒绝。该值只保存在内存中，同一次运行内保持不变，重启后重新生成并随回调配置下发。`/webhook/events` 继续使用自己的 AISecret/RecvSecret 认证，不使用 `owl_secret`。

---

## 1. 鉴权方案概览

GoWVP 支持以下三种鉴权模式，三种模式在网关中间件中无缝协同、层层兜底：

| 鉴权方案 | 凭据形态 | 时效性 | 权限等级 | 核心适用场景 |
| :--- | :--- | :--- | :--- | :--- |
| **APISecret 静态秘钥** | 固定字符串 | 永久有效（直至配置变更） | 当前配置的管理员 | 外部系统集成、自动化脚本、后台监控、长期微服务通信 |
| **JWT 动态令牌** | 三段式 Base64 签名串 | 动态过期（默认3天） | 按登录身份签发 | Web 前端用户登录、管理控制台、交互式客户端 |
| **第三方 AuthURL** | 透传原始 Header/Body | 由第三方服务判定 | 由第三方服务控制 | 企业已有 SSO 单点登录、统一认证中心、集中权限网关 |

---

## 2. 鉴权流程与决策链路

当客户端向受保护接口发起请求时，中间件遵循**“静态优先、动态验签、远程兜底”**的过滤机制：

```text
客户端请求 (Header: Authorization / Query: token)
                    │
                    ▼
          提取 tokenStr (剥离可选 Bearer 前缀)
                    │
                    ▼
     [配置了 APISecret 且凭据完全匹配?]
           ├── 是 ──► 注入管理员上下文 (username=当前配置账号, role=admin) ──► 放行 (200)
           └── 否
                    │
                    ▼
     [凭据为 Bearer 前缀且 JWT 解析成功?]
           ├── 成功 ──► 注入 JWT Claims ──► 放行 (200)
           ├── 过期 ──► 直接拦截 (401 Token Expired, 要求重新登录)
           └── 失败
                    │
                    ▼
     [是否配置了第三方 AuthURL?]
           ├── 是 ──► 原样透传 Header 与 Body 至远程鉴权服务
           │           ├── 远程返回 200 ──► 放行
           │           └── 远程返回非 200 ──► 原样透传远程响应状态与内容
           └── 否 ──► 拦截 (401 身份验证失败)
```

### 关键设计优势

1. **零性能损耗**：APISecret 采用 `crypto/subtle.ConstantTimeCompare` 常数时间比对，既规避了时序侧信道攻击，又无需执行耗时的 Base64 解码与数字验签，高频 API 调用耗时仅纳秒级。
2. **长短互补**：日常开发管理使用 JWT 保证会话时效安全性；后端脚本或跨节点同步使用 APISecret，避免定时轮询刷新 Token 的复杂心跳逻辑。
3. **接口调用一致性**：无论使用哪种鉴权方式，均支持标准的 HTTP `Authorization: Bearer <token>` 头部，调用方无须更改请求头封装。

---

## 3. 方案详解与调用示例

### 方案一：APISecret 永久秘钥鉴权

适用于自动化巡检、Prometheus 指标拉取、流媒体节点纳管、外部业务系统服务端调用。

#### 1. 规约与格式
- 密钥仅允许由 **数字、大小写字母、下划线** 组成。
- 长度限制：**1 ~ 32 位**。
- 系统在每次启动时会自动校验此配置项：
  - 若配置为空，系统将自动生成 32 位无连字符 UUID，并持久化回写至 `config.toml`；
  - 若配置了非法字符或超长，系统会打印 WARN 警告日志，并自动重新生成合规的 32 位秘钥覆盖持久化。

#### 2. 配置文件 (`configs/config.toml`)
```toml
[Server.HTTP]
  # 永久 API 秘钥，替代 JWT 鉴权
  APISecret = 'my_secure_api_secret_2026'
```

#### 3. 调用方式
支持两种传参途径：
- **Header 方式（推荐）**：
  ```bash
  curl -H "Authorization: Bearer my_secure_api_secret_2026" http://127.0.0.1:15123/debug/sip/memory
  ```
- **URL Query 方式**（适合浏览器直连、播放器拉流或轻量 Webhook）：
  ```bash
  curl "http://127.0.0.1:15123/debug/sip/memory?token=my_secure_api_secret_2026"
  ```

---

### 方案二：JWT 动态令牌鉴权

适用于 Web 管理控制台、App 客户端等需要用户登录交互的场景。

#### 1. 获取令牌
调用系统登录接口获取 JWT Token：
```bash
curl -X POST http://127.0.0.1:15123/api/v1/user/login \
  -H "Content-Type: application/json" \
  -d '{"username": "admin", "password": "your_password"}'
```
响应体示例：
```json
{
  "reason": "OK",
  "msg": "success",
  "details": [],
  "trace_id": "0191e4b3-a123-74b8-8c12-3456789abcde",
  "data": {
    "token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...",
    "user": "admin"
  }
}
```

#### 2. 调用受保护接口
在请求头中携带 Token：
```bash
curl -H "Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..." http://127.0.0.1:15123/app/network/subnets
```

#### 3. 过期与鉴权失败处理
当 Token 超过签发有效期（默认 3 天）时，接口会直接返回 401 统一错误响应：
```json
{
  "reason": "ErrUnauthorizedToken",
  "msg": "请重新登录",
  "details": [],
  "trace_id": "0191e4b3-a123-74b8-8c12-3456789abcde"
}
```
若未传递凭证或凭据非法且无第三方鉴权服务兜底时，接口返回：
```json
{
  "reason": "ErrUnauthorizedToken",
  "msg": "身份验证失败",
  "details": [],
  "trace_id": "0191e4b3-a123-74b8-8c12-3456789abcde"
}
```
此时客户端需重新发起登录换取新 Token。

---

### 方案三：第三方 AuthURL 转发鉴权

适用于企业内部已有统一账号与权限体系（如 OAuth2、CAS、统一网关服务），希望将 GoWVP 的鉴权委托给自研鉴权服务。

#### 1. 配置文件 (`configs/config.toml`)
```toml
[Server.HTTP]
  # 填写第三方鉴权服务的 HTTP 地址，留空表示不启用
  AuthURL = 'http://auth.internal.company.com/verify'
```

#### 2. 工作原理
1. 当客户端发起的请求未命中 APISecret，且未通过系统原生 JWT 验签时，中间件将原始 HTTP 请求的所有 Header 与 Body 原样 POST 转发给 `AuthURL`。
2. 规则裁决：
   - 若第三方鉴权服务返回 HTTP 状态码 **`200 OK`**：GoWVP 判定鉴权通过，继续执行接口逻辑；
   - 若第三方服务返回其他状态码（如 401、403、500 等）：GoWVP 直接将该响应状态码和响应体原样输出给客户端。

---

## 4. 多语言代码集成示例

### Python
```python
import requests

# 方式一：使用 APISecret
headers = {
    "Authorization": "Bearer my_secure_api_secret_2026"
}
resp = requests.get("http://127.0.0.1:15123/app/network/subnets", headers=headers)
print(resp.json())

# 方式二：URL Query 传参
resp_query = requests.get("http://127.0.0.1:15123/app/network/subnets?token=my_secure_api_secret_2026")
print(resp_query.json())
```

### Go
```go
package main

import (
	"fmt"
	"io"
	"net/http"
)

func main() {
	client := &http.Client{}
	req, _ := http.NewRequest("GET", "http://127.0.0.1:15123/app/network/subnets", nil)
	req.Header.Set("Authorization", "Bearer my_secure_api_secret_2026")

	resp, err := client.Do(req)
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	fmt.Println(string(body))
}
```

### JavaScript / TypeScript (Fetch)
```javascript
const API_URL = "http://127.0.0.1:15123/app/network/subnets";
const API_SECRET = "my_secure_api_secret_2026";

async function fetchSubnets() {
  const response = await fetch(API_URL, {
    method: "GET",
    headers: {
      "Authorization": `Bearer ${API_SECRET}`
    }
  });
  const data = await response.json();
  console.log(data);
}
```

---

## 5. 安全最佳实践

1. **生产环境秘钥保护**：APISecret 具备全站最高管理员权限，且永不过期，严禁提交到开源仓库或前端代码中。
2. **结合 HTTPS / 反向代理**：建议在生产环境中通过 Nginx 启用 HTTPS，避免明文 HTTP 传输导致网络窃听。
3. **内外网隔离**：若对外暴露接口，建议限制 APISecret 仅在受信任的内网 IP 段使用，或在反向代理层限制特定路径。

---

## 6. 集成令牌（api_tokens）升级说明

平台集成令牌从「明文入库 + 支持 `?token=` 查询参数」升级为「仅存 SHA-256 摘要 + 只接受 `Authorization` 请求头」后，老客户端需要按以下步骤升级：

1. **升级前确认**：老版本令牌仍可在升级后继续使用——启动时会把库中明文 `token` 列回填为 `token_hash`/`token_tail` 并清空明文。
2. **改为请求头携带（必须）**：所有集成调用从 `GET /path?token=<TOKEN>` 改为 `Authorization: Bearer <TOKEN>`。查询参数不再被接受，会返回 401。
3. **观察启动日志**：迁移/建表失败会写错误日志（`API Token 表迁移失败` / `读取旧版明文 API Token 失败` / `旧版明文 API Token 迁移失败`）并在 `setupRouter` 记录 `API Token 初始化失败`。出现这些日志时旧令牌可能已无法鉴权：先修复数据库连接/表结构后重启；若仍失败，到「开发者选项」页为旧脚本重新创建令牌，并替换调用方凭证。
4. **作用域收紧**：集成令牌是非管理员身份（`is_admin=false`，不能管理令牌或执行升级接口），并按操作类别（`read`/`write`/`delete`/`action`）校验 scope；老令牌 `scopes` 为空时保持全量访问，建议逐步改为最小 scope 并重新签发。
5. **旧集成令牌无法“取回”明文**：明文只在创建响应返回一次，丢失只能作废重建。
