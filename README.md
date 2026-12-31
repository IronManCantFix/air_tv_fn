# 电视投屏（AIR_TV）

**电视投屏**（技术/项目代号：AIR_TV）是一款运行在**飞牛 NAS（fnOS x86_64）**上的原生应用：由 NAS 在后台通过局域网 ADB 独立连接家里的安卓电视，利用 `scrcpy-server` 实时采集电视屏幕 H.264 码流，经 FFmpeg 无转码封装与 MediaMTX 分发，让你在飞牛桌面浏览器中直接实时观看电视画面；同时提供基于 **Home Assistant + 小爱音箱 Pro** 的电视红外遥控面板。

- **无需电脑长期开机**：采集与推流完全运行在飞牛 NAS 后台，关闭浏览器页面不影响后台采集。
- **电视端零 APK 安装**：不安装任何电视端应用；仅临时推送约 100 KB 的官方 `scrcpy-server.jar` 到 `/data/local/tmp`，停止即销毁。
- **不依赖 Docker / Java / Node.js**：Go 单一静态二进制 + 内嵌前端，以飞牛原生 `.fpk` 形式安装运行。
- **默认链路零转码**：FFmpeg 仅做 `-c:v copy` 封装转发，低 CPU / 内存占用。

---

## 功能特性（第一期）

- **实时观看**：1080P / 30 FPS 为基准（支持 720P / 1080P / 4K、15 / 25 / 30 FPS、2–12 Mbps，实际能力以电视硬件编码器为准），浏览器同源 WebRTC（WHEP）低延迟播放；WebRTC 媒体通道不可达时（如经域名从外网访问、UDP 8189 被拦截）自动回退到经网关的同源 HLS，支持剧场模式、全屏观看与手动刷新播放器。
- **电视连接与自愈**：局域网 ADB over TCP 连接、电视端调试授权提示、指数退避自动重连、息屏/休眠状态识别（避免静止/息屏误重启）、采集参数变更失败自动回滚。
- **手动截图**：通过 `adb exec-out screencap -p` 抓取原始 PNG，原子保存到飞牛共享目录 `airtv/screenshots`，支持页面内查看历史截图。
- **电视红外遥控**：页面右侧 15 键核心遥控器（电源、信源、静音、上/下/左/右/确认、返回/主页/菜单、音量 ±、频道 ±），通过 Home Assistant REST API 驱动小爱音箱 Pro 红外发射（主用 `xiaomi_miot` 58 键 `select` 实体，兼容 `xiaomi_home` 实体）。
- **一键在线更新**：`设置 → 在线更新` 从 GitHub Releases 检查最新版本，「立即更新并重启」由 NAS 下载约 5 MB 的轻量程序包，校验 SHA-256、自检通过后原子替换并原地重启（约 10 秒恢复，配置与截图保留）。若该版本包含 `ffmpeg` / MediaMTX 等底层组件变更，会自动拒绝并提示改用完整 `.fpk` 覆盖安装。

   > 一键更新需要应用以 root 权限运行（见 [ADR 0002](docs/adr/0002-self-update-as-root.md)），因此**首次升级到含该功能的版本仍需手动安装一次 `.fpk`**，此后即可在页面内一键更新。
- **运行日志面板**：顶栏「日志」可查看采集管线（ADB / scrcpy / FFmpeg / MediaMTX）与浏览器播放器（WHEP 协商、ICE 候选地址、HLS 回退）的最近 400 条日志，支持只看警告和错误、一键复制全部，便于远程排障。
- **飞牛原生集成**：通过 fnOS 统一网关（Unix Socket）接入桌面，复用飞牛登录态（`allUsers=true`），不开放额外固定业务 TCP 端口；`desired_state` 持久化，支持 NAS 重启后按用户意图恢复。

> **第一期明确非目标**：多电视管理、视频录制、定时截图、AI 画面识别、音频采集、公网远程观看、软件转码、绕过 HA 直连米家云。

---

## 系统架构

```text
安卓电视（无 APK 安装）
  └─ ADB over TCP（仅家庭局域网）
       └─ adb forward（NAS 本机 127.0.0.1 回环端口）
            └─ scrcpy-server.jar（standalone raw_stream=true，仅 H.264，无音频/无控制）
                 └─ Go 后台服务（airtv）
                      ├─ TCP 读取原始 H.264 + SPS 宽高探测 → FFmpeg（-c:v copy，不转码）
                      │                                         └─ 127.0.0.1 RTMP/RTSP
                      │                                              └─ MediaMTX（内部鉴权）
                      │                                                   └─ Go 同源反代 WHEP / HLS
                      │                                                        └─ fnOS 统一网关 → 浏览器
                      └─ /api/v1/remote/* → Home Assistant REST → xiaomi_miot → 小爱音箱 Pro → 红外 → 电视
```

