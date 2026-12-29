# AIR_TV 设计文档

- 日期：2026-12-29
- 状态：方案已确认，可进入实施计划
- 相关文件：`AGENTS.md`、`docs/remote-control.md`
- 项目名：AIR_TV（飞牛 fnOS 原生应用）

## 1. 摘要

AIR_TV 让飞牛 NAS 通过局域网 ADB 独立连接家里的安卓电视，实时采集电视屏幕，在飞牛桌面的 AIR_TV 页面中观看；同时在页面右侧提供电视遥控器，由 NAS 调用 Home Assistant，经小爱音箱 Pro 发射红外控制电视。

第一期只做一台电视、只看屏幕、只看视频、不录音、不录制。所有可交付构建只能由流水线产生。

## 2. 背景与目标

### 2.1 为什么做

用户希望在飞牛桌面里随时看到家里的电视画面，不想让电脑长期开着，也不想在电视上安装额外的 APK。NAS 24 小时在线，适合做家用电视画面的采集和转发节点。

### 2.2 目标

1. 飞牛桌面可安装、可打开 AIR_TV。
2. NAS 独立通过局域网 ADB 连接安卓电视。
3. 实时获取电视完整屏幕（1080P/30 FPS 为基准）。
4. 浏览器可实时播放并全屏/剧场模式观看。
5. 支持 720P/1080P/4K、15/25/30 FPS、2–12 Mbps 的可选配置；实际能力由电视编码器决定。
6. 电视断网或连接异常后自动重连；电视重启后的自动恢复按用户决定列为后置验证。
7. 支持手动截图、保存和查看历史截图。
8. 支持采集管线启停、重启、状态监控和日志。
9. 提供通过 Home Assistant + 小爱音箱 Pro 的电视红外遥控器。
10. 连续运行 24 小时无持续性断流。
11. 后台 Go 服务独立于前端页面运行。
12. 尽可能降低 NAS 的 CPU、内存占用：默认链路不转码。

### 2.3 非目标（第一期不做）

- 多电视管理、录制、定时截图、AI 画面识别、电视远程控制（遥控器除外）。
- 公网/远程观看、多用户隔离、移动端原生应用。
- Docker、数据库、复杂 Web 框架。
- 绕过 Home Assistant 直连米家云，或增加本地红外发射器。
- 在电视端安装 APK、root、修改电视固件、使用 root 权限运行 NAS 服务。
- 凭空编造未在 HA 遥控键表中的按键。
- 第一阶段引入软件转码。

### 2.4 成功的样子

打开飞牛桌面中的 AIR_TV，几秒内看到电视当前画面，顶部显示连接状态和实际采集参数；点击“全屏”可以专注观看；切换频道/音量不必找电视遥控器；关闭页面后后台仍在采集，NAS 重启或服务启动后自动恢复；连续运行不再需要电脑。

## 3. 约束与已确认决定

| 主题 | 决定 |
|---|---|
| 平台 | 飞牛 fnOS 原生应用，不依赖 Docker |
| 架构 | linux/amd64（manifest `platform=x86`），x86_64 NAS |
| 访问范围 | 不限制；`allUsers=true`，所有能登录 fnOS 的用户可用 |
| 标识 | 显示名 `AIR_TV`，appname `airtv`，入口 `airtv.main` |
| 电视端 | 不安装 APK；`scrcpy-server.jar` 只临时 push 到 `/data/local/tmp` 运行 |
| 采集 | 官方 scrcpy-server standalone `raw_stream=true`；不使用 scrcpy 客户端二进制 |
| 视频链路 | Go → FFmpeg（仅 copy）→ MediaMTX（WebRTC，HLS 可选回退）→ 浏览器 |
| 认证 | 页面/API 走 fnOS 统一网关（Unix Socket）；生产不开放固定 TCP 端口 |
| 遥控 | 浏览器 → Go → HA REST → `xiaomi_miot`（兼容 `xiaomi_home`）→ 小爱音箱 Pro → 红外 → 电视 |
| 遥控第一版 | 15 个核心动作（电源/信源/静音/上下左右/确认/返回/主页/菜单/音量±/频道±）；主用 `select.select_option` |
| 构建 | GitHub Actions 流水线；所有交付 FPK 只能由流水线产出 |
| 数据 | JSON 配置，无数据库；配置/日志/截图使用 fnOS `TRIM_*` 目录 |
| 电视重启 | 自动重连场景暂不阻塞本期验收；保留重连，但不承诺无条件自动恢复 |
| 当前 HA 状态 | 开发电脑没有连接 HA；真实联调等用户提供 HA 地址和令牌后再做 |

## 4. 方案选择

### 4.1 屏幕采集

| 方案 | 说明 | 取舍 |
|---|---|---|
| A. scrcpy 客户端 + `--record` 文件 | 运行 scrcpy CLI，把记录文件再送 FFmpeg | 依赖 scrcpy 客户端运行时和 SDL；文件是增长中的容器，读取时机/延迟不可控；拒绝 |
| B. scrcpy-server standalone + `raw_stream=true` | Go 直接 push/server、经 `adb forward` 读取原始 H.264 | 只需 server jar；无协议解析；少一个 client 二进制；接受 |
| C. Go 实现 scrcpy 协议 + Pion WebRTC | 自行接入 protocol，直接 WebRTC | 组件少，但 scrcpy 协议是内部协议、版本间会变；工程复杂；第一期不做 |

