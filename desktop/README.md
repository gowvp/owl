# Owl 桌面版

桌面端使用 Wails 3，入口为 `cmd/desktop/main.go`。默认窗口直接访问进程自身的 HTTP 服务
`http://127.0.0.1:15123/web/`；也可在原生「设置 → 服务端连接…」选择远程服务，直接加载该服务的网页、API 和 WebSocket。
macOS 窗口使用透明原生标题栏，Web 页面背景延伸到标题区，保留左上角交通灯和顶部拖动区域。
Windows 任务栏托盘、macOS 顶部状态栏菜单为「打开桌面端」「打开网页端」「退出」；关闭窗口仅隐藏（Linux 关闭窗口退出）。

## 服务端连接设置

点击登录标题右侧齿轮，在用户名上方填写服务端地址，留空或点击「本机」可切回内置服务。切换地址会重启桌面端，并由目标服务的登录页面完成认证。登录成功才将连接方式与地址保存到独立的 `configs/desktop.json`，下次启动直接加载。该文件不存密码或令牌。首次初始化和连接异常时也可从设置菜单切换服务。

在桌面窗口的原生菜单「设置 → 服务端连接…」打开设置（macOS：Command + ,；Windows/Linux：Ctrl + ,）。

- **本机服务**（默认）：启动内置 Owl 和 ZLMediaKit，支持本机及局域网浏览器访问，保留内置 libmpv 播放能力。
- **远程服务**：输入已经部署的 Owl 服务端地址，如 `http://192.168.1.10:15123` 或 `https://owl.example.com`。外网连接建议使用有效证书的 HTTPS。直接加载该服务的 `/web/`，无需启动本机 Owl、ZLM、AI 或占用本机服务端口。登录、设备和录像都属于目标服务；远程网页通过仅授权当前服务器源的本机播放桥使用内置 libmpv，不获得本机升级或设置权限。
- 保存后自动退出并重新启动桌面端。切换到远程服务会停止本机服务及其客户端连接，但不删除任何本机配置、数据库或录像。连接设置独立持久化在数据目录的 `configs/desktop.json`，升级时保留。
- 即使远程服务不可达，仍能从原生菜单切换地址。如果本机服务启动失败（例如端口被占用），桌面端直接显示连接设置，允许切换到远程服务。托盘的「打开网页端」打开当前连接的服务。

## 构建

安装 Go（版本见根目录 go.mod）、Python 3.12+、Git、curl；安装打包工具：
```sh
python -m pip install Pillow lief==0.17.6
python desktop/build.py
```

原生构建建议在相应系统执行。Linux 需要 GTK3、WebKitGTK 4.1 开发库
（Ubuntu 24.04：`sudo apt install libgtk-3-dev libwebkit2gtk-4.1-dev`）。
Windows 运行需要系统 WebView2 Runtime；macOS 需要 Apple Silicon，原生打包需要 Xcode Command Line Tools。
可通过 `--goos windows --goarch amd64` / `--goos linux --goarch amd64` /
`--goos linux --goarch arm64` / `--goos darwin --goarch arm64` 构建目标；
跨平台 Linux 构建采用 Wails 的可选 purego 后端，发布 CI 使用原生构建。macOS DMG 打包必须在 macOS 构建机上执行（使用系统 hdiutil）。
Linux 交叉编译或本机测试可用 `--purego`，运行时仍需要 GTK3、WebKitGTK 4.1（例如 Ubuntu/Debian 的 `libwebkit2gtk-4.1-0`）。

产物位于 `build/desktop/`。Windows 解压后运行 `owl.exe`；Linux 解压运行 `./owl`；
macOS 打开 `owl-desktop-darwin-arm64.dmg`，将 `owl.app` 拖至 Applications 后运行（本地构建为 ad-hoc 签名，公开分发如需公证应使用自己的开发者证书）。

### 前端及 ZLMediaKit 来源

