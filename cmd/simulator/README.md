# Owl GB28181 设备模拟器

独立的 Wails 3 客户端，用于在没有摄像头的情况下联调 Owl。发布时从同一个 Release 标签读取服务端和模拟器版本号。下载对应平台的 owl-simulator 包，解压或安装后运行。模拟器自带两段测试图，无需另装 ZLM、FFmpeg。Windows 需要 WebView2，Linux 需要 GTK 3 和 WebKitGTK 4.1。

## 联调步骤

1. 启动 Owl，确认国标平台 ID、SIP 端口及密码。本机示例为 `127.0.0.1:15060` 和 `34010000002000000001`。填写实际配置及独立的测试设备编号，例如 `34010000001110000001`，避免和真实设备重复。
2. 注册后在 Owl 刷新设备列表。Owl 先查询全量目录，再发起 Catalog SUBSCRIBE，申请 3600 秒，按设备确认有效期的 80% 续订。注销或心跳超时后平台停止续订。
3. 模拟器显示已订阅后，添加、改名、下线、上线、删除测试通道，在 Owl 检查对应变化。平台还将 VLOST 和 DEFECT 视为离线。设备不支持订阅时仍可查询全量目录。
4. 播放时，平台需要可用的媒体服务。测试环境中让 SDP 收流地址与 SIP 平台使用同一个 IPv4 地址，确保端口可达。选择 UDP 或平台 TCP 被动收流，在主、子码流间切换，分别检查 640×360、320×180 的 H.264 测试图。

5. 点「选择 MP4」，从本机选择 H.264 或 H.265 视频。模拟器将第一条非封面视频轨道直接封装为 MPEG-2 PS，补充国标流映射后通过 RTP 实时循环发送。所有通道共用选定文件，主子码流保留原分辨率。音频不参与推流。切换文件或恢复测试图后重新点播，原有会话不受影响。

支持 IPv4 UDP 信令、摘要认证、心跳、设备信息及基础查询、模拟重启和 PS/RTP 推流。最多 32 个通道、8 路直播。云台指令仅记录日志，未模拟机械运动、历史录像或报警。

## 本地构建

在目标系统执行 `bash .github/actions/ffmpeg/build.sh simulator` 编译精简版 [FFmpeg 4.4.6](https://github.com/FFmpeg/FFmpeg/tree/n4.4.6)（LGPL 2.1 或更高版本）。需要 Bash、C 编译器、Make、curl 和 tar，Windows 使用 MSYS2 MINGW64。脚本校验源码 SHA-256，关闭网络、编码器和解码器。产物 `cmd/simulator/ffmpeg.bin` 已忽略，打包时会嵌入模拟器，首次选源时释放到私有临时目录，退出时清理。

在仓库根目录运行 `go run -tags simulator,bundledffmpeg ./cmd/simulator`，Linux 追加 `,gtk3`。去掉 `bundledffmpeg` 标签可仅使用内置测试图。打包使用 `python cmd/simulator/package.py`（缺少 ffmpeg.bin 时自动运行上述脚本），环境变量 `OWL_BUILD_VERSION` 默认为 dev。输出在 `build/simulator`。Release 工作流分别构建 Windows amd64 ZIP、Linux amd64 和 arm64 tar.gz、macOS arm64 DMG。

如需重新生成内置的测试视频，可在仓库根目录执行以下命令。

```bash
for size in 640x360 320x180; do
  ffmpeg -f lavfi -i "testsrc=size=$size:rate=10" -t 2 -pix_fmt yuv420p \
    -c:v libx264 -preset veryfast -crf 26 -tune zerolatency \
    -x264-params 'aud=1:keyint=10:scenecut=0' -f h264 -y internal/gbsim/$size.h264
done
```