**选择 B。** scrcpy 官方 standalone server 文档明确支持 `raw_stream=true`，可关闭 frame metadata、device metadata、stream metadata 等，直接读 H.264。最终使用固定版本的 `scrcpy-server.jar`；版本必须与 server 一致，具体版本在流水线/锁文件中固定（评估基线 scrcpy 5.2）。

### 4.2 视频分发

| 方案 | 说明 | 取舍 |
|---|---|---|
| FFmpeg 只 remux + MediaMTX | FFmpeg 从 stdin 读 H.264，copy 封装后推本机 RTMP，MediaMTX 输出 WebRTC | 无转码、组件成熟、WebRTC/HLS 都有；多 2 个进程（可接受） |
| Go + Pion 直接 WebRTC | Go 读 H.264，RTP 打包后直接发给浏览器 | 进程更少，但 RTP/WebRTC 工程量大、调试面大；第一期不做 |
| 仅 HLS | MediaMTX 直接 HLS | 兼容好，但延迟通常较高，不满足“实时”；只作为可选回退 |

**选择 FFmpeg + MediaMTX。** FFmpeg 只做 H.264 copy，不做转码；MediaMTX 读取本机 RTMP，浏览器通过 WebRTC/WHEP 播放。没有浏览器观众时管线仍保持运行。

### 4.3 访问与安全

| 方案 | 说明 | 取舍 |
|---|---|---|
| 应用独立 TCP 端口 | 直接监听端口 | 简单，但需要自己处理登录/授权；端口易被绕过 |
| fnOS 统一网关 + Unix Socket | 网关校验登录后转发到应用 `target` 下的 Unix Socket | 不开放端口，复用 fnOS 登录，推荐 |
| 仅管理员 | 入口 allUsers=false + 服务端 admin 检查 | 用户明确“不限制”，不采用 |

**选择统一网关。** `app/ui/config` 的入口：`type=iframe`、`gatewayPrefix=/app/airtv`、`gatewaySocket=airtv.sock`、`url=/app/airtv`。生产 Go 服务只监听 Unix Socket。所有能登录 fnOS 的用户均可用。

### 4.4 遥控器

| 方案 | 说明 | 取舍 |
|---|---|---|
| 直接调用米家云 | Go 直接做小米账号/云协议 | 依赖逆向接口和账号凭据，不可靠、不合规；拒绝 |
| Home Assistant REST + `xiaomi_miot`（兼容 `xiaomi_home`） | Go 调 HA 服务，HA 调小爱音箱 Pro 58 键红外表 | 完整支持方向键/确认/主页；安全边界清晰；采用 |
| 本地红外发射器 | NAS 接红外硬件 | 需要额外硬件；不做 |

**选择 HA REST。** 浏览器不直接访问 HA，不接触令牌；Go 只调用固定动作白名单。详细界面、接口合同、实体映射见 `docs/remote-control.md`。

### 4.5 构建与发布

本地 `go build` 只用于开发迭代；所有可交付 FPK、签名和发布产物只能由 GitHub Actions 流水线构建。流水线至少包含锁版本、校验 SHA-256、gofmt/vet/test、`CGO_ENABLED=0` 交叉编译、fnpack 打包、签名、包检查、tag 发布。细节见第 8 节。

## 5. 总体架构

```text
安卓电视（无 APK 安装）
  └─ ADB over TCP（家庭局域网）
       └─ adb forward（NAS 127.0.0.1）
            └─ scrcpy-server.jar（standalone，raw_stream=true，H.264）
                 └─ Go 采集进程
                      ├─ 读取 H.264 → FFmpeg stdin
                      │                  └─ RTMP 127.0.0.1
                      │                       └─ MediaMTX
                      │                            └─ WHEP/WebRTC → 浏览器
                      └─ 状态机 / 配置 / 日志 / HTTP API

浏览器（fnOS 网关 /app/airtv）
  └─ Go /api/v1/remote/* → HA REST → xiaomi_miot（兼容 xiaomi_home）→ 小爱音箱 Pro → 红外 → 电视
```

### 5.1 模块

源码采用标准 Go 布局（`web/embed.go` 位于 `web/` 同级，满足 Go `//go:embed` 禁止跨上级目录的约束）：

