# AIR_TV 实时监控、画质优化与可选声音同步设计

- 日期：2026-12-30
- 关联决策：[ADR 0003](../../adr/0003-optional-audio-quality-and-metrics.md)

## 目标

1. **实时传输监控面板（HUD）**：播放器可开关展示当前传输模式、分辨率、实时 FPS、接收码率、源端码率、延迟及丢包。
2. **画质优化**：码率上限放宽至 `20 Mbps`，新增关键帧间隔（`2 / 4 / 6s`）和码控模式（默认 / VBR / CBR），并在编码器不兼容时自动降级。
3. **可选电视声音同步**：在设置中提供「同步电视声音」开关（默认关闭），同时支持局域网 WebRTC（Opus）与外网网关 HLS（AAC）；低版本 Android（< 11）或不支持抓音的电视静默降级为纯画面且不报错。

## 非目标

- 不启用电视端输入控制（保持 `control=false`）。
- 不引入视频软件转码（视频始终 `-c:v copy`）。
- 不绕过 Android 系统 DRM 音频限制。

## 核心设计与数据流

### 1. 配置模型（向后兼容）

`CaptureConfig` 扩展：
- `bitrate_mbps`: `2..20`（默认 `4`）
- `i_frame_interval`: `2 | 4 | 6`（缺省 `0` 自动归一化为 `2`）
- `bitrate_mode`: `"default" | "vbr" | "cbr"`（缺省 `""` 自动归一化为 `"default"`）
- `audio_enabled`: `bool`（默认 `false`）

`AffectsCapture` 继续按结构体相等判断，因此修改上述任一字段都会走受控重启与失败回滚。

### 2. ADB 设备版本探测与 scrcpy 双通道采集

- `adb.Manager` 新增 `SDKVersion(ctx, serial) (int, error)`，执行 `getprop ro.build.version.sdk`。
- `capture.ServerArgs` 扩展：
  - `BitrateMode`：`"vbr"` → `bitrate-mode=1`，`"cbr"` → `bitrate-mode=2`，`"default"` → 不传。
  - `AudioEnabled`：
    - `false`：保持 `raw_stream=true audio=false`。
    - `true`：`audio=true audio_codec=raw send_device_meta=false send_codec_meta=false send_frame_meta=false send_dummy_byte=true`（不传 `raw_stream=true`，保留 1 字节 forward 握手）。
- `capture.DialAVStreams`：先拨视频 TCP 连接并读取 1 字节 dummy byte 确认 server 已 accept，再立即拨第二条音频 TCP 连接，随后读出视频首块 H.264 返回 `(videoConn, firstVideoChunk, audioConn, error)`。
- `RealBackend.StartCapture` 降级策略：
  1. 若 `audio_enabled=true` 且 `SDKVersion < 30`：直接降级为纯视频（`audioActive=false`），仅记录 info 日志，不报错。
  2. 若启用了 `audio` 或非默认 `bitrate_mode` 且启动失败：优先去掉失败的高级选项静默重试，直至退回基础纯视频配置，确保画面可用且低版本/不兼容电视不报错。

### 3. FFmpeg 双输出推流与 MediaMTX 路径

- 纯视频（`audioActive == false`）：
  - 保持现有单路 RTSP 推送到 `/airtv`（`-an -c:v copy`），MediaMTX 配置单路径 `airtv`，WHEP 与 HLS 均读取 `airtv`。
- 含音频（`audioActive == true`）：
  - FFmpeg 接收 `pipe:0`（raw H.264）与 `pipe:3`（raw `s16le` 48kHz stereo PCM，通过 `cmd.ExtraFiles` 传入）。
  - 视频 `-c:v copy`，单进程双路 RTSP 输出到本机 `127.0.0.1` MediaMTX：
    - `/airtv`：`-c:v copy -c:a libopus -b:a 128k -ar 48000 -ac 2 -application lowdelay`（供 WebRTC）
    - `/airtv_hls`：`-c:v copy -c:a aac -b:a 128k -ar 48000 -ac 2`（供 HLS）
  - MediaMTX 同时开放并鉴权 `airtv` 与 `airtv_hls`；`WHEPProxy` 指向 `airtv`，`HLSProxy` 指向 `airtv_hls`；`waitStreamPublished` 确认 `airtv` 就绪（含音频时亦尽量等待 `airtv_hls` 或超时不阻断 WebRTC）。
  - 音频代理协程独立把 `audioConn` 拷贝到 `pipe:3`；若音频流中途结束，仅关闭音频写入端而不强杀视频流。

### 4. 实时指标与状态接口

- `RealBackend` 对视频代理字节做滑窗统计，计算源端实时码率 `SourceBitrateKbps`。
- `GET /api/v1/status` 扩展字段：
  - `capture.iFrameInterval`、`capture.bitrateMode`、`capture.audioEnabled`、`capture.sourceBitrateKbps`
  - `stream.audio`（布尔值，表示当前直播流是否实际带音频）

### 5. 前端 UI 与播放器

- **设置页（「电视与采集」）**：
  - 码率输入范围 `2–20 Mbps`
  - 新增「关键帧间隔」下拉（`2 秒 / 4 秒 / 6 秒`）
  - 新增「码控策略」下拉（`兼容默认 / 画质优先 (VBR) / 恒定码率 (CBR)`）
  - 新增「同步电视声音」开关与简短说明（支持 Android 11+，低版本自动纯画面不报错）
- **播放器音频**：
  - WebRTC：使用共享 `MediaStream` 承接 video + audio track，避免 `ontrack` 覆盖；仅在 `stream.audio` 为 `true` 时添加 `audio` transceiver。
  - HLS：`MSEHLSPlayer` 解析 `#EXT-X-MEDIA:TYPE=AUDIO` 与 `mp4a.*` 编解码声明，追加音频 `SourceBuffer` 并行拉取音轨分片；异常时自动退回纯视频。
  - 底部工具栏在 `stream.audio` 为 `true` 时显示「静音/取消静音」按钮与音量滑块；页面初始默认静音满足浏览器自动播放。
- **实时监控 HUD**：
  - 播放器底部栏新增「监控」按钮（默认关闭，`localStorage` 记忆）。
  - 画面左上角半透明浮层每秒更新：模式、分辨率、FPS、接收码率、源端码率、延迟（WebRTC RTT + 缓冲 / HLS 缓冲）、WebRTC 丢包与音频码率。
