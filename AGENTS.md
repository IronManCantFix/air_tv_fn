# AGENTS.md — AIR_TV

> 本文件面向在本仓库工作的所有 AI Agent 和人类工程师。开始工作前必须先读本文件；用户的最新明确指示优先于本文件。
>
> 当前阶段：方案评审、遥控器接口预留与真机预检。仓库中尚无产品代码、第三方二进制或构建流水线。任何实现都必须先通过第 1 节的 Phase 0 门槛。

## 0. 项目定义

**AIR_TV** 是运行在飞牛 fnOS 上的原生应用：NAS 通过局域网 ADB 连接家里的安卓电视，使用 scrcpy 获取电视屏幕的 H.264 码流，经 FFmpeg 转发到 MediaMTX，再由浏览器通过 WebRTC 实时观看。用户打开飞牛桌面中的 AIR_TV 即可查看，不依赖电脑，不需要在电视上安装 APK，不使用 Docker。AIR_TV 还提供电视遥控器：NAS 调用家庭 Home Assistant 的 REST API，由 Home Assistant 的小米音箱 Pro 红外能力控制电视。

固定标识：

| 项 | 值 |
|---|---|
| 产品显示名 | `电视投屏`（技术/项目代号仍可用 `AIR_TV`） |
| 仓库名 | `air_tv_fn` |
| fnOS appname | `airtv`（首次发布后不可改） |
| Go module | `github.com/IronManCantFix/air_tv_fn` |
| 可执行文件 | `airtv` |
| 桌面入口 ID | `airtv.main` |
| MediaMTX 路径 | `airtv` |

第一期范围：

- 单台电视、只读画面（不控制电视）；默认只视频，支持开关开启同步电视声音（Android 11+，低版本静默降级不报错，详见 `docs/adr/0003-optional-audio-quality-and-metrics.md`）。
- 1080P/30 FPS 为基准，支持 720P/1080P/4K、15/25/30 FPS、2–20 Mbps，支持关键帧间隔与码控策略调节；实际能力以电视硬件编码器为准。
- 浏览器实时播放、自适应、应用内全屏/剧场模式、手动刷新播放器、可开关实时传输监控面板（FPS/码率/延迟/丢包）。
- 手动截图并保存、查看历史截图。
- 采集管线启停、重启、自动重连、状态与日志。
- 飞牛原生安装、启停、升级；NAS 重启后恢复采集任务。
- 通过 Home Assistant + 小爱音箱 Pro 红外遥控电视：主用 `xiaomi_miot` 集成的 `select` 实体（含电源、信源、静音、上下左右/确认/返回/主页/菜单、音量±、频道± 共 15 个核心按键，并兼容 `xiaomi_home` 实体）。遥控器设计、接口和实体映射见 `docs/remote-control.md`。

明确非目标：多电视、录制、定时截图、AI 识别、电视端 APK、公网访问、Docker、数据库、复杂 Web 框架、第一阶段内引入转码、绕过 Home Assistant 直连米家云、本地红外发射器、凭空编造未在 HA 键表中的按键。不要在实现中“顺手”加入这些功能。

## 1. 开工前的 Phase 0 门槛

在编写产品代码之前，必须在目标电视和 NAS 上完成并记录真机预检。结果写入 `docs/phase0-report.md`，包含电视型号、Android 版本、ADB 端口、验证命令输出、结论和风险。

必须验证：

1. 电视开启“开发者选项 / 网络调试（ADB over TCP）”后，NAS 能用 `adb connect` 连上，`adb get-state` 返回 `device`。
2. 首次连接由用户在电视上确认“允许 USB 调试”。AIR_TV 不能绕过、伪造或静默接受该授权；必须在 UI 中提示用户到电视上确认。
3. `scrcpy-server.jar` 可以被 `adb push` 到 `/data/local/tmp`，并能通过 `app_process` 以普通 `shell` 身份启动，经 `adb forward` 的本机 TCP 端口稳定接收原始 H.264 流（验证官方 standalone `raw_stream=true` 模式，并验证静止画面场景下出帧与关键帧行为）。
4. 电视硬件编码器支持目标分辨率和帧率；验证 1080P/30 FPS 至少能持续 30 分钟稳定出流。
5. 浏览器从同源 WHEP 地址可以播放，且确认 H.264 的 profile/level 能被 Chrome/Edge/Safari 接受，同时确认 fnOS 统一网关转发路径前缀与 Unix Socket 权限模型。必要时验证 HLS 回退与本机 RTSP 推流备选。