| 包 / 模块 | 职责 |
|---|---|
| `internal/adb` | 独立 ADB server（`-P`）、`-s <serial>` 目标绑定、`adb connect`/授权探测、`forward`、`exec-out` 二进制截图、命令超时 |
| `internal/capture` | `scrcpy-server` 参数生成（含 `scid`）、本机 TCP 取流代理、H.264 SPS 实际分辨率与变更探测 |
| `internal/stream` | FFmpeg copy 参数、MediaMTX 配置渲染（信令 loopback + ICE UDP 拆分）、WHEP/HLS 同源代理 |
| `internal/pipeline` | 串行 reconcile 状态机、重连退避、无数据 watchdog 与电视息屏探测 |
| `internal/proc` | 子进程独立进程组启动与 SIGTERM→SIGKILL 优雅回收 |
| `internal/state` | `desired_state` 持久化（`$TRIM_PKGVAR/state.json`） |
| `internal/remote` | 遥控动作注册表、HA 适配器（`select`/`button`/`number`）、实体映射、令牌保护 |
| `internal/config` | JSON 读取/校验/迁移/原子保存、外部二进制依赖预检 |
| `internal/screenshot` | 共享目录截图原子保存（毫秒时间戳）、列表、防路径穿越读取 |
| `internal/logging` | `log/slog` 结构化日志、大小轮转、子进程 stderr 有界归档 |
| `internal/app` | `TRIM_*` 与 `TRIM_DATA_SHARE_PATHS` 路径解析、真实 Backend 装配、配置热更新与回滚 |
| `internal/api` | `/api/v1/*` 与 `/stream/*` 路由、`/app/airtv` 网关前缀兼容、`Origin` 校验、强类型状态响应 |
| `web` | 原生 HTML/CSS/JS 与 `web/embed.go` 嵌入式静态处理器 |
| `internal/packaging` | `packaging/fnos/airtv` 清单、权限、网关与脚本自动化校验 |

`api` 不直接拼命令或操作进程；`adb` 不处理 HTTP；`capture` 不写配置。组件之间用明确的接口和状态快照交互。

### 5.2 进程模型

- 一个 Go 管理进程（fnOS 应用服务），由 `cmd/main start` 启动、`stop` 结束。
- Go 是唯一编排者，管理 abt server、scrcpy-server 的 `adb shell`、FFmpeg、MediaMTX 子进程。
- 所有子进程用独立进程组；停止/退出时先 SIGTERM，超时 SIGKILL 整个进程组，不能留下孤儿进程占用端口。
- 前端关闭不影响后台；Go 自身不因为前端断开而停止。
- 每次只允许一条采集管线。状态变更由一个串行 reconcile/状态机执行，不能并发重启。

## 6. 详细设计

### 6.1 ADB 与电视连接

- 用户配置电视 IP（单播地址）和 ADB 端口（`1–65535`，默认 5555）。只允许私有/局域网地址，拒绝公网和组播。
- ADB server 使用 AIR_TV 自己的独立端口（`-P <server_port>` / `ANDROID_ADB_SERVER_PORT`，不与电视端口混淆），只绑定 127.0.0.1，所有面向设备的命令都显式携带 `-s <ip>:<port>` 避免多设备冲突，退出时回收；不使用 `adb -a`。
- ADB 私钥放在 `$TRIM_PKGHOME/.android/`，通过给 `adb` 子进程注入 `HOME=$TRIM_PKGHOME` 实现隔离（目录 `0700`、私钥 `0600`），不进日志、不进仓库。
- 首次连接必须由用户在电视上确认“允许 USB 调试”；应用不得绕过或静默接受。UI 需要显示“等待电视确认”的可操作状态。
- 只支持标准 `adb connect`。Android 11+ 无线调试配对如目标电视需要，先作为兼容性决策记录，不默认做配对 UI。
- 连接与运行状态至少区分：`stopped`、`connecting`、`awaiting_authorization`、`starting`、`streaming`、`screen_off`、`backoff`、`offline`、`error`。
- 用户“连接/断开设备”和“启动/停止采集”共用同一个 desired-state；不要出现互相矛盾的两种状态。
- desired-state 要持久化到 `$TRIM_PKGVAR/state.json`：首次安装默认 `running`；用户点击停止后写 `stopped`，之后 app 启动/NAS 重启不得偷偷恢复采集，直到用户再次启动。`desired_state=running` 时，app 启动/NAS 重启自动恢复采集。`service.auto_start` 不再作为配置字段，避免两套语义打架。
- 电视重启后的自动恢复：保留重连逻辑，但用户已确认暂不阻塞本期；文档/UI 不承诺“重启后无条件自动恢复”，具体限制待后置真机验证。

#### 重连策略

- 网络断连/子进程退出：指数退避 1s、2s、4s……最高 30s，带少量抖动；稳定运行一段时间后重置。
- 用户手动重连：立即重试一次，取消当前退避。
- 用户主动停止：停止后不再自动重连，直到用户再次启动。
- 日志只在状态变化和降频后记录，禁止每次重试刷屏。
- 区分“电视离线”“等待授权”“视频管线异常”“播放器异常”；不能全部显示“加载中”。

### 6.2 scrcpy 采集

必须使用官方 scrcpy-server standalone 模式。参数基线：

```text
scid=<8位随机十六进制>
tunnel_forward=true
audio=false
control=false
cleanup=false
raw_stream=true
video_codec=h264
max_size=<1280|1920|3840>
max_fps=<15|25|30>
video_bit_rate=<2..12 Mbps>
video_codec_options=i-frame-interval=2,repeat-previous-frame-after:long=100000
```

