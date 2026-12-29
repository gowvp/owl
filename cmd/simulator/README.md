# Owl GB28181 设备模拟器

Owl 的「开发者选项」菜单可打开内嵌模拟器，将模拟设备注册到当前 Owl。也可以下载独立 Wails 3 模拟器，连接另一套测试平台。独立版在 Windows 需要 WebView2，在 Linux 需要 GTK 3 和 WebKitGTK 4.1。

## 联调步骤

1. 独立版填写测试平台地址、SIP 端口、平台国标编号；内嵌版显示当前 Owl 的地址和编号。
2. 使用独立的 20 位模拟设备编号，避免与真实设备冲突。若平台要求注册密码，填写后保存。
3. 添加至少一个通道。独立版选择本地 MP4；内嵌版上传不超过 256 MiB 的 MP4。只支持 H.264 / H.265 视频，不提供默认视频。
4. 点击「注册设备」。在 Owl 刷新设备列表，检查全量目录和 Catalog 订阅。添加、改名、上下线和删除通道都会即时保存；订阅生效时也会推送目录变化。
5. 播放时使用平台 UDP 或 TCP 被动收流。模拟器仅处理已注册的 SIP 平台发来的 INVITE，按 SDP 视频媒体的收流 IP、端口和协商的 PS RTP 负载类型发流；收流地址可以与 SIP 平台地址不同。请确保 SDP 收流地址可达。所有通道共用同一视频，按源 PTS/DTS、原分辨率和编码循环推流（H.264/H.265 不重编码）；有音轨时将首条音轨转为 G.711A（8 kHz 单声道）随 PS/RTP 发送，无音轨则不添加音频。更换文件前先注销并停止。

注销不清空设置。应用启动时从 TOML 还原连接参数、通道以及视频源，不会自动发起注册。内嵌版配置文件保存在 Owl 配置目录的 `simulator.toml`，独立版保存在系统用户配置目录的 `owl-simulator/simulator.toml`。文件包含测试设备的 SIP 注册密码，不要对外共享；独立版播放前需要原 MP4 文件仍在原位置。

支持 IPv4 UDP 信令、摘要认证、心跳、设备信息及基础查询、模拟重启和 PS/RTP 推流。最多 32 个通道、8 路直播。云台指令仅记录日志，未模拟机械运动或报警。直播和模拟回放共用 8 路推流上限。

## 模拟录像回放

上传视频并注册后，可以在平台查询在线通道的设备录像。对于合法的时间范围，定时/全部录像查询（time/all）返回一条明确标为「模拟录像（循环视频）」的合成记录；它不代表真实录像，不需要配置录像日期，也不会读取 Owl 录像库。报警/手动录像（alarm/manual，含旧别名 event）、无视频或不可用通道查询返回标准空目录（SumNum=0）。平台侧录像检索会把空响应按「无录像」处理并返回空清单；超过 72 小时的长窗口查询由平台自动拆分为连续分片串行查询后合并。

平台发起 Playback INVITE 并 ACK 后，从头循环播放已上传的 MP4，不按请求实际时段定位或结束。与直播一致，支持 PS/RTP UDP 及 TCP 被动收流，BYE、通道下线、注销或停止会终止推流，未 ACK 的会话自动释放。不支持通过 INFO 暂停、倍速或跳转（返回 501），也不支持 Download 会话。模拟器不产生真实历史录像文件。

## 联调日志

模拟器的日志区显示双向 SIP 请求/响应（方法、状态码、CSeq 和脱敏会话标识），以及 RTP 连接、首包、每 15 秒的已发送包数及字节数、结束原因。RTP 字节数含 RTP 头，不含 TCP 的两字节长度前缀；仅统计发送成功的数据，不代表平台已收到或解码成功。UDP 的“已连接”仅代表本地套接字已建立。

仅保留最近 80 条日志，停止后仍可查看，到下次成功启动时清空。不落盘，不显示 SIP 密码、Digest 授权头、原始 XML/SDP 或媒体文件路径，也不逐包记录 RTP。

## 本地构建

在目标系统执行 `bash .github/actions/ffmpeg/build.sh simulator` 编译精简版 [FFmpeg 4.4.6](https://github.com/FFmpeg/FFmpeg/tree/n4.4.6)（LGPL 2.1 或更高版本）。需要 Bash、C 编译器、Make、curl 和 tar，Windows 使用 MSYS2 MINGW64。脚本校验源码 SHA-256，关闭网络和视频编码/解码；仅启用 MP4、MPEG-TS 转封装、常见音频解码、重采样和 G.711A 编码。产物 `cmd/simulator/ffmpeg.bin` 已忽略，打包时会嵌入模拟器，首次选源时释放到私有临时目录，退出时清理。

在仓库根目录运行 `go run -tags simulator,bundledffmpeg ./cmd/simulator`，Linux 追加 `,gtk3`。去掉 `bundledffmpeg` 标签的开发版无法加载视频。打包使用 `python cmd/simulator/package.py`（缺少 ffmpeg.bin 时自动运行上述脚本），环境变量 `OWL_BUILD_VERSION` 默认为 dev。输出在 `build/simulator`。Release 工作流分别构建 Windows amd64 ZIP、Linux amd64 和 arm64 tar.gz、macOS arm64 DMG。

如需重新生成仅供 Go 测试使用的视频样本，可在仓库根目录执行以下命令。

```bash
for size in 640x360 320x180; do
  ffmpeg -f lavfi -i "testsrc=size=$size:rate=10" -t 2 -pix_fmt yuv420p \
    -c:v libx264 -preset veryfast -crf 26 -tune zerolatency \
    -x264-params 'aud=1:keyint=10:scenecut=0' -f h264 -y internal/gbsim/$size.h264
done
```