- Web：直接从 [gb28181_web Release](https://github.com/gowvp/gb28181_web/releases) 下载 `www.zip`，校验 SHA256，原样解压到包内 `www/`。无需 Node.js、Yarn、npm 或重新编译前端；`--web-tag` 可指定发布标签。
  桌面专用的原生播放器适配器由 Wails 注入窗口，不修改 Release 中的 HTML、JS 或 CSS 文件。普通浏览器完全使用原版 Web 页面。
- Linux amd64/arm64：下载 [BenLocal/ZLMediaKit-Build](https://github.com/BenLocal/ZLMediaKit-Build/releases)
  发布的 master noffmpeg 预编译包，避免运行时依赖旧版本 libav*；可用 `--zlm-release-tag` 固定版本。
- Windows amd64、macOS arm64：优先使用 [ZLMediaKit 官方 Actions](https://github.com/ZLMediaKit/ZLMediaKit/actions)
  的 Windows / macOS master 已编译产物。设置 `ZLM_ARTIFACT_TOKEN`（对公开上游有 Actions 读取权限的 token）
  可直接下载；不设置时通过 nightly.link 下载同一产物并校验官方 SHA256。可用 `--zlm-artifact-id` 固定仍未过期的下载 ID。
  GitHub Actions 产物会过期；不使用 PR 产物。
- 若已有可信预编译包，可使用 `--zlm-archive path/to/archive.zip --zlm-sha256 <SHA256>`，
  不需要下载 ZLM，也不会编译 ZLM。包内必须包含唯一、架构正确且第三方依赖静态链接的 `MediaServer[.exe]`。

所有自动下载都校验 GitHub 提供的 SHA256，打包会检查 ZLM 二进制架构和第三方静态依赖（仅允许系统基础库及微软 VC 运行库）；不会打包 ZLM 的第三方动态库，也绝不编译 ZLM 源码。Windows 官方 ZLM 的 VC14 C++ 运行库由构建机 Visual Studio 的 x64 Redistributable CRT 目录提取所需 DLL 并随包分发，用户无需安装 VC 运行库；其他构建机可通过 `OWL_MSVC_REDIST_DIR` 指定官方 x64 CRT 目录。原生构建会执行 `MediaServer -v`
确认依赖可加载；发布 CI 还会启动临时 Owl 与 ZLM 实例检查 `/health`、`/web/`，并验证父进程强制退出后的子进程清理。构建日志记录实际下载来源。必要的授权声明嵌入可执行文件，执行 `owl --notices` 查看，或 `owl.exe --notices notices.txt` 导出；发行包不再单独包含 README、LICENSE、licenses 目录或 sources.json。Windows 图标嵌入 PE 资源，托盘图标嵌入可执行文件，不另设 icon.png。不会提交 ZLM 二进制。发布工作流自动构建四种架构，
可在 Actions 手动触发构建，选择 `macos` 仅重建 macOS，选择 `windows` 仅重建 Windows，或选择 `windows-macos` 仅重建这两个平台，填写已有 Release 标签可补齐失败的发行包（不修改 Git 标签）；可选仓库 secret `ZLM_ARTIFACT_TOKEN` 用于直接取得官方二进制。

## 数据目录与运行

Windows 和 Linux 使用便携模式，配置、数据库、录像、日志及 WebView 数据均保存在可执行文件所在目录。运行目录不受启动时的当前工作目录影响。macOS 使用签名后的 `owl.app` 应用包，数据放在包外：

- Windows：`owl.exe` 同目录
- Linux：`owl` 同目录
- macOS：`~/Library/Application Support/Owl`

便携目录需要可写权限。自动升级仅替换可执行文件和 `www/`、`zlm/`、`player/`、`analysis/` 运行资源，不替换 `configs/`、`media/`、`logs/`、`webview/`。
旧版 Windows/Linux 数据目录不会删除或移动。原地自动升级时，如果新目录尚无 `configs/`，会先安全复制旧系统用户目录中的 `configs/`（含默认数据库、录像），保留原始文件；全新解压的独立实例不自动导入旧数据。如需手动迁移，请退出旧版，将原 `%APPDATA%\Owl\configs`（Windows）或 `${XDG_CONFIG_HOME:-$HOME/.config}/Owl/configs`（Linux）复制到新程序目录，避免覆盖已有配置。

首次以本机服务模式成功初始化配置时，自动在上述数据目录下创建 `configs/config.toml` 与 `configs/zlm.ini`，同目录保留 SQLite、录像等数据。Windows/Linux 在解压目录查看 `configs/`，macOS 不写入 `owl.app` 内部，避免破坏应用包签名（签名会校验包内代码和资源）及升级时丢失数据；远程服务模式不启动本机服务，因此首次使用远程模式不生成本机服务配置。
浏览器访问本机 `http://127.0.0.1:15123/web/`，局域网其他设备访问 `http://<运行 Owl 的电脑 IP>:15123/web/`（需允许 HTTP/SIP/媒体所需端口通过系统防火墙，仍须登录 Owl）。托盘「打开网页端」使用系统默认浏览器。普通网页没有桌面原生播放器权限。
默认 Owl HTTP 15123、SIP 15060、ZLM HTTP 18080、RTSP 18554、RTMP 1935、RTP 20000–20100。
首次使用前端初始化界面设置账户及设备接入地址；局域网设备接入需要正确设置媒体 SDP IP 与本机防火墙。
修改 ZLM HTTP 端口时需要在两个配置文件中同步修改后重启。已有配置不会被覆盖。
应用日志见 `desktop.log` 和 `configs/logs/`，ZLM 日志在 `logs/zlm/`。

桌面应用通过 exec 启动独立监护子进程，再由监护进程 exec 启动前台 MediaServer。
主进程正常退出或被系统强制终止时，匿名管道的写端关闭，监护进程收到 EOF、停止并回收 MediaServer。
ZLM 自身退出时主进程仍在的情况下会重启（例如 Owl 修改 RTC 端口后的重启）。
不要独立运行打包内的 MediaServer。

Python AI 源码随包分发，不强制安装模型或 Python 依赖；未安装 Python、依赖缺失或 AI 服务启动失败
不会阻止 Owl 主服务启动。桌面模式找不到真实 Python 时直接跳过，启动命令失败不重试，每次退出后等待 10 秒，最多启动 6 次（包括首次），达到上限后停止重试。Windows 后台 Python、ZLM、FFmpeg/FFprobe 子进程不创建控制台窗口；Python 启动异常和导入错误写入 `configs/logs/ai-python.log`（保留最近一次运行）。可在 `config.toml` 中设置 `[Server.AI] Disabled = true` 禁用。
需要 FFmpeg 的按需 H.265 转码预览和录像功能，请将 FFmpeg 安装到 PATH（可在配置中指定 PreviewFFmpeg）。


## 国标设备重启和主子码流

设备通道页沿用 gb28181_web 的「重启」按钮和二次确认，仅在线国标设备可操作。提示指令发送成功后，设备实际重启及重新注册仍需等待设备响应。

国标实时预览在协议旁显示「主 / 子」。首次打开默认子码流。网页组件负责停流和重新请求播放地址（主码流 `streamnumber=0`，子码流 `streamnumber=1`）。桌面端同步停止旧的原生播放和自动重连，收到同一通道的新码流后按原协议重新连接，即使地址没有变化也会新建播放会话。目标协议缺失时沿用默认播放策略。

本地模式随打包下载最新的 `www.zip`。远程模式加载所连接服务器的页面，服务器和网页资源都需要支持上述功能。可安装 Chromium 和 Python Playwright 后，运行 `OWL_TEST_WWW=/path/to/www python -m unittest desktop.test_live`，用实际发布页面和模拟接口检查重启确认、离线禁用和切流。

## 原生直播播放（libmpv）

在本机服务模式打开通道播放详情，默认使用 **WS-FLV** 内嵌 libmpv 播放；没有 WS-FLV 地址时保留上游默认协议。
WS-FLV 通过本机播放器进程的私有回环 HTTP 通道转发实际 WebSocket 二进制 FLV 数据，不重新编码。
底部 **WS-FLV、FLV、RTSP、RTMP** 按钮直接切换为内嵌 libmpv 播放，手动选择协议后不会自动切回，
不再复制链接，也不弹出 SDL 独立窗口。WebRTC 保留上游网页播放器；普通浏览器保持原网页行为，远程桌面服务模式同样支持原生播放。
桌面适配器从播放 API 响应识别现有协议按钮，不改写上游发布文件。
libmpv 原生解码 H.264/H.265/AV1，启用 `hwdec=auto-copy`，不可用时自动回退软件解码；输出音频由 libmpv 原生处理。
视频在后台渲染到内存，以有界的 RGBA 帧经桌面私有本机通道送入原视频区域的 Canvas，避免再次进行视频编码。
画面尺寸按播放器区域选择，最大 1280×720、最高 30 帧/秒；不是 GPU 零拷贝，实际帧率取决于设备性能。
画面底部仅保留音量滑块及全屏切换；HLS 按钮沿用网页复制链接功能。切换协议时显示「加载中」。
关闭播放详情、切换通道或协议、退出 Owl 时回收原生播放器进程。

### 播放器运行库（全部内置）

最终用户不需要安装 mpv、libmpv、SDL2 或对应 Python 模块；构建脚本按目标系统/架构下载预编译运行库，随压缩包分发，不提交二进制到仓库：

| 目标 | libmpv 来源 | SDL2 来源 |
| --- | --- | --- |
| Windows amd64 | [jason-yau/mpv-prebuilt](https://github.com/jason-yau/mpv-prebuilt/releases) x86_64 LGPL | SDL 官方 x64 DLL |
| Linux amd64 | [jason-yau/mpv-prebuilt](https://github.com/jason-yau/mpv-prebuilt/releases) x86_64 LGPL | PySDL2-dll manylinux x86_64 |
| Linux arm64 | 同上 ARM64 LGPL | PySDL2-dll manylinux aarch64 |
| macOS arm64 | 同上 macOS ARM64 LGPL | PySDL2-dll universal2（提取 ARM64 slice） |

四种平台默认锁定 libmpv 0.41.0（发布标签 `20260906162952`，包含 FFmpeg），SDL2 固定 2.32.10。

GitHub Actions 先基于表中上游的固定提交构建并缓存 Owl 专用 LGPL 播放库，再由对应平台的打包任务下载并校验。配方位于 `desktop/mpv/`，关闭 FFmpeg 视频编码器，保留音频、字幕编码器及原有解码器（含 dav1d）、网络协议和硬件解码选项。上游已禁用 DVD、蓝光、Lua 和 JavaScript。预览转码和录像使用的外部 FFmpeg 不受影响。构建或校验失败时发布任务会停止。

本机可以下载对应的 Actions 播放库构件，将 SDK 存放目录和 SDK 的 SHA256 分别传给 `--mpv-dir` 和 `--mpv-sha256`。未指定目录时本机构建沿用上游通用预编译库，可用 `--mpv-tag` 指定上游发行标签。构建阶段会验证 SHA256、架构、动态链接依赖及 Unix 库的可重定位性，
并记录到构建日志和程序内的授权声明。Linux 包包含非 glibc 共享库（GLIBC 2.35+），macOS 运行库最低系统版本 macOS 11。
系统图形/音频驱动及 Wails 所需的系统 WebView 仍由操作系统提供，不需要额外安装播放器。
运行时仅从包内 `player/`（macOS 为 `owl.app/Contents/Resources/player/`）加载 libmpv/SDL2，不回退到系统安装版本。

如果有自己的可信、可重定位预编译包，可传 `--player-archive PATH --player-sha256 SHA256`；同样执行依赖校验。
原生发布构建会用 `--mpv-probe` 在移除动态库搜索路径环境变量后测试实际打包的库与 C API 符号。
此处的播放器库不影响 ZLMediaKit 的链接方式。


## 桌面版自动更新

- 启动后及每 30 分钟检查官方稳定 Release；只有新版本提供当前系统/架构的完整安装包且 GitHub 提供 SHA256 才提示。
- 本机服务模式的桌面窗口内直接显示升级确认、进度及失败/回退提示（登录前亦可使用），不另开系统弹窗。选择「稍后」不会下载，刷新页面保留已确认升级的进度。已登录的管理员网页也可确认升级，统一交给桌面升级协调器；网页不会下载或执行独立服务端二进制。远程服务模式或本机服务启动失败时仍使用系统确认框，避免远程页面获得本机升级权限。
- 下载、SHA256 校验、解包以及原生播放器/ZLM 启动预检完成后，才停止旧服务。macOS 更新 DMG 内的 `owl.app`，Windows/Linux 更新完整程序和资源。
- 安装使用同文件系统的暂存与备份目录；新版启动失败时尝试恢复旧版并重新启动。配置、数据库、录像目录不参与替换。升级期间服务会短暂停止。
- 需要应用安装目录可写；不自动请求或提升系统权限（macOS 请先将应用从 DMG 拖入可写安装目录）。升级日志在数据目录的 `update.log`；旧程序备份保留在安装目录旁的隐藏暂存目录，供故障恢复。
- 通过 Go 构建标签 `desktop` 区分实现：默认独立服务端/Docker 完全不编译桌面升级代码，原有 OTA 行为不变。桌面端沿用 `/app/upgrade`，仅允许经过身份验证的管理员提交已确认的版本。原始网页资源保持不变。

原生播放断流后按 2、4、8、16、30 秒间隔自动重连，收到新画面后重置重试间隔；关闭播放详情停止重连。音量滑块支持 0–100%，保存本机偏好并在重连后恢复音量、静音和暂停状态。远程媒体地址须属于已配置 Owl 服务器主机，HTTP/WS 支持 HTTPS/WSS。

## 桌面国标云台面板

国标通道打开播放详情后，选择右侧「云台」标签。设备详情和通道列表沿用原有界面。进入云台页时自动查询预置位，点击列表中的「…」可更新位置或确认删除。支持八方向、变倍、聚焦、光圈，设备预置位查询/设置/调用/删除，巡航点增删、速度、停留时间及启停，扫描左右边界、速度及启停。方向、变倍、聚焦、光圈按住操作，松开、失焦、切换标签或关闭面板发送停止。单次持续操作三秒后自动停止，可再次按住。

预置位与巡航点编号 1–255。巡航点 0 会删除整条路线，接口拒绝该值。巡航速度/停留及扫描速度字段 1–4095（设备支持范围可能更窄）。控制接口返回「指令已发送」表示 SIP 命令确认，不保证设备执行成功。预置位列表来自设备响应，不使用本地模拟数据。

面板仅注入桌面 WebView，不修改 gb28181_web 发布资源。新增后端 API 为 GET /channels/:id/ptz/presets 和 POST /channels/:id/ptz/advanced，沿用登录鉴权；支持远程模式，但目标 Owl 服务端也必须升级到包含上述 API 的版本。普通网页版界面不增加按钮。

命令编码参考 WVP 开源项目的 PtzController/SIPCommander，与国标前端控制命令校验和规则独立实现；参考版本 a4e661d：https://github.com/648540858/wvp-GB28181-pro/tree/a4e661da5de846e3de2e7abdc17b30b77c5c7630/src/main/java/com/genersoft/iot/vmp/gb28181


## 快照

本机服务通过 ZLM 的 getSnap 生成 JPEG。打包使用 `bash .github/actions/ffmpeg/build.sh snapshot` 构建独立的 FFmpeg 4.4.6 精简版（LGPL 2.1 或更高版本），放在 MediaServer 同目录。支持 RTSP、RTMP、HTTP 视频输入和 H.264、H.265、MJPEG 解码，只启用 MJPEG 编码。它仅供快照使用，模拟器的 MP4 转封装和预览转码分别使用各自的工具。远程模式使用所连接服务端的快照能力。