- `tunnel_forward=true` 配合 `adb forward tcp:<loopback-port> localabstract:scrcpy_<scid>`；**`adb shell app_process` 的 stdout/stderr 只作为组件日志异步读取**，Go 必须主动 `net.Dial("tcp", "127.0.0.1:<loopback-port>")` 读取原始 H.264 流，并处理 `adb forward` 在 server 尚未绑定 socket 前先 accept 后立即 EOF 的短退避重试。
- 不启用 audio/control socket；不使用 `--record` 文件再转流；不使用 scrcpy 客户端二进制。
- `scrcpy-server.jar` 固定版本并校验 SHA-256；server 参数版本必须与 jar 一致。同一版本要固定到构建锁文件。
- **首帧与静止画面处理**：Android `SurfaceEncoder` 默认仅在画面变化时输出新帧。默认评估 `i-frame-interval=2`（避免默认 10 秒 GOP 导致新观众黑屏）与 `repeat-previous-frame-after:long=100000`（100ms 重复静止帧），必须在 Phase 0 实测电视完全静止画面下是否仍能正常出流与秒出首帧；若电视编码器不接受某选项，记录并调整。
- `raw_stream=true` 没有设备侧 PTS。FFmpeg 用 wallclock 时间戳（或等价策略）生成连续单调时间戳，必须真机验证不出现快进、停顿或漂移。
- 在 Go 流转发链路中接入 H.264 SPS 探测（`ProbeSPS`），提取实际宽高回填状态接口；检测到旋转/分辨率变化或 SPS/PPS 变化导致不兼容时，重启整条采集管线，不要在播放中拼接不同分辨率。
- 进程存活不等于出流正常：要有保守的无数据 watchdog，并结合 `adb shell dumpsys power` 等探测区分“电视息屏/休眠（`screen_off`）”与“真正断流”，避免静态画面或息屏触发无休止重启。
- `max_size` 映射：720P→1280，1080P→1920，4K→3840。4K 是否可用取决于电视硬件编码器，失败要显示明确错误并自动回滚到先前可工作的配置，不能假装支持。

### 6.3 FFmpeg 与 MediaMTX

- Go 读取 scrcpy TCP 的原始 H.264，写到 FFmpeg 的 stdin。
- FFmpeg 只做 H.264 copy 封装/转发：`-fflags nobuffer -probesize 32768 -analyzeduration 500000 -f h264 -use_wallclock_as_timestamps 1 -i pipe:0 -an -c:v copy -f flv rtmp://127.0.0.1:<port>/airtv`（调低输入探测以压缩首帧延迟；具体参数以 Phase 0 真机为准）。如 Phase 0 发现 FLV/RTMP 对 raw H.264 存在兼容或首帧延迟问题，可切换为本机 RTSP TCP 推流（`-f rtsp -rtsp_transport tcp rtsp://127.0.0.1:<port>/airtv`），同样只做 `-c:v copy`。**禁止默认转码**。
- 本机发布 path 固定为 `airtv`。MediaMTX 必须拆分网络绑定：
  - **仅绑定 `127.0.0.1`**：RTMP、RTSP、API（如启用）、WebRTC HTTP 信令端口、HLS HTTP 端口；
  - **局域网可达**：仅 WebRTC ICE UDP 媒体端口（如 `:8189`），并配置 `webrtcTrustedProxies: [127.0.0.1]`。
- 浏览器通过 Go 的同源反代端点（`./stream/whep` 及可选 `./stream/hls/*`）访问流：Go 负责注入 MediaMTX 内部 Basic Auth 读取凭据，并在 WHEP `201 Created` 响应中重写 `Location` 头以保留前缀。MediaMTX 必须启用内部读取鉴权，不能暴露其 Web UI / API 给局域网直接访问。
- WebRTC 为主；如 H.264 profile/浏览器兼容性不满足，按第 7 节风险验证 HLS 回退（HLS 可接受有延迟，不宣传为实时首选）。
- 第一期禁用公网 STUN/TURN，不提供公网/远程观看。
- MediaMTX 运行时配置（含随机凭据）写到 `$TRIM_PKGTMP/`，`0600`，退出时删除；日志不得输出密码。

### 6.4 配置

配置文件 `$TRIM_PKGETC/config.json`，带 `schema_version`，JSON 无数据库。概念结构：

```json
{
  "schema_version": 1,
  "device": {"ip": "192.168.x.x", "adb_port": 5555},
  "capture": {"resolution": "1080P", "fps": 30, "bitrate_mbps": 4, "codec": "h264"},
  "remote": {"enabled": true, "provider": "home_assistant", "ha_base_url": "...", "actions": {}}
}
```

- 只接受枚举值：分辨率 720P/1080P/4K、帧率 15/25/30、码率 2–12 Mbps、H.264。
- IP、端口、枚举、实体映射全部校验；非法值回退安全默认并报告错误。绝不把配置字符串拼进 shell。
- 写入采用临时文件 → 写入 → 原子重命名；并发更新串行化。
- HA 令牌单独存 `$TRIM_PKGETC/ha-token`（0600），不进 `config.json`、不回传浏览器、不进日志。
- 配置修改先校验再应用；仅修改遥控配置不得重启视频采集管线；影响采集/设备的修改必须走受控重启，新管线启动失败时自动回滚到先前可工作的旧配置/旧管线。
- 所有路径来自 `TRIM_PKGETC`、`TRIM_PKGVAR`、`TRIM_PKGTMP`、`TRIM_PKGHOME`、`TRIM_APPDEST` 及 `TRIM_DATA_SHARE_PATHS`（截图共享目录），不硬编码 `/vol*`。
- 升级不能删除配置和截图；卸载默认保留用户截图（若提供删除，必须向导明确告知）。
- 第一版不做截图删除：不提供 DELETE API 或删除按钮。用户可在共享目录中自行管理文件；不做自动清理，也没有保留数量上限。

