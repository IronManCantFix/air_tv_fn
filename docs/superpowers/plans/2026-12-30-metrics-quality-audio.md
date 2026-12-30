# AIR_TV 实时监控、画质优化与可选声音同步实现计划

## 阶段划分与测试策略

1. **配置与验证 (`internal/config`)**
   - 放宽 `BitrateMbps` 至 `2..20`。
   - 新增 `IFrameInterval` (`2/4/6`, 默认 `2`)、`BitrateMode` (`default/vbr/cbr`, 默认 `default`)、`AudioEnabled` (`bool`, 默认 `false`)。
   - 实现加载归一化，确保旧 `config.json` 零值兼容。
   - 补充单元测试验证新字段合法性、非法值拒绝、旧配置兼容性与 `AffectsCapture`。

2. **ADB 版本探测 (`internal/adb`)**
   - 新增 `SDKVersion(ctx, serial) (int, error)`，通过 `getprop ro.build.version.sdk` 解析整数 API 级别。
   - 补充单测覆盖 Android 11 (`30`)、Android 9 (`28`) 与非法输出。

3. **scrcpy 画质参数与双通道采集 (`internal/capture`)**
   - 扩展 `Options`：`MaxBitrateBps = 20_000_000`、`BitrateMode`、`AudioEnabled`。
   - 更新 `ServerArgs`：支持 `bitrate-mode` 选项；开启音频时生成 `audio=true audio_codec=raw send_device_meta=false send_codec_meta=false send_frame_meta=false send_dummy_byte=true`。
   - 新增 `DialAVStreams` 实现 dummy-byte 握手 + 顺序拨号视频/音频双 socket。
   - 补充单测覆盖参数组合、校验错误、双连接握手与 server 提前退出处理。

4. **FFmpeg 双输出与 MediaMTX 双路径 (`internal/stream`)**
   - 扩展 `FFmpegArgs` / 新增 `FFmpegAVArgs`：纯视频保持单路 `-an -c:v copy`；音视频模式采用双输入（`pipe:0` + `pipe:3`）与双 RTSP 输出（Opus 给 WebRTC，AAC 给 HLS），视频严格 `-c:v copy`。
   - 扩展 `MediaMTXOptions` / `RenderMediaMTXConfig`：支持可选 `HLSPath`（如 `airtv_hls`），为其生成一致的内部 publish/read 鉴权与 path 配置。
   - 补充单测覆盖单路与双路参数及 MediaMTX YAML 输出。

5. **RealBackend、Orchestrator 与 API (`internal/pipeline`, `internal/app`, `internal/api`)**
   - `StreamMetrics` 与 `Status` 新增 `SourceBitrateKbps` 与 `AudioActive`。
   - `RealBackend`：
     - 支持 `StartCapture` 探测 SDK 版本、低版本静默降级 `audio=false`、带音频/高级码控失败自动降级重试（不报错）。
     - 支持 `startGroupWithPipes`（stdin + ExtraFiles fd 3）及音频转发协程。
     - 视频代理滑窗计算源端码率 `SourceBitrateKbps`。
     - 含音频时挂载 `airtv`（WHEP）与 `airtv_hls`（HLS）代理。
   - `api.StatusResponse` 新增 `capture.iFrameInterval`、`capture.bitrateMode`、`capture.audioEnabled`、`capture.sourceBitrateKbps`、`stream.audio`。
   - 补充后端、编排器与 API 单元测试。

6. **前端监控 HUD、画质设置、音频控制与双轨 HLS (`web/`)**
   - `web/hlsplayer.mjs`：解析 `#EXT-X-MEDIA:TYPE=AUDIO`，实现双 `SourceBuffer` 音频播放与实时下载字节/延迟统计回调。
   - `web/state.mjs`：新增监控指标格式化纯函数与测试 (`web/state.test.mjs`)。
   - `web/index.html`、`web/app.css`、`web/app.js`：
     - 设置表单加入码率 `2–20`、关键帧间隔、码控策略、同步声音开关。
     - 播放器工具栏加入「监控」开关、音频「静音/音量」控件。
     - 画面左上角加入半透明监控 HUD，每秒更新 WebRTC (`getStats()`) / HLS 与后端源端码率数据。
     - WebRTC `ontrack` 使用共享 `MediaStream` 支持音画双轨。

7. **全量验证与文档同步**
   - 同步更新 `AGENTS.md`（注明 ADR 0003 变更）。
   - 运行 `gofmt`、`go vet ./...`、`go test -race ./...`、`node --test web/state.test.mjs`。