任何一项失败都必须先上报用户并更新方案，不得静默换协议或扩大权限。Phase 0 通过前，不要搭建完整的 Go 服务、前端或 fnOS 打包工程。

电视重启/断电后的自动重连：用户已确认当前不必以此阻塞方案。保留重连实现，但任何文档或界面都不得承诺“重启后无条件自动恢复”；该场景作为后续真机验证项，验证通过后再更新验收标准。

Home Assistant 遥控：当前开发电脑没有连接 HA，不得把它当作已验证功能。遥控器实现先用 `httptest` 模拟 HA 做单测和本地页面验证；真实联调必须等用户提供可用的 HA 地址和令牌后，在目标 NAS 上单独验证并记录。

## 2. 强制架构

```text
安卓电视（无 APK 安装）
  └─ ADB over TCP（仅家庭局域网）
       └─ adb forward（NAS 本机回环端口）
            └─ scrcpy-server.jar（raw_stream=true，H.264，无音频、无控制）
                 └─ Go 采集进程（读取 H.264，写入 FFmpeg stdin）
                      └─ FFmpeg（仅封装/转发，-c:v copy，不转码）
                           └─ RTMP（仅 127.0.0.1）
                                └─ MediaMTX（RTSP/WebRTC/HLS，内部鉴权）
                                     └─ WHEP/WebRTC（浏览器）
```

必须遵守：

- **不使用 scrcpy 客户端二进制。** 直接使用官方 `scrcpy-server.jar` 的 standalone 模式。初始评估基线为 scrcpy 5.2，最终版本必须精确锁定并与 server jar 一致；不得混用版本。
- **不使用 `--record` 录屏文件再转流。** 必须使用 `raw_stream=true`，由 Go 从 TCP 读取原始 H.264。
- **不在默认链路中转码。** FFmpeg 只做 H.264 复制封装。分辨率缩放由 scrcpy 的 `max_size` 控制，不引入 `libx264` 编码。
- **不采集音频、不启用 control socket。** 参数固定 `audio=false`、`control=false`；这是第一期安全边界，也减少电视端负担。
- **scrcpy 启动参数必须包含**：`tunnel_forward=true audio=false control=false cleanup=false raw_stream=true`，并显式指定 `scid=<hex>`（配合 `adb forward tcp:<port> localabstract:scrcpy_<hex>` 避免残留 socket 冲突）、`video_codec=h264`、`max_size`、`max_fps`、`video_bit_rate`。同时评估 `video_codec_options=i-frame-interval=2,repeat-previous-frame-after:long=100000`，确保新浏览器连接无需等待默认 10 秒关键帧且静止画面不引发断流；如果目标电视编码器不接受某选项，记录并调整，不得静默忽略首帧或静止画面问题。
- **scrcpy 取流走本机 TCP 转发端口，而非 `adb shell` stdout。** `adb shell app_process` 的 stdout/stderr 仅作为组件日志异步采集；Go 必须主动连接 `127.0.0.1:<local_port>` 读取原始 H.264 流，并处理 `adb forward` 在 server 尚未 listen 时先 accept 后 EOF 的短重试逻辑。
- **Go 是唯一编排者。** Go 负责启动、监控和回收 adb、scrcpy server 对应的 `adb shell`、FFmpeg、MediaMTX；前端页面关闭不影响后台采集。Go 崩溃时由 fnOS 生命周期管理恢复，自身不得自杀式退出。
- **遥控器只由 Go 访问 Home Assistant。** 浏览器不直接连接 HA，不持有 HA 令牌；Go 通过固定动作白名单调用 HA，再由 HA 的 `xiaomi_miot`（或兼容 `xiaomi_home`）集成驱动小爱音箱 Pro 的红外。遥控器失败不得影响采集管线。
- **每次只允许一条采集管线、一台电视。** 所有状态变更通过一个串行 reconcile/状态机完成，禁止并发重启。
- **服务边界**：fnOS 应用中心控制的“服务”是 Go 进程；UI 中的“启动/停止/重启采集”控制的是采集管线（ADB → scrcpy → FFmpeg → MediaMTX → 播放），不是杀死 Go 进程本身。不要再造一套会与 fnOS 生命周期冲突的服务管理。
- **“连接/断开设备”与“启动/停止采集”共享同一个 desired-state**。重复的 API 只能做别名，不能出现设备已断开但 MediaMTX 仍在推流、或设备已连接但采集已停止的矛盾状态。
- **desired-state 要持久化**：写 `$TRIM_PKGVAR/state.json`，首次安装默认 `running`；用户点停止后存 `stopped`，之后 app 启动/NAS 重启不得自动恢复；`running` 时则自动恢复。不要再用 `service.auto_start` 制造第二套语义。
- **默认保持管线运行**，即使没有浏览器观看者；否则无法满足后台独立运行和 24 小时验收。

