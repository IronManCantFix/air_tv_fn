# ADR 0003：可选电视声音同步、画质参数增强与实时传输监控

- 状态：已接受
- 日期：2026-12-30
- 决策者：项目所有者
- 相关：`internal/config/config.go`、`internal/adb/manager.go`、`internal/capture/scrcpy.go`、`internal/stream/ffmpeg.go`、`internal/stream/mediamtx.go`、`internal/app/backend.go`、`internal/pipeline/orchestrator.go`、`internal/api/server.go`、`web/app.js`、`web/hlsplayer.mjs`

## 背景

AIR_TV 第一期将采集链路限定为纯视频（`audio=false`、`raw_stream=true`、FFmpeg `-an -c:v copy`），码率范围限定在 `2–12 Mbps`，且前端仅展示目标配置分辨率/帧率。在真实电视（Android 11）长期使用中出现三类需求：

1. **实时观测**：希望在播放画面中查看真实 FPS、接收码率、源端码率、延迟与丢包，以便定位卡顿或模糊发生在编码侧还是网络侧。
2. **动态画面清晰度优化**：默认 `4 Mbps` + `i-frame-interval=2` 在高动态场景会出现码控模糊或 2 秒周期呼吸感，需要更高的码率上限（最高 `20 Mbps`）、可调关键帧间隔（`2 / 4 / 6s`）及可选码控模式（`default / vbr / cbr`），且在电视硬编码器不支持高级参数时能自动回退。
3. **可选声音同步**：希望增加开关支持同步电视声音，覆盖局域网 WebRTC 与外网网关 HLS 回退两种播放路径；同时必须兼容 Android 10 及以下低版本电视或不支持音频捕获的 ROM——低版本时静默降级为纯画面、**不报错、不阻断观看**。

## 决策

### 1. 声音同步采用“默认关闭 + 开关可控 + 低版本静默降级”

- 新增 `capture.audio_enabled`（默认 `false`，兼容旧版 `config.json`）。
- 关闭时，采集与推流路径**完全保持现有纯视频实现**（`raw_stream=true audio=false`，FFmpeg 单路 `-an -c:v copy`），零回归风险。
- 开启时：
  1. 启动前通过 `adb shell getprop ro.build.version.sdk` 探测电视 Android API 级别；若 `< 30`（低于 Android 11），直接按纯视频启动，不产生错误告警。
  2. API ≥ 30（或探测不可用）时，scrcpy 使用 `send_device_meta=false send_codec_meta=false send_frame_meta=false send_dummy_byte=true audio=true audio_codec=raw`，Go 在读取第 1 条连接（视频）的 1 字节 dummy byte 握手后立即建立第 2 条连接（裸 48kHz 16-bit LE 立体声 PCM），彻底规避双 socket 顺序 accept 死锁。
  3. 若带音频启动失败（例如 ROM 禁止音频采集），在同一次启动中**自动静默降级**为 `audio=false` 重试，确保画面正常显示且不向用户报错。
- 仍严格保持 `control=false`（不开放电视输入控制），安全边界不变。

### 2. WebRTC（Opus）与 HLS（AAC）双路音频分发（视频保持零转码）

- WebRTC 原生偏好 Opus，而跨浏览器 fMP4 HLS（含 Safari 原生 HLS 与 MSE）最佳兼容编码为 AAC。
- 仅当本次采集实际启用音频（`audioActive == true`）时：
  - Go 通过 stdin（`pipe:0`）喂 H.264 视频，通过 `ExtraFiles`（`pipe:3`）喂裸 PCM 音频。
  - FFmpeg 保持视频严格 `-c:v copy` 零转码，仅对轻量音频并行编码并推送至本机回环 MediaMTX 的两个内部路径：
    - `rtsp://127.0.0.1:<port>/airtv`：H.264 copy + Opus（`libopus`，128 kbps，lowdelay），供 WHEP/WebRTC 读取。
    - `rtsp://127.0.0.1:<port>/airtv_hls`：H.264 copy + AAC（`aac`，128 kbps），供同源 HLS 代理读取。
  - 前端 `MSEHLSPlayer` 升级解析 MediaMTX fMP4 主播放列表中的 `#EXT-X-MEDIA:TYPE=AUDIO` 独立音轨，并挂载音视频双 `SourceBuffer`；若浏览器不支持或音轨异常则仅播视频。
  - 前端 `<video>` 默认保持 `muted` 满足浏览器自动播放策略，当流实际含音频时在播放器工具栏提供「静音/取消静音」与音量调节。

### 3. 画质参数放宽与硬件编码兼容回退

- `capture.bitrate_mbps` 上限从 `12` 提升至 `20`（范围 `2..20`）。
- 新增 `capture.i_frame_interval`（枚举 `2 / 4 / 6`，默认 `2`）与 `capture.bitrate_mode`（枚举 `default / vbr / cbr`，默认 `default`）。
- 当 `bitrate_mode` 设为 `vbr`（`bitrate-mode=1`）或 `cbr`（`bitrate-mode=2`）时写入 `video_codec_options`；若电视编码器拒绝该选项导致启动失败，自动回退去掉 `bitrate-mode` 重试并记日志。

### 4. 实时传输监控面板（HUD）

- 后端在采集代理 `onBytes` 上按滑窗统计源端实时码率 `sourceBitrateKbps`，并在 `GET /api/v1/status` 中返回 `capture.sourceBitrateKbps` 及 `stream.audio`。
- 前端提供可开关（记忆状态、默认关闭）的左上角半透明监控条：
  - WebRTC 经 `RTCPeerConnection.getStats()` 每秒计算实时 FPS、接收码率、RTT、缓冲延迟与丢包；
  - HLS 经 `video.getVideoPlaybackQuality()`、分段下载字节数与缓冲前沿差值计算 FPS、码率与延迟；
  - 同屏展示源端码率，便于区分编码侧与网络侧问题。

## 备选方案

| 方案 | 未采用原因 |
|---|---|
| HLS 与 WebRTC 共用单路 Opus | Safari/部分浏览器 fMP4 HLS 对 Opus 兼容性差，无法保证外网网关回退正常出声 |
| scrcpy 端编码 Opus 再由 Go 解析封包 | 需实现 scrcpy 帧头解析与 Ogg/RTP 封装；裸 PCM 在局域网仅 ~1.54 Mbps，交给 FFmpeg 同进程编 Opus + AAC 更简单稳定且无视频重编码 |
| 低版本电视开启声音时直接返回错误并阻断启动 | 违背“低版本不出声但不报错”的用户体验要求 |
| 永远开启监控面板 | 会遮挡日常观影画面，应改为可开关 HUD |

## 风险与缓解

| 风险 | 缓解 |
|---|---|
| 双 socket 握手顺序错误导致卡死 | 音频模式显式使用 `send_dummy_byte=true`，收到视频通道 1 字节确认后再拨音频通道 |
| 部分 Android 11+ ROM 或 DRM 应用禁止抓音 | 带音频启动失败自动静默降级为纯视频；运行时音频 EOF 不中断视频流 |
| FFmpeg 双路音频编码略增 CPU | 视频仍严格 `-c:v copy`；仅在用户开启声音时启用双音频编码（约 2–4% 单核） |
| 旧版 `config.json` 缺少新字段 | 加载配置时对零值自动填充向后兼容默认值（`i_frame_interval=2`、`bitrate_mode="default"`、`audio_enabled=false`） |