### 6.5 HTTP API 与同源流代理

业务接口统一在 `/api/v1/`，流媒体同源代理挂在 `/stream/`，全部经 fnOS 统一网关。Go 路由层兼容网关保留 `/app/airtv` 前缀转发与本地无前缀访问，前端请求统一使用相对路径（`./api/v1/...`、`./stream/...`）。主要接口：

| 方法与路径 | 用途 |
|---|---|
| `GET /api/v1/status` | 强类型状态快照：设备、采集（含实际宽高/帧率）、流、最近错误、版本、同源 WHEP/HLS 相对地址 |
| `GET /api/v1/config` | 读取配置（不返回 HA 令牌） |
| `PUT /api/v1/config` | 校验并保存配置；影响采集/设备时受控重启并支持失败回滚；仅改遥控时不重启采集 |
| `POST /api/v1/service/start\|stop\|restart` | 控制采集管线 |
| `POST /api/v1/device/connect\|disconnect` | 设备连接（与管线 desired-state 同一状态机） |
| `POST /api/v1/device/test` | 测试电视 ADB 连通与授权状态（不改变持久化 desired-state） |
| `POST /api/v1/screenshots` | 手动截图 |
| `GET /api/v1/screenshots` | 历史截图列表 |
| `GET /api/v1/screenshots/{name}` | 读取截图（文件名严格校验） |
| `GET /api/v1/remote` | 遥控能力/配置状态（无令牌、无实体 ID、无原始 option） |
| `POST /api/v1/remote/actions` | 固定动作 `{"action":"left"}` |
| `POST /api/v1/remote/test` | 测试 HA 根 API |
| `PUT /api/v1/remote/config` | 写 HA 地址/令牌并热重载适配器（令牌只进不出，不重启采集） |
| `POST/PATCH/DELETE/OPTIONS /stream/whep[/*]` | WHEP 同源反代至 `127.0.0.1` MediaMTX，注入内部 Basic Auth 并重写 `Location` |
| `GET/HEAD /stream/hls/*` | 可选 HLS 回退同源反代至 `127.0.0.1` MediaMTX，注入内部 Basic Auth |