## 3. 关键实现约定

### 3.1 ADB 与连接

- 只允许通过局域网 TCP 连接电视；拒绝公网、组播和任意端口。配置 IP 必须是明确的单播地址，端口必须在 `1-65535`，默认 `5555`。
- NAS 侧 ADB server 必须只监听本机回环地址。推荐为 AIR_TV 使用独立的 ADB server 端口/环境（`-P <server_port>` / `ANDROID_ADB_SERVER_PORT`，禁止与电视端口混淆），所有针对目标设备的 `adb` 调用必须显式带 `-s <ip>:<port>` 防止多设备串扰；退出时回收自己启动的进程。不得使用 `adb -a` 或把 ADB server 暴露到局域网。
- ADB 私钥放在应用自己的 `$TRIM_PKGHOME/.android/` 下（通过子进程环境变量 `HOME=$TRIM_PKGHOME` 隔离，目录 `0700`、私钥 `0600`）；绝不能提交到仓库或写进日志。
- 所有 `adb` 调用都带超时和 context；`adb connect`、`adb shell`、`adb forward` 都可能挂起，必须可取消、可回收。
- 只支持标准 `adb connect` 的电视。Android 11+ 的无线调试配对流程如果目标电视确实需要，先作为一个明确的兼容性决策记录，不要私自实现复杂的配对 UI。
- 电视重启后的重连以“电视恢复网络 + ADB 仍然开启且仍被授权”为前提。无法自动完成时，UI 必须显示可操作的原因（如“电视未开启网络调试”“请在电视上确认调试授权”），而不是无限重试且只显示离线。
- 重连采用有上限的指数退避（约 1s、2s、4s……上限 30s，带少量抖动）；用户手动重连立即触发一次。稳定运行一段时间后重置退避。日志只在状态变化或降频后记录，禁止刷屏。
- 用户停止、电视离线、授权等待、视频管线异常、播放器异常必须是不同状态，不能都用“加载中”掩盖。

### 3.2 原始 H.264 与时间戳

`raw_stream=true` 会移除 scrcpy 的帧头，因此没有设备侧 PTS。必须：

- 用 FFmpeg 的输入时间戳策略（如 wallclock 时间戳）生成连续、单调的时间戳，并在真机确认不会出现快进、停顿或音画式漂移（本项目无音频，只验证视频时序）。
- 旋转/分辨率变化、SPS/PPS 变化导致 FFmpeg 或 MediaMTX 不兼容时，重启整条采集管线，不要尝试在播放中拼接不同分辨率。
- 检测 MediaMTX 输出路径的健康状态；进程存活不等于出流正常。设置保守的无数据 watchdog，且必须区分“电视静止画面/息屏休眠”与“真正断流”，不能因静态画面或息屏触发无休止重启。
- 新浏览器连接必须能在可接受时间内拿到关键帧。若默认 GOP 或静止画面不出帧导致首屏黑屏，必须从编码器参数和 FFmpeg 低探测延迟解决，不得用“刷新页面”作为唯一方案。

### 3.3 截图

- 使用 `adb exec-out screencap -p` 在电视端生成原始二进制 PNG（不要走可能做换行转换的普通 `adb shell`），NAS 只负责接收和保存；不要从 H.264 流中解码取帧（第一期不引入解码器依赖）。
- 保存到应用声明的共享目录 `airtv/screenshots`（通过 `TRIM_DATA_SHARE_PATHS` 解析），不要硬编码 `/vol*` 路径。下载到临时文件、校验成功后再原子重命名，避免半截文件。
- 截图文件名使用毫秒级时间戳（`YYYYMMDD-HHMMSS-mmm.png`）避免同秒连点覆盖，不使用用户输入；读取截图时校验文件名，禁止路径穿越。第一期不做删除界面/接口，也不自动清理。
- 截图内容属于敏感数据：不写入日志，不发送到外部，不默认做缩略图上传或 AI 分析。