---

## 快速开始（飞牛 fnOS x86_64）

### 1. 下载与安装

1. 前往 [GitHub Releases](https://github.com/IronManCantFix/air_tv_fn/releases) 下载最新 `.fpk` 安装包（测试期可直接使用 `preview` 预发布包）及对应的 `.sha256` 校验文件。
2. 在飞牛 fnOS **应用中心 → 手动安装** 上传 `.fpk` 完成安装。
3. 从飞牛桌面打开 **电视投屏**（入口走统一网关 `/app/airtv/`）。

> 说明：无签名预发布包在安装时可能提示“第三方/未签名应用”，仅用于个人 NAS 自测；正式签名发布需配置飞牛开发者证书 Secret（见下方流水线说明）。

### 2. 配置电视连接

1. 在安卓电视的 **系统设置 → 关于本机** 连续点击版本号开启“开发者选项”，并打开 **网络调试 / ADB 调试**。
2. 在电视投屏页面下方「设置 → 电视连接与采集」填写电视的局域网 IP 与 ADB 端口（默认 `5555`），点击 **保存采集配置** 或 **测试电视连接**。
3. 首次连接时，请在**电视屏幕上确认「允许 USB 调试」**（建议勾选始终允许此设备）。

### 3. 配置 Home Assistant 电视遥控（可选）

1. 在 Home Assistant 中接入小爱音箱 Pro 的电视红外实体：
   - 推荐：`xiaomi_miot` 云账号集成（按 `filter_did: include` 仅筛选小爱音箱 Pro），生成含 58 个选项的 `select.remote_ir_<did>` 实体（完整支持方向键、确认、返回、主页、菜单）；
   - 兼容：`xiaomi_home` 的 `button.press` / `number.set_value` 实体（可在 `config.json` 中自定义动作映射）。
2. 在 Home Assistant 用户资料页生成**长期访问令牌（Long-Lived Access Token）**。
3. 在电视投屏「设置 → 电视遥控 / Home Assistant」填入 HA 地址（如 `http://192.168.5.100:8123`）和访问令牌，保存并点击 **测试 HA 连接**。

> 注意：红外发射是单向无状态的，页面仅反馈“已提交到 HA”，不会猜测电视当前是否已开机或已静音；命令超时不自动重试，避免重复触发电源/确认键。

---

## 数据路径与安全边界

所有路径均通过飞牛环境变量动态解析，不硬编码 `/vol*`：

| 数据 | 路径 | 权限/说明 |
|---|---|---|
| 应用配置 | `$TRIM_PKGETC/config.json` | JSON（带 `schema_version`），原子写入 |
| HA 访问令牌 | `$TRIM_PKGETC/ha-token` | `0600`，仅后端读取，永不返回前端、不入日志 |
| 运行状态 | `$TRIM_PKGVAR/state.json` | 持久化 `running` / `stopped` 意图 |
| 运行日志 | `$TRIM_PKGVAR/logs/` | 结构化 JSON 日志，按大小轮转 |
| 截图文件 | 共享目录 `airtv/screenshots` | 通过 `TRIM_DATA_SHARE_PATHS` 解析，可在文件管理器访问 |
| ADB 密钥 | `$TRIM_PKGHOME/.android/` | 应用独立隔离（目录 `0700`、密钥 `0600`） |
| 网关 Socket | `$TRIM_APPDEST/airtv.sock` | 仅监听 Unix Socket，不暴露业务固定 TCP 端口 |

安全设计要点：
- 以专用包用户运行（`run-as=package`），不申请 root / USB / 视频设备权限。
- MediaMTX 的 RTMP、RTSP、API、WebRTC HTTP 信令与 HLS HTTP 仅绑定 `127.0.0.1` 并启用内部鉴权；仅 WebRTC ICE UDP 媒体端口（默认 `8189`）面向家庭局域网，禁用公网 STUN/TURN。
- 所有写请求校验 `Origin` 并限制请求体大小；静态页面启用严格 CSP（含 `frame-ancestors 'self'` 允许飞牛桌面 iframe 同源嵌入）。

---

## 本地开发与测试

环境要求：Go 1.26+（纯标准库，零外部 Go 依赖）、Node.js 22+（用于前端纯逻辑单测）。

```bash
# 格式化与静态检查
gofmt -l .
go vet ./...

# 运行全部 Go 单元测试与集成测试（带竞态检测）
go test -race ./...

# 运行全部前端 Node.js 测试
node --test web/*.test.mjs

# 运行脚本语法、Phase 0 辅助脚本与版本锁定检查
bash -n packaging/fnos/airtv/cmd/* scripts/*.sh
bash scripts/phase0-preflight_test.sh
bash scripts/check-pins.sh

# 验证 Linux amd64 静态交叉编译
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/airtv
```

### 真机预检与 24 小时长稳验收工具

- **Phase 0 预检辅助**：
  ```bash
  bash scripts/phase0-preflight.sh --host <电视IP> --port 5555 --print-steps
  ```
- **24 小时长稳采集脚本（在飞牛 NAS 上执行）**：
  ```bash
  bash scripts/soak-test.sh --duration 24h --unix-socket "$TRIM_APPDEST/airtv.sock"
  ```

---

## 构建与自动发布流水线

所有可交付 `.fpk` 安装包均由 [`.github/workflows/build.yml`](.github/workflows/build.yml) 统一构建，第三方组件版本与官方 SHA-256 锁定在 [`third_party/versions.env`](third_party/versions.env)：

| 触发事件 | 产物与行为 |
|---|---|
| `pull_request` | 全量测试 + 打包无签名检查包并上传 Actions Artifact（不发布 Release） |
| `push` 到 `main` / `workflow_dispatch` | 全量测试 + 自动更新 GitHub Pre-release **`preview`**（无签名 `.fpk` + `.sha256`） |
| `push` 语义化标签（如 `v0.1.0`） | 已配置 `FNPACK_CERT` & `FNPACK_KEY` Secrets 时产出**签名正式版 Release**；未配置时自动产出无签名 Pre-release |

---

## 项目结构与文档

```text
.
├── cmd/airtv/                # 主程序入口
├── internal/
│   ├── adb/                  # 独立 ADB server、-s 绑定、forward、exec-out、息屏探测
│   ├── api/                  # HTTP API、/app/airtv 前缀兼容、Origin 校验、Unix Socket
│   ├── app/                  # TRIM_* 路径解析、真实 Backend、主运行时装配
│   ├── capture/              # scrcpy-server 参数、TCP 取流重试、H.264 SPS 探测
│   ├── config/               # 配置 Schema、校验、原子保存、依赖预检
│   ├── logging/              # slog 结构化日志与轮转
│   ├── packaging/            # fnOS 打包清单与生命周期脚本单测
│   ├── pipeline/             # 串行状态机 Orchestrator、退避、Watchdog、端到端集成测试
│   ├── proc/                 # 独立进程组管理与优雅退出
│   ├── remote/               # 15 键动作白名单与 Home Assistant REST 适配器
│   ├── screenshot/           # 毫秒级时间戳 PNG 原子保存与防路径穿越读取
│   ├── state/                # desired_state 持久化
│   └── stream/               # FFmpeg copy 参数、MediaMTX 配置生成、WHEP/HLS 同源代理
├── web/                      # 原生 HTML/CSS/JS 前端与 go:embed 嵌入层
├── packaging/fnos/airtv/     # 飞牛 fnOS 打包工程与生命周期脚本
├── scripts/                  # Phase 0 预检、第三方下载校验、fnpack 打包、24h 长稳脚本
├── third_party/              # 第三方版本/SHA-256 锁定与许可证汇总
└── docs/                     # 设计文档、遥控器文档、实施计划、预检与验收记录模板
```

延伸阅读：
- [系统设计文档](docs/superpowers/specs/2026-12-29-air-tv-design.md)
- [遥控器界面与 HA 接口设计](docs/remote-control.md)
- [实施计划](docs/superpowers/plans/2026-12-29-air-tv-implementation.md)
- [Phase 0 真机预检报告模板](docs/phase0-report.md)
- [真机验收记录模板](docs/acceptance-record.md)
- [第三方组件许可证说明](third_party/LICENSES.md)
- [开发与协作规范（AGENTS.md）](AGENTS.md)