- 写操作幂等或有明确状态约束；返回当前状态与稳定错误码，不返回虚假成功。所有写操作校验 `Origin`，拒绝跨源伪造；不使用 CORS `*`。
- HTTP 响应设置 CSP（含 `frame-ancestors 'self'` 以允许 fnOS 桌面 iframe 嵌入）、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`。
- 状态查询可轮询；SSE/WebSocket 只作为通知优化，不改变状态真源。所有长连接处理客户端断开/网关超时。
- 错误返回稳定 code + 简短中文 message；不暴露内部路径、敏感配置、完整 stderr。
- 入站 API 不做通用命令执行、任意 URL 拉流或任意文件读取；不暴露 pprof/调试端口。

### 6.6 界面

四个区域：

1. **顶部状态栏**：电视名称、IP、连接状态、当前分辨率、当前帧率、版本/服务状态。
2. **实时画面**：16:9 视频，自适应；全屏/剧场模式；手动刷新播放器；画面状态提示。
3. **遥控器**：宽屏为画面右侧 320–360px 卡片；窄屏为抽屉；全屏时右上角有按钮打开抽屉。第一版主面板显示 15 个核心动作（电源、信源、静音、十字方向键上/下/左/右 + 确认、返回/主页/菜单、音量 −/+、频道 −/+），电源只有一个切换按钮；数字键、播放控制等其余已存在键表动作预留扩展。
4. **设置**：电视 IP / ADB 端口、分辨率、帧率、码率、采集管线启动/停止/重启、HA 地址/令牌/测试连接。

界面要点：

- 深色、低干扰的监控样式；视频为主角；不引入大毛玻璃；图标用内联 SVG + 文字标签；不引入外部 CDN。
- 按钮 48×48 px 起，间距 ≥ 8px，有可见焦点和键盘操作；颜色不作为唯一信号。
- 所有状态必须明确：未配置、连接中、等待电视授权、离线、启动中、直播、重连中、错误。禁止“加载中”掩盖所有情况。
- 遥控器无状态：不显示“已开机/已静音”等推断；只显示“已提交到 HA”/“未确认”。发送时禁用整组按钮，不自动重试。
- 全屏 API 在 iframe 中可能受限；必须验证。若被宿主限制，用应用内“剧场模式”作为降级（隐藏侧栏，只保留画面与退出按钮）。
- 页面的“服务启停”指采集管线，不是杀死 Go 进程；fnOS 应用中心控制 Go 服务。

### 6.7 截图

- 用 `adb exec-out screencap -p` 在电视端生成 PNG，Go 接收保存；不从 H.264 解码取帧。
- 保存到声明的共享目录 `airtv/screenshots`；先写临时文件，校验成功后原子重命名。
- 文件名用毫秒级时间戳（`YYYYMMDD-HHMMSS-mmm.png`）防同秒连点覆盖，不使用用户输入；读取时严格校验，拒绝路径穿越。第一版不提供删除界面/接口，也不自动清理，历史截图无数量上限（共享目录可由用户自行管理）。
- 截图是敏感数据：不进日志、不上传外部、不做 AI 分析；截图服务只在网关登录后可用。

### 6.8 遥控器

详细界面、动作表、实体映射、API 合同见 `docs/remote-control.md`。必须遵守：

- 浏览器 → Go `/api/v1/remote/*` → HA REST → `xiaomi_miot`（兼容 `xiaomi_home`）→ 小爱音箱 Pro → 红外 → 电视。浏览器不直接访问 HA，不接触令牌。
- 固定动作白名单：第一版主面板 15 个核心动作（`power`、`input_switch`、`mute`、`up`、`down`、`left`、`right`、`ok`、`back`、`home`、`menu`、`volume_up`、`volume_down`、`channel_up`、`channel_down`）；其余键表动作（数字、播放等）预留扩展。
- 实体与选项映射只在服务端：默认主用 `xiaomi_miot` 的 `select.remote_ir_1936366888175165441`（`select.select_option`，注意如 `NAVIGATE_LEFT`、`HOMEPAGE` 等英文 option 精确值），并兼容 `xiaomi_home` 的 `button.press` / `number.set_value`；配置可改，前端不传实体 ID 或原始 option。
- 红外单向无状态：`select` 发键后仅短暂显示选项名随即恢复 `unknown`；界面不显示推断状态，只显示“已提交到 HA”。电源只做一个切换按钮，不显示开机/关机双键。
- 不自动重试（红外命令不幂等）；一次只允许一个 in-flight 命令；超时显示“未确认”。
- HA 未配置、令牌无效、HA 不可达、实体缺失、option 被拒（400）、米家云异常都要有明确错误，且不影响采集管线。
- HA 令牌只存 `$TRIM_PKGETC/ha-token`（0600）；API 只返回 configured，不回传。请求带 `Authorization: Bearer`；禁止跨 host 重定向、校验 TLS。
- 未配置 HA 时显示“尚未配置 Home Assistant → 去设置”，不显示无效按钮。
- 当前开发电脑没有连接 HA：只用 `httptest` 假 HA 验证，真实联调等用户提供地址和令牌；不得称已联调。

### 6.9 飞牛 fnOS 打包与生命周期

- 源码目录与 fnOS 包目录分离；流水线组装 `packaging/fnos/airtv` 后调用官方 `fnpack`，不手工 zip FPK。
- 打包目录结构：`manifest`、`ICON.PNG`、`ICON_256.PNG`、`app/ui/config`、`app/ui/images/`、`cmd/*`、`config/privilege`、`config/resource`、`wizard/`。
- manifest：`appname=airtv`、`display_name=AIR_TV`、`source=thirdparty`、`desktop_uidir=ui`、`desktop_applaunchname=airtv.main`、`platform=x86`。
- 不声明 `service_port`（使用统一网关）；`checkport=false`。入口：`type=iframe`, `gatewayPrefix=/app/airtv`, `gatewaySocket=airtv.sock`, `url=/app/airtv`, `allUsers=true`。`airtv.sock` 位于 `$TRIM_APPDEST/airtv.sock`，权限须确保 fnOS 统一网关进程可读写（不可盲目设 `0600`，需按目标 fnOS 网关用户/组验证最小权限）。
- `config/privilege` 使用 `run-as=package` 专用包用户，不申请 root、USB、视频设备权限。
- `config/resource` 声明共享目录 `data-share`：`airtv/screenshots`。
- `cmd/main` 只处理 `start|stop|status`；`status` 未运行时退出码 3；`stop` 向 Go 发送 SIGTERM 并等待其回收全部子进程组（超时后再强杀）；启动失败写 `TRIM_TEMP_LOGFILE`。不得使用宽泛 `pkill`。
- 不安装 systemd unit/cron/launchd，不修改系统网络/防火墙；使用 fnOS 应用生命周期。
- NAS 开机后 fnOS 是否自动启动应用、行为如何，需要真机验证并记录。
- 第一期只做 x86；不提供 arm64 产物。

### 6.10 日志与观测

- 使用 Go 标准库结构化日志（如 `slog`），写 `$TRIM_PKGVAR/logs`，带轮转和上限。
- 记录：状态转换、组件退出码、超时、重连原因、API 错误、遥控动作结果（不记令牌/密钥）。
- 子进程 stderr/stdout 有界读取，避免管道阻塞；错误归因到组件。
- 状态快照包含：设备状态、采集状态、流状态、当前实际分辨率/帧率（可测时）、最近错误、版本。
- 不记录 ADB 私钥、HA 令牌、MediaMTX 密码、截图内容、完整配置敏感字段。
- 第一版不提供通用日志浏览 API 或日志页面：日志只落盘，`GET /api/v1/status` 返回最近错误摘要；需要完整日志时由运维在 NAS 上读取 `$TRIM_PKGVAR/logs`。

## 7. 风险与验证要点

| 风险 | 影响 | 处理 |
|---|---|---|
| 电视 ADB 能力/授权/重启后是否保持开启未知 | 采集可能不可用；重启恢复不能承诺 | Phase 0 真机确认；重启恢复用户已同意后置；失败时给出可操作 UI |
| scrcpy raw_stream 在目标电视/版本不可用 | 无法采集 | Phase 0 用官方 standalone 验证；失败先上报，不换协议 |
| raw H.264 无 PTS 导致时序问题 | 卡顿/快进 | FFmpeg wallclock 时间戳真机验证 |
| 浏览器 H.264 profile 不兼容 WebRTC | 黑屏/无法播放 | Phase 0 验证 WHEP；必要时验证 HLS 回退，不默认转码 |
| iframe 全屏 API 受限 | 无法真正全屏 | 验证 fnOS iframe；降级为应用内剧场模式 |
| 新观众拿不到关键帧 / 静止画面不出帧 | 首屏黑屏、RTMP 超时或 watchdog 误重启 | Phase 0 实测静止画面，评估 `i-frame-interval=2` 与 `repeat-previous-frame-after:long=100000`；调低 FFmpeg probesize/analyzeduration；结合息屏探测避免误杀 |
| fnOS 统一网关路径前缀与 Socket 权限不匹配 | 404 或 502 Permission denied | 服务端兼容 `/app/airtv` 前缀剥离、前端走相对路径；目标 fnOS 验证网关运行用户/组与 `airtv.sock` 权限 |
| Linux 第三方二进制兼容（glibc `adb` / 静态 `ffmpeg`） | 缺少动态库无法启动或误用不兼容许可证 | 锁定 `versions.env` 前在目标 fnOS/同 glibc 环境验证 `adb` 与静态 `ffmpeg`，随包保留许可证 |
| 4K 电视编码器不支持 | 设置 4K 失败 | 检测错误并提示；实际能力为准 |
| HA 未连接、米家云依赖 | 遥控不可用 | 只做假 HA 测试；联调等用户提供；错误明确，不影响采集 |
| 运行资源占用 | 高 CPU/内存 | 默认不转码；记录 1080P30 4 Mbps 的 CPU/RSS 基线 |
| 24 小时稳定性 | 断流 | watchdog、退避、日志、长稳测试；不能仅靠进程存活判断 |
| 签名证书/流水线缺失 | 无法发布 | 需用户提供 fnpack 证书 secret；先做可重现的无签名 CI 验证 |

## 8. 构建、测试与验收

### 8.1 构建流水线（硬性规则）

所有可交付构建只能由流水线产出。本地 build/test 只用于开发，不构成发布。目标 CI：GitHub Actions。

1. 锁定 Go、fnpack、scrcpy-server、ADB platform-tools、FFmpeg、MediaMTX 版本，校验官方下载 SHA-256，保留许可证。
2. CI：gofmt、`go vet ./...`、`go test ./...`、race 测试；前端资源若需构建也在 CI 内。
3. `CGO_ENABLED=0` 构建 `linux/amd64`，注入 tag 和 commit。
4. 组装 fnOS 打包目录，官方 `fnpack` 生成 FPK，检查包内文件/权限/manifest/JSON/许可证。
5. PR 做无签名包并明确“非发布”；tag 用 CI secret 中的 fnpack 证书签名并发布；私钥不入库/不入日志。
6. 发布只用语义化 tag（如 v0.1.0）；产物可追溯 commit 和 tag。
7. 流水线失败不能绕；不能手工上传 FPK；不能提交 dist/fpk 到 git。

### 8.2 自动化测试

- 配置校验/迁移/原子保存；IP/端口/枚举/文件名校验。
- 状态机转换、重连退避、并发重启去重、进程清理。
- API 权限/错误响应/路径穿越拒绝/WeBRTC-HLS 地址生成。
- Home Assistant 适配器：请求路径、Bearer、动作白名单、超时、失败映射、无令牌泄露、不重试。
- 遥控 UI：禁用/错误态/未配置态（假 HA）。
- 关键：用 httptest 模拟 HA；不能把假测试说成真实联调。

### 8.3 真机验收

- fnOS 安装 FPK，桌面入口，所有已登录用户可打开，start/stop/status、升级、卸载。
- 电视：ADB 连接、授权提示、scrcpy 原始流、1080P/30、参数修改、断网重连、重新授权。电视重启恢复为后置，不阻塞本期。
- 浏览器：WebRTC 播放、全屏/剧场、首帧、断流恢复、截图、历史截图；记录实际分辨率/帧率/延迟。
- 24 小时长稳无持续断流；NAS 重启自动恢复；Go 异常退出后恢复。
- 电视只有 `/data/local/tmp` 的 scrcpy-server jar，没有安装额外 APK。
- 未登录拿不到页面/API；局域网直连 MediaMTX 拿不到视频；已登录 fnOS 用户按设计允许访问。
- 记录 1080P30 4 Mbps 的 CPU/RSS 基线，默认链路无软件转码。
- HA：等用户提供地址和令牌后验证 15 个核心动作（含 `NAVIGATE_LEFT`/`HOMEPAGE` 与连按同键）、错误提示、无状态反馈、不重试；否则只能报告假 HA 结果。

默认验收阈值（除非真机证据表明不合理，否则按此写 pass/fail）：

- 首帧：管线已经 `streaming` 时，新打开页面到出现第一帧，p95 ≤ 3 秒（最大 ≤ 5 秒）。
- 端到端延迟（局域网，1080P30 4 Mbps）：记录 median/p95，目标 p95 ≤ 2 秒；这是记录项，不因未达标就谎报。
- 24 小时长稳：无人工干预；每次断流在 30 秒内自动恢复；任何单次断流不超过 60 秒；累计不可用 ≤ 1%。超限即失败，保留日志和复现事实。
- 退避重置：连续 `streaming` 60 秒后重置退避计数。

### 8.4 Phase 0 门槛（先做，然后才写产品代码）

0. 当前工作区（macOS 开发机）没有目标电视 / NAS 访问能力，仓库也还没有 `docs/phase0-report.md`。Phase 0 由用户配合在目标设备上执行，是阻塞产品代码的第一步；在它完成前只能写设计、接口草稿与假测试，不能假装已通过。
1. 电视 ADB over TCP 可以 `adb connect` + `adb get-state` 返回 `device`。
2. 首次授权必须用户在电视上确认；不做绕过。
3. `scrcpy-server.jar` push 到 `/data/local/tmp`，`app_process` 以 shell 启动，经 `adb forward` 的本机 TCP 端口稳定接收 raw H.264，并验证**静止画面**下的出帧与首帧行为。
4. 1080P/30 至少 30 分钟稳定出流。
5. 同源 WHEP 浏览器播放；H.264 profile 接受；验证 FFmpeg 封装（FLV/RTMP 或本机 RTSP 备选）与首帧延迟；否则验证 HLS。同时确认目标 fnOS 统一网关前缀转发与 Unix Socket 权限。
6. 记录 `docs/phase0-report.md`。任何失败先上报并改方案，不静默换协议。
7. 当前不阻塞、待后置：电视重启/断电后的自动重连。
8. HA 不在此门槛内；无 HA 只做假测试，不宣称联调。

## 9. 实施顺序

1. **Phase 0 真机预检**：验证 ADB、scrcpy raw_stream、FFmpeg/MediaMTX 最小链路、WHEP、H.264 兼容性。
2. **核心采集**：ADBManager + CaptureManager + FFmpeg + MediaMTX 最小管线，无 UI。
3. **Web 观看**：WHEP 播放、HLS 可选、全屏/剧场。
4. **Go 服务**：状态机、配置、日志、自动重连、HTTP API、截图。
5. **fnOS 集成**：manifest/config/privilege/resource/cmd、网关、UI、打包。
6. **遥控器**：RemoteManager + HA 适配器 + 遥控 UI + 假 HA 测试；HA 真机联调后置。
7. **流水线**：GitHub Actions 全量构建/测试/打包/签名；24 小时长稳测试。
8. **发布验收**：按第 8 节逐项记录。

## 10. 留给实现者的空间

以下细节不改变上述决定，由实现者自行选择并记录到代码/文档：

- Go 包的具体内部接口与字段命名；JSON 字段大小写；日志库细节。
- FFmpeg 精确命令行参数、MediaMTX 配置文件字段；以真机验证为准，但不得开启转码。
- WHEP 前端使用原生 WebRTC API 还是轻量 vendored 播放器；不得引入外部 CDN。
- 日志轮转大小/保留数、退避抖动细节（满足第 6.1 节范围）。
- UI 的准确间距/颜色细节（遵循第 6.6 节与 `docs/remote-control.md` 的无状态/可访问性要求）。
- 测试框架与目录结构，但需保持 Go 标准库优先、流水线可复现。

## 11. 仍未完成、但已接受后置的事项

- 电视型号、Android 版本与 ADB 重启行为：用户表示不确定，先不阻塞；真机预检时记录。
- 电视重启后的自动恢复：保留实现，不承诺；以后另行验证。
- HA 真实联调：开发电脑未连接 HA；等用户提供 HA 地址和长期令牌。
- fnOS 开发者证书和签名 secret：由用户后续提供；之前只做无签名 CI 验证。
- 目标 fnOS 版本：当前文档按现行官方文档（网关、`TRIM_*`、`allUsers`）设计；`manifest.os_min_version` 不猜，等 Phase 0/目标机实测后填实测最低版本。
- 实际 CPU/RSS 基线和 24 小时测试结果：实现后测量。

## 12. 参考

- 飞牛官方文档索引：https://developer.fnnas.com/llms.txt
- 飞牛应用框架/生命周期：https://developer.fnnas.com/docs/core-concepts/framework/
- fnOS fnpack：https://developer.fnnas.com/docs/cli/fnpack/
- fnOS 统一网关：https://developer.fnnas.com/docs/core-concepts/gateway-registration/
- scrcpy standalone raw stream：https://github.com/Genymobile/scrcpy/blob/master/doc/develop.md#standalone-server
- MediaMTX：https://github.com/bluenviron/mediamtx
- Home Assistant REST API：https://developers.home-assistant.io/docs/api/rest/
- 遥控器详细设计：`docs/remote-control.md`
- Agent 开发规范：`AGENTS.md`