### 3.4 配置、日志与持久化

- 配置只用 JSON，不使用数据库。配置必须带 schema 版本；写入采用临时文件 + 写入 + 重命名，并对并发写入串行化。
- 读取配置时校验 IP、端口、分辨率、帧率、码率、枚举值；非法值回退到安全默认值并报告错误，绝不把配置字符串拼进 shell。
- 所有路径来自 `TRIM_PKGETC`、`TRIM_PKGVAR`、`TRIM_PKGTMP`、`TRIM_PKGHOME`、`TRIM_APPDEST`，不得硬编码安装卷。
- 日志使用 Go 标准库结构化日志，写 `$TRIM_PKGVAR/logs`，带轮转和上限；记录组件、状态变化、退出码和失败原因，不记录 ADB 私钥、MediaMTX 密码、完整配置中的密钥。
- 应用升级不能删除现有配置和截图。卸载默认不删除用户截图；如果提供删除选项，必须通过 fnOS 向导明确告知。
- 子进程必须有独立进程组；停止/退出时先发送终止信号，超时后强制结束整个进程组，避免孤儿 FFmpeg/MediaMTX 占用端口。

## 4. 飞牛 fnOS 集成

### 4.1 打包结构

源码仓库与 fnOS 安装包目录分离；流水线负责组装 `packaging/fnos/airtv` 并调用官方 `fnpack`，不得手工 zip 一个 FPK。

目标打包目录（首次实现时创建）：

```text
packaging/fnos/airtv/
├── manifest
├── ICON.PNG
├── ICON_256.PNG
├── app/
│   ├── ui/
│   │   ├── config
│   │   └── images/
│   └── ...（流水线放入二进制、scrcpy-server.jar、第三方二进制）
├── cmd/
│   ├── main
│   ├── install_init / install_callback
│   ├── upgrade_init / upgrade_callback
│   ├── uninstall_init / uninstall_callback
│   └── config_init / config_callback
├── config/
│   ├── privilege
│   └── resource
└── wizard/
```

约定：

- `appname=airtv`，`display_name=电视投屏`，`source=thirdparty`，`desktop_uidir=ui`，`desktop_applaunchname=airtv.main`。
- 以 root 运行（`config/privilege` 使用 `run-as=root`），这是**唯一为「一键原地热更新」放宽的权限**，取舍与防护见 `docs/adr/0002-self-update-as-root.md`；除此之外不申请 USB、视频设备等任何不必要权限，也不新增监听端口。
- 需要用户看到和管理的截图使用 `config/resource` 的 `data-share` 声明 `airtv/screenshots`；除此之外不声明无关资源。
- 通过 fnOS 统一网关接入桌面：`app/ui/config` 中使用 `type=iframe`，`gatewayPrefix=/app/airtv`，`gatewaySocket=airtv.sock`，`url=/app/airtv/`（末尾带 `/` 确保相对路径静态资源与 API 落在 `/app/airtv/` 下，后端对无斜杠 `/app/airtv` 自动 302 跳转）。生产服务监听该 Unix Socket，不开放固定 TCP 端口，因此 manifest 不声明 `service_port`，设置 `checkport=false`。网关的入口配置和 Socket 名称必须保持版本间稳定。
- **每次打包版本号必须严格递增（+1）**：飞牛 fnOS 应用中心直接覆盖升级已安装应用时要求新包 `manifest` 的 `version` 严格高于当前已安装版本。每次打包必须使用三段数字版本号 `MAJOR.MINOR.PATCH`（如 `0.1.0` → `0.1.1` → `0.1.2`）并严格递增，不得复用相同版本号，否则用户无法直接更新。
- **网关前缀与 Socket 权限**：Go HTTP 服务必须兼容统一网关保留 `/app/airtv` 前缀转发的场景（同时支持本地开发无前缀访问），前端静态资源和 API 请求统一使用相对路径；`airtv.sock` 权限必须允许 fnOS 统一网关进程连接（不能盲目设为仅包用户可读的 `0600` 导致 502，需在目标 fnOS 确认网关属组/最小权限策略）。
- 用户已明确不限制使用范围：桌面入口使用 `allUsers=true`，所有能登录 fnOS 的用户均可打开 AIR_TV 并使用采集与遥控功能。不要额外增加管理员校验或角色限制；未登录请求仍由 fnOS 网关拦截。需要时可在日志中记录 fnOS 转发的 `X-Trim-Username`，但不能把用户 ID 当作业务权限边界。
- `cmd/main` 只负责 `start|stop|status`，status 未运行时退出码为 3；不得使用宽泛的 `pkill`。启动失败时把简短、可操作的信息写入 `TRIM_TEMP_LOGFILE`。
- 不在 fnOS 应用里安装 systemd unit、cron、launchd 或修改系统网络/防火墙；使用 fnOS 应用生命周期。NAS 开机后应用是否自动启动、以及 fnOS 对安装后应用自启动的行为，必须在真机上验证并记录。
- 用户已确认 NAS 为 x86_64。首期只构建 `linux/amd64`，manifest 使用 `platform=x86`；不提供 arm64 产物，也不声明 `platform=all`。

### 4.2 网关与媒体面的安全

- 控制 API、页面、WHEP 信令、HLS 拉流统一经过 fnOS 网关和 Go 同源反代（Go 注入 MediaMTX 内部读取凭据，并在 WHEP `201 Created` 时重写 `Location` 头适配前缀），不因为来自局域网就默认可信。
- MediaMTX 的 RTMP、RTSP、API、WebRTC HTTP 信令、HLS HTTP 接口只绑定本机 `127.0.0.1`；必须启用读取鉴权并配置 `webrtcTrustedProxies: [127.0.0.1]`，不能让局域网用户绕过 Go 直接访问 MediaMTX 的页面或 API。
- WebRTC 媒体需要 ICE；信令必须受保护，仅 WebRTC ICE 媒体端口（如 UDP `8189`）按必需范围暴露给家庭局域网。禁用公网 STUN/TURN，除非用户明确要求并同意隐私影响。第一期不提供公网/远程观看。
- 关闭 MediaMTX 自带 Web UI（或仅用于本地调试且不暴露）。前端只使用 Go 暴露的同源 WHEP/HLS 地址。
- HTTP 响应设置合理的安全头（CSP 须包含 `frame-ancestors 'self'` 以允许飞牛桌面 iframe 同源嵌入、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`）；API 不使用 CORS 通配。写请求（`POST`/`PUT`/`PATCH`/`DELETE`）必须校验 `Origin`，限制请求体大小和 HTTP 方法。
- 入站 API 不做通用命令执行、不做任意 URL 拉流、不做任意文件读取；不要暴露 pprof、调试端口或详细堆栈给普通用户。
- 故障排查日志可以含错误和组件状态，但不得含密钥、cookie、ADB 授权密钥或完整截图内容。

### 4.3 本机数据路径

| 数据 | 路径 |
|---|---|
| 配置 | `$TRIM_PKGETC/config.json` |
| 运行日志 | `$TRIM_PKGVAR/logs/` |
| 截图 | 共享目录 `airtv/screenshots`（通过 `TRIM_DATA_SHARE_PATHS`/`share/` 定位） |
| PID/运行状态 | `$TRIM_PKGVAR/` |
| ADB 密钥 | `$TRIM_PKGHOME/.android/`（应用专用，0600） |
| Home Assistant 令牌 | `$TRIM_PKGETC/ha-token`（0600，不返回前端、不写日志） |
| MediaMTX 运行时配置 | `$TRIM_PKGTMP/`，含随机凭据的文件必须 `0600`，退出时删除 |
| 临时文件 | `$TRIM_PKGTMP/` |

## 5. 源码目录与边界

目标结构（实现时创建，不要为了目录好看提前生成空壳）：

```text
.
├── AGENTS.md
├── cmd/airtv/main.go
├── internal/
│   ├── adb/          # 独立 ADB server、连接探测、-s 绑定、forward、exec-out
│   ├── api/          # 路由、前缀/Origin 校验、状态/配置/截图/遥控 API、WHEP/HLS 同源代理
│   ├── app/          # 路径解析（含 TRIM_DATA_SHARE_PATHS）、真实 Backend、主进程装配
│   ├── capture/      # scrcpy-server 参数、TCP 取流代理、H.264 SPS 探测
│   ├── config/       # JSON 配置、校验、迁移、原子保存、外部依赖检查
│   ├── logging/      # 结构化日志、大小轮转
│   ├── packaging/    # fnOS 打包配置校验测试
│   ├── pipeline/     # 串行状态机 orchestrator、退避、watchdog 与息屏状态
│   ├── proc/         # 独立进程组启动与优雅回收
│   ├── remote/       # 遥控动作注册表、Home Assistant 适配器、实体映射
│   ├── screenshot/   # 截图原子保存、列表、防路径穿越读取
│   ├── state/        # desired-state 持久化（state.json）
│   └── stream/       # FFmpeg copy 参数、MediaMTX 配置生成与反代支持
├── web/              # 原生 HTML/CSS/JS 及 embed.go（go:embed 必须在同级目录）
├── packaging/fnos/   # fnOS 打包工程
├── third_party/      # 版本锁定、校验和、许可证说明（不提交大二进制）
├── docs/             # Phase 0 报告、遥控器设计、ADR、测试记录
└── .github/workflows/ # 流水线（首次实现时创建）
```

约定：

- 模块职责按上表拆分；`api` 不直接拼命令或操作进程，`adb` 不管理 HTTP，`capture` 不写配置。跨组件通过明确接口/状态快照交互。
- 使用 Go 标准库优先。第一期不引入数据库、消息队列、Web 框架或大型 ORM。任何新依赖必须说明必要性、维护状态、许可证，并锁定版本。
- 后端编译为静态 Go 二进制（`CGO_ENABLED=0`），前端资源由 `web/embed.go` 用 `go:embed` 打入二进制（Go 禁止 `//go:embed` 跨上级目录 `..`）；运行时不需要 Node.js/Python。
- 代码标识符、日志 key、API 字段用英文；面向用户的文案默认中文。文件 UTF-8、LF。提交前运行 gofmt。
- 不把二进制、FPK、签名私钥、媒体样本、电视截图提交到仓库。
- 代码注释解释“为什么”，不重复“是什么”。状态机、超时、权限边界和进程清理逻辑必须有测试或可复现的验证步骤。

## 6. HTTP/API 约定

- 所有业务接口挂在 `/api/v1/` 下；状态接口提供设备、采集、管线、最近错误、当前实际分辨率/帧率（如果可测）和版本。
- 配置更新先校验再应用。影响采集的配置更新必须走受控重启，不热改正在运行的进程参数；重启失败要回滚到可工作的旧配置/旧管线。
- 启动、停止、重启、重连等写操作必须幂等或有明确状态约束；返回当前状态和错误码，不返回虚假成功。
- 截图上传/读取接口只允许访问共享截图目录，使用受控文件名与流式响应；下载接口不要泄露绝对路径。
- WebRTC 信令采用同源代理，提供 `WHEP` 地址和可选 HLS 地址；前端失败时能自动重连播放器，但不得因此重启后台采集管线。
- 状态查询可轮询；如引入 SSE/WebSocket，只作为通知优化，不能改变状态真源。所有长连接都要处理客户端断开和 fnOS 网关的代理超时。
- API 错误使用稳定的机器可读 code 和简短中文 message；不要把内部路径、敏感配置或完整 stderr 直接返回给浏览器。

## 7. 遥控器（Home Assistant 红外）

详细界面、动作表、配置和接口合同见 `docs/remote-control.md`。实现时遵守：

- **唯一链路**：浏览器 → Go `/api/v1/remote/*` → Home Assistant REST API → `xiaomi_miot`（兼容 `xiaomi_home`）→ 小爱音箱 Pro → 红外 → 电视。浏览器不得直接访问 HA，不得接触 HA 令牌；不得绕过 HA 直连米家云，也不得在仓库/配置中写入米家账号密码或 HA `.storage` 凭据。
- **固定动作白名单**：第一版主面板 15 个核心动作：`power`、`input_switch`、`mute`、`up`、`down`、`left`、`right`、`ok`、`back`、`home`、`menu`、`volume_up`、`volume_down`、`channel_up`、`channel_down`；数字键、播放控制等其余已存在键表动作预留扩展。请求只传 Action ID，不接受任意 service、domain、entity_id、option 或 URL。
- **实体与选项映射只在服务端**：默认主用 `xiaomi_miot` 的 `select.remote_ir_1936366888175165441`（调用 `select.select_option`），并兼容 `xiaomi_home` 的 `button.press` / `number.set_value`；映射放在配置中，UI 不需要知道实体 ID 或原始 `option`（注意键表非统一中文，如左键为 `NAVIGATE_LEFT`、主页为 `HOMEPAGE`）。
- **无状态，不假装有状态**：红外单向无状态；`select` 实体发键后仅短暂显示选项名随即回到 `unknown`，`button`/`number` 实体永远 `unknown`。界面不得显示“已开机/已关机/已静音”或其他推断状态；按钮只显示“已提交到 HA”反馈；电源只保留一个切换按钮，不做确定开/关。
- **不自动重试**：红外命令不可幂等，尤其电源/确认按键。后端不重试；前端在一次命令返回前禁用整组遥控按钮，防止双击（音量/方向连续操作由用户逐次点击）。超时只显示“未确认”，不要自动重发。
- **异常隔离**：HA 未配置、令牌无效、HA 不可达、实体缺失、option 被拒（400）、米家云异常都必须显示明确错误；遥控失败绝不能停止视频采集管线，修改遥控配置也不得重启视频采集管线。
- **令牌保护**：HA 访问令牌只存 `$TRIM_PKGETC/ha-token`（0600），只由 Go 读取并放入 `Authorization: Bearer`；API 只返回“已配置/未配置”，永不回传令牌，日志不得出现令牌。
- **预留扩展**：遥控适配器以 `RemoteController` 接口隔离；后续可增加“更多按键”折叠区（数字/播放等已存在键表）或其他 provider，但不能绕过白名单和动作注册表，不能凭空编造 HA 不存在的按键。
- **当前不可联调**：本开发电脑未连接 HA。先完成接口契约、配置默认值、`httptest` 假 HA 测试和未配置/错误态的界面；真实 HA 联调需用户提供地址和令牌。

## 8. 构建与发布流水线（硬性规则）

**所有可交付的构建产物只能由流水线产生。** 本地命令只用于开发迭代和测试，不构成发布；不得把本机 `fnpack build` 或手工复制的 FPK 上传/发布。

目标 CI 为 GitHub Actions（如用户明确指定其他 CI，再以用户指定为准）。首次实现必须创建 `.github/workflows/build.yml`，至少包含：

1. **准备/锁定**：固定 Go、fnpack、scrcpy-server、ADB platform-tools、FFmpeg、MediaMTX 版本；校验官方下载源的 SHA-256；许可证文件随产物保留。禁止使用 `latest` URL 或未经校验的二进制。
2. **检查与测试**：gofmt 检查、`go vet ./...`、`go test ./...`；对核心并发/状态逻辑运行 race 测试（Linux 上）；前端若采用需要构建的资产，还要在流水线内构建并检查产物。
3. **编译与版本递增**：`CGO_ENABLED=0`，为声明的架构构建；每次打包版本号必须严格 +1（`main` 分支与手动构建自动使用 `<manifest主次版本>.<GITHUB_RUN_NUMBER>`，如 `0.1.5` → `0.1.6`；`v*` tag 发布使用高于上一版本的语义化版本号），并将同一版本号与 git commit 注入 Go `main.version` / `main.commit` 及打包后的 `manifest`，确保飞牛应用中心可直接覆盖更新。
4. **组装与打包**：流水线把 Go 二进制、第三方二进制、scrcpy-server.jar 和前端资源放入 fnOS 打包目录，使用官方 `fnpack` 生成 FPK；检查包内文件、权限、manifest、JSON 和许可证。
5. **签名**：正式 release 使用受保护的 CI secret（`FNPACK_CERT` / `FNPACK_KEY`）中的 fnpack 开发者证书/私钥签名；PR 与 `main` 预发布（以及未配置证书时的测试 tag）使用无签名包并明确标记。禁止把私钥写入仓库或日志。
6. **发布**：推送 `main`（或 `workflow_dispatch` / 语义化 `v*` tag）直接发布正式 GitHub Release（`v<PKG_VERSION>`，标为 `Latest`，不再发 `Pre-release`），自动基于上一个 `v*` 标签生成分类更新日志并附带 `.fpk`、`.sha256`、`airtv-linux-amd64.tar.gz`、`SHA256SUMS.txt` 与完整变更对比链接。真实电视/fnOS 安装验收仍需人工完成并记录，不得用 CI 绿灯冒充实机通过。
7. **一键热更新资产**：除完整 `.fpk` 外，每次发布必须同时产出 `airtv-linux-amd64.tar.gz`（仅含 `airtv` 二进制）与 `SHA256SUMS.txt`，并在编译时用 `-X main.bundleID=<third_party/versions.env 的 sha256>` 注入底层组件版本指纹。应用内热更新只替换 Go 二进制，bundle 不一致时必须拒绝并引导用户安装完整 `.fpk`；替换前必须对新二进制执行 `--version` 冒烟测试，并保留 `<exe>.bak`。

执行要求：

- 分支保护/PR 检查以流水线为准；修复失败时修改代码或流水线，不得通过手工产物、跳过测试或关闭检查来“完成”。
- PR 触发测试与未签名构建；tag 触发签名发布；不要在一个 workflow 里根据提交信息偷偷改变产物。
- 依赖/工具升级必须通过 PR 和流水线，提交版本、SHA-256、许可证变更说明。
- 不得把 `dist/`、`.fpk` 提交到 Git；发布产物从 CI artifact/Release 获取。
- 如果流水线尚不存在，停止并先实现它；不要以“先手工出一个包验证一下”作为交付。
- 构建日志、产物名和 release 说明必须能追溯到 git 提交和标签。

## 9. 测试与验收

自动化测试至少覆盖：配置校验与迁移、原子保存、IP/端口/文件名校验、状态机转换、退避逻辑、并发重启去重、API 权限与错误响应、进程清理、WebRTC/HLS 地址生成、路径穿越拒绝、Home Assistant 适配器（请求路径、Bearer、动作白名单、超时、失败映射、令牌不泄露、不重试）、遥控界面禁用/错误态。

真实环境验收不得只在 CI 中完成，至少包括：

- 在目标飞牛设备上安装 FPK，验证桌面入口、所有已登录 fnOS 用户均可打开、生命周期 start/stop/status、升级和卸载。
- 目标电视上验证 ADB 连接、授权提示、scrcpy 原始流、1080P/30 FPS、参数修改、断网重连、重新授权场景；电视重启恢复按用户决定列为后置验证，不阻塞本期。
- 浏览器验证 WebRTC 播放、全屏/剧场模式、首帧、断流恢复、截图与历史截图；记录实际分辨率、帧率、延迟。
- 用户提供 HA 地址和令牌后，在目标 NAS 上验证 15 个核心遥控动作（含英文 option 名称与连续同键连按）、错误提示、无状态反馈与不重试；在此之前只允许报告假 HA 自动化测试，不得声称 HA 联调通过。
- 验证 NAS 重启后自动恢复、Go 进程异常退出后的服务恢复、连续运行 24 小时无持续性断流。
- 确认电视上只有 `/data/local/tmp` 下的 scrcpy-server jar，没有安装额外 APK；确认没有电视端持久化应用。
- 确认未登录请求拿不到页面/API，局域网直接访问 MediaMTX 拿不到视频或管理权限；已登录 fnOS 用户按用户决定允许访问。
- 记录 1080P/30 FPS 4 Mbps 下 NAS 的 CPU/RSS 基线，作为后续回归门槛；默认链路不得出现软件转码。

在声称“完成”“通过”“可发布”之前，必须有实际命令输出、测试记录或真机证据。不要用推测替代验收。

## 10. 参考与决策记录

- 飞牛官方 AI 文档索引：https://developer.fnnas.com/llms.txt
- fnOS 应用框架/生命周期：https://developer.fnnas.com/docs/core-concepts/framework/
- fnOS fnpack：https://developer.fnnas.com/docs/cli/fnpack/
- fnOS 统一网关：https://developer.fnnas.com/docs/core-concepts/gateway-registration/
- Home Assistant REST API：https://developers.home-assistant.io/docs/api/rest/
- AIR_TV 遥控器设计：`docs/remote-control.md`
- scrcpy standalone raw stream：https://github.com/Genymobile/scrcpy/blob/master/doc/develop.md#standalone-server
- scrcpy 录制/无窗口：https://github.com/Genymobile/scrcpy/blob/master/doc/recording.md
- MediaMTX：https://github.com/bluenviron/mediamtx

任何偏离本文件的结构性决定（协议、组件、权限、端口暴露、打包方式、构建系统）都要先在 `docs/adr/` 写 ADR，说明备选方案、权衡和真机证据，并得到用户确认后再实施。不要用“临时”方案绕过安全、权限、电视端 APK 或流水线要求。
