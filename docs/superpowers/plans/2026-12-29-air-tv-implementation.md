# AIR_TV Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 交付可安装的 AIR_TV 飞牛原生应用第一期：单台电视的 ADB / scrcpy 实时采集、WebRTC 观看、截图、状态管理，以及 Home Assistant 红外遥控器。

**Architecture:** Go 单进程管理 adb、scrcpy-server（standalone `raw_stream`）、FFmpeg（只 copy）和 MediaMTX；前端是 Go 内嵌的原生 HTML/CSS/JS。fnOS 通过统一网关用 Unix Socket 访问 Go，采集/遥控均不开放固定 TCP 端口。所有交付物由 GitHub Actions 流水线构建。

**Tech Stack:** Go 1.26（标准库优先，`CGO_ENABLED=0`）、原生 HTML/CSS/JS、fnOS fnpack、scrcpy-server、FFmpeg、MediaMTX、Home Assistant REST。

**Spec:** `docs/superpowers/specs/2026-12-29-air-tv-design.md`（辅助细节：`docs/remote-control.md`、`AGENTS.md`）

## Global Constraints

- 单台电视、只视频、只读画面；第一期不做多电视、录制、AI、公网/远程观看、Docker、数据库、Web 框架。
- 项目标识：`AIR_TV` / appname `airtv` / 入口 `airtv.main` / MediaMTX path `airtv` / Go module `github.com/IronManCantFix/air_tv_fn`。
- 只构建 `linux/amd64`，fnOS manifest `platform=x86`；不提供 arm64 产物。
- 所有能登录 fnOS 的用户均可用（`allUsers=true`）；不额外加管理员检查；未登录请求由 fnOS 网关拦截。
- fnOS 入口：`type=iframe`、`gatewayPrefix=/app/airtv`、`gatewaySocket=airtv.sock`、`url=/app/airtv`；不声明 `service_port`，`checkport=false`；以 `run-as=package` 运行，不申请 root。
- 采集只用 `scrcpy-server.jar` 的 standalone `raw_stream=true`：`tunnel_forward=true audio=false control=false cleanup=false video_codec=h264`；不得使用 scrcpy 客户端二进制、`--record` 或 control socket。
- 视频默认链路不转码：FFmpeg 只能 `-c:v copy`；MediaMTX 只经 127.0.0.1 接收 RTMP；不外发公网 STUN/TURN。
- 所有路径来自 `TRIM_PKGETC`、`TRIM_PKGVAR`、`TRIM_PKGTMP`、`TRIM_PKGHOME`、`TRIM_APPDEST`；不硬编码 `/vol*`。
- HA 令牌只存 `$TRIM_PKGETC/ha-token`（0600）；浏览器永远拿不到；远程控制只经 Go `/api/v1/remote/*` → HA REST；不直连米家云。
- 第一版遥控只有 8 个基础动作；电源只有一个切换按钮；没有方向键/确认/返回/主页。
- **所有可交付构建（FPK、签名、Release）只能由 GitHub Actions 流水线产生**；本地 build 只用于开发；不得手工上传或提交 dist/fpk。
- 所有验收结论要有命令输出、测试或真机证据；不得把假 HA 测试说成真实联调。
- Phase 0 是阻塞产品代码的门槛：`docs/phase0-report.md` 完成并通过后，才可开始 Task 2 起的代码。

## Review Focus

1. **并发/双击操作**：同一瞬间多次 start/stop（两个标签页或连点）只能产生一条采集管线，最终状态跟最后一次用户意图一致——Task 7 的 `TestEngineConcurrentRequestsStartOnce`、Task 10 的 `TestRemoteBusy` 与 Task 11 的 `TestRemoteActionBusy` 覆盖。
2. **子进程孤儿**：主进程收到 SIGTERM 或一次重启时，FFmpeg/MediaMTX/adb shell 必须整组退出，不能留下占端口的孤儿——Task 7 的 `TestProcessGroupKillsChildren` 覆盖。
3. **磁盘/权限失败**：保存配置、状态或截图时磁盘满/目录权限错，旧文件必须保持完整、不能留下半截文件——Task 2 `TestSaveFailurePreservesOriginal`、Task 9 `TestTakeNoPartialFileOnWriteError` 覆盖。
4. **恶意/异常输入**：`../` 截图名、超大请求体、非 JSON 内容不能读越界目录或拖垮服务——Task 11 `TestScreenshotPathTraversal`、`TestBodyLimit` 覆盖。
5. **外部二进制缺失/版本不对**：启动时缺 adb、ffmpeg、mediamtx 或 scrcpy-server.jar，必须显示哪个组件坏了，不能崩溃或无限重启——Task 2 的 `TestCheckDependenciesMissing` 覆盖（`internal/config/deps.go`）。

---

### Task 1: Phase 0 真机预检脚本与报告模板

**Files:**
- Create: `scripts/phase0-preflight.sh`
- Create: `scripts/phase0-preflight_test.sh`
- Create: `docs/phase0-report.md`

**Interfaces:**
- `scripts/phase0-preflight.sh --host <ip> --port <port>`：检查本地命令是否存在，执行 `adb connect` → `adb get-state`，打印可读结果；不 push/安装任何 APK。
- Exit codes: `0` connected/device，`1` adb connect/get-state 失败，`2` 参数错，`3` 缺少工具。
- `docs/phase0-report.md` 仅创建模板；当前状态必须是 `PENDING`，由用户在目标电视/NAS 上填写。

- [ ] **Step 1: 写失败的脚本测试**

`scripts/phase0-preflight_test.sh`：
```bash
#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
out="$("$root/scripts/phase0-preflight.sh" --help)"
[[ "$out" == *"--host"* ]]
if "$root/scripts/phase0-preflight.sh" >/dev/null 2>&1; then exit 1; fi
```
Run: `bash scripts/phase0-preflight_test.sh`
Expected: FAIL（脚本还不存在）。

- [ ] **Step 2: 实现脚本**

参数解析必须拒绝空 host；只接受普通 IP/端口；调用 `adb -P <port> connect "${host}:${port}"`（ADB 端口来自用户参数），随后 `adb -P <port> get-state`。工具缺失打印 `MISSING: ...` 并退出 3。不要执行 `adb push`、`adb install` 或任何电视端写操作。

- [ ] **Step 3: 运行脚本测试和语法检查**

Run: `bash -n scripts/phase0-preflight.sh && bash scripts/phase0-preflight_test.sh`
Expected: PASS。

- [ ] **Step 4: 创建 `docs/phase0-report.md` 模板**

字段至少：状态 PENDING、日期、电视型号、Android 版本、ADB 地址与端口、`adb connect`/`get-state` 命令输出、授权提示确认、scrcpy-server jar 验证、1080P30 30 分钟结果、WHEP 首帧结果、H.264 profile、HLS 回退、结论、未决风险。模板不预填 PASS。

- [ ] **Step 5: Commit**

```bash
git add scripts/phase0-preflight.sh scripts/phase0-preflight_test.sh docs/phase0-report.md
git commit -m "docs: add phase 0 preflight helper and report template"
```

> 本任务完成后暂停：等用户在目标设备上填写报告且结论为通过。报告未通过前不得执行 Task 2 起的任何产品代码任务。

---

### Task 2: Go module、配置 schema、校验与依赖检查

**Files:**
- Create: `go.mod`
- Create: `internal/config/config.go`
- Create: `internal/config/config_test.go`
- Create: `internal/config/deps.go`
- Create: `internal/config/deps_test.go`

**Interfaces:**
- `type Config struct { SchemaVersion int; Device DeviceConfig; Capture CaptureConfig; Remote RemoteConfig }`
- `type DeviceConfig struct { IP string; ADBPort int }`
- `type CaptureConfig struct { Resolution string; FPS int; BitrateMbps int; Codec string }`
- `type RemoteConfig struct { Enabled bool; Provider string; HAURL string; Actions map[string]RemoteActionConfig }`
- `type RemoteActionConfig struct { Domain string; Service string; EntityID string; Value *int }`
- `func Default() Config`
- `func Load(path string) (Config, error)`（文件不存在时返回 Default，不报错）
- `func Save(path string, cfg Config) error`（同目录临时文件 + `0600` + rename）
- `func (c Config) Validate() error`
- `func (c CaptureConfig) MaxSize() int`（720P→1280，1080P→1920，4K→3840）
- `func DefaultRemoteActions() map[string]RemoteActionConfig`：返回 `docs/remote-control.md` 第 4 节的 11 个映射（8 个基础 + power_off + 2 个 volume_step）。
- `func CheckDependencies(paths DependencyPaths) error`：提示第一个缺失/不可执行的组件（adb、ffmpeg、mediamtx、scrcpy-server.jar）。

- [ ] **Step 1: 写失败测试**

`config_test.go` 至少：
```go
func TestDefaultIsValid(t *testing.T) { if err := Default().Validate(); err != nil { t.Fatal(err) } }
func TestValidateRejectsPublicIP(t *testing.T) { ... } // 8.8.8.8、loopback、非法 IP、port 0/70000
func TestValidateRejectsCapture(t *testing.T) { ... }   // resolution/fps/bitrate/codec 各一个越界值
func TestSaveLoadRoundTrip(t *testing.T) { ... }
func TestSaveFailurePreservesOriginal(t *testing.T) { ... }
func TestDefaultRemoteActions(t *testing.T) { ... }      // len==11；power entity 以 _turn_on_a_2_5 结尾
```
`deps_test.go`：`TestCheckDependenciesMissing`——删掉四项之一，错误文本必须包含组件名；全存在时 nil。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/config/...`
Expected: FAIL（包不存在）。

- [ ] **Step 3: 实现上述接口**

约束：只接受 `720P/1080P/4K`、`15/25/30`、`2..12`、`h264`；空 IP 表示未配置（Default 可 Validate），非空 IP 必须是单播私有/链路本地地址；用 `net/netip`，不要正则拼命令。`Load` 缺文件返回 Default。`Save` 必须写 temp 后 `Sync`/`Rename`；任何写失败时原文件保持不变。`CheckDependencies` 不启动进程，只检查可执行路径/文件存在。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/config/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add go.mod internal/config/config.go internal/config/config_test.go internal/config/deps.go internal/config/deps_test.go
git commit -m "add AIR_TV config schema, validation and dependency checks"
```

---

### Task 3: 持久化 desired-state 与退避

**Files:**
- Create: `internal/state/store.go`
- Create: `internal/state/store_test.go`
- Create: `internal/pipeline/backoff.go`
- Create: `internal/pipeline/backoff_test.go`

**Interfaces:**
- `type DesiredState string`；`DesiredRunning = "running"`、`DesiredStopped = "stopped"`。
- `func NewStore(path string) *Store`；`func (s *Store) Load() (DesiredState, error)`（文件缺失返回 running）；`func (s *Store) Set(DesiredState) error`。
- `func NextBackoff(attempt int) time.Duration`：attempt 0→1s，1→2s，2→4s……cap 30s。
- `const StableResetAfter = 60 * time.Second`。

- [ ] **Step 1: 写失败测试**

`store_test.go`：`TestLoadMissingDefaultsToRunning`；`TestSetStoppedPersists`（重新 NewStore 仍 stopped）；`TestSetRejectsUnknown`；`TestSetAtomic`。
`backoff_test.go`：`TestNextBackoff` 期望 `0→1s, 1→2s, 4→16s, 5→30s, 99→30s`。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/state/... ./internal/pipeline/...`
Expected: FAIL（包不存在）。

- [ ] **Step 3: 实现**

`state.json` 只存 `{"desired_state":"running|stopped"}`；写临时文件 + rename；拒绝未知值。`NextBackoff` 不引入随机数（抖动由 orchestrator 加）；`StableResetAfter` 是常量。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/state/... ./internal/pipeline/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/state internal/pipeline/backoff.go internal/pipeline/backoff_test.go
git commit -m "add persisted desired state and reconnect backoff"
```

---

### Task 4: ADBManager（独立 ADB server、探测与转发）

**Files:**
- Create: `internal/adb/manager.go`
- Create: `internal/adb/manager_test.go`

**Interfaces:**
- `type State string`：`StateDisconnected/StateConnecting/StateAuthorized/StateUnauthorized/StateOffline/StateError`。
- `func ParseState(out string) State`：`"device"`→Authorized；`"unauthorized"`→Unauthorized；`"offline"`/空→Offline；其他错误→StateError。
- `type Runner interface { Run(ctx context.Context, args ...string) ([]byte, error) }`。
- `func NewOSRunner() Runner`（生产用 `exec.CommandContext`；测试用 fake）。
- `func NewManager(adbPath string, serverPort int, keyDir string, r Runner) *Manager`。
- `func (m *Manager) Probe(ctx context.Context, ip string, port int) (State, error)`。
- `func (m *Manager) Connect(ctx context.Context, ip string, port int) error`。
- `func (m *Manager) Disconnect(ctx context.Context, ip string, port int) error`。
- `func (m *Manager) Push(ctx context.Context, localPath, remotePath string) error`。
- `func (m *Manager) Forward(ctx context.Context, localPort int) error`；`func (m *Manager) RemoveForward(ctx context.Context, localPort int) error`；`func (m *Manager) Shell(ctx context.Context, args ...string) (io.ReadCloser, error)`。
- `func (m *Manager) Close(ctx context.Context) error`（回收自己启动的 ADB server；不杀无关进程）。

- [ ] **Step 1: 写失败测试**

`manager_test.go` 使用 fake Runner：
- `TestParseState` 对上面 4 类输出。
- `TestConnectUsesDedicatedServerPort`：fake Runner 记录的 args 必须带 `-P <serverPort>`；环境/参数不得使用 `-a`。
- `TestProbeUnauthorized`：返回 StateUnauthorized。
- `TestForwardArgs`：`forward tcp:<localPort> localabstract:scrcpy`。
- `TestPushUsesArgsNoShell`：`push <local> /data/local/tmp/airtv-scrcpy.jar` 的每个参数是独立 argv，不经过 `sh -c`。
- `TestADBCommandTimeout`：runner 阻塞时 context deadline 到达返回错误（不要 goroutine 泄漏）。
- `TestDisconnectOnlyOwnDevice`：只对传入 ip:port 执行 disconnect。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/adb/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

用 `exec.CommandContext`，**绝不拼 shell 字符串**；传给 `adb` 的每个参数独立。ADB server 端口通过 `-P`/环境指定、只绑 127.0.0.1；`keyDir` 内设置应用专用 key。给每个调用设置短超时；`Shell` 返回可被 context 取消的 stdout pipe。发现 `unauthorized` 返回 StateUnauthorized 并让上层展示“请在电视确认”。默认 8 秒超时（可配置），不要无期限等待。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/adb/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/adb
git commit -m "add ADB manager and connection probing"
```

---

### Task 5: scrcpy server 参数与 H.264 探测

**Files:**
- Create: `internal/capture/scrcpy.go`
- Create: `internal/capture/scrcpy_test.go`
- Create: `internal/capture/h264.go`
- Create: `internal/capture/h264_test.go`
- Create: `internal/capture/testdata/`（至少一个由 FFmpeg 生成/核对过的 SPS 片段）

**Interfaces:**
- `type Options struct { ServerVersion string; MaxSize, MaxFPS, Bitrate int; IFrameInterval int }`
- `func (o Options) Validate() error`
- `func ServerArgs(o Options) []string`：用于 `com.genymobile.scrcpy.Server <version>` 之后的键值参数。
- `func ProbeSPS(data []byte) (width, height int, err error)`：从 Annex B H.264 的 SPS 读分辨率。
- `type Proxy struct { ... }` / `func NewProxy(conn io.ReadCloser, dst io.Writer, onBytes func(int)) *Proxy`：可取消地把 raw stream 从 TCP 搬到 FFmpeg stdin；`io.Copy` 即可，不解析帧。

- [ ] **Step 1: 写失败测试**

`scrcpy_test.go`：
- `TestServerArgsContainsRequired`：必须含 `tunnel_forward=true`、`audio=false`、`control=false`、`cleanup=false`、`raw_stream=true`、`video_codec=h264`、`max_size=1920`、`max_fps=30`、`video_bit_rate=4000000`、`video_codec_options=i-frame-interval=2`；不得含 `record=`。
- `TestServerArgsRejectsInvalid`：max_size 不在 {1280,1920,3840}、fps 不在 {15,25,30}、bitrate 不在 2..12M。
- `h264_test.go`：`TestProbeSPSFixture` 读出 fixture 的宽高；`TestProbeSPSTruncated` 返回错误。
- `TestProxyCopiesAndStops`：输入 1KB，dst 收到 1KB，onBytes 被调用，context 取消后返回。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/capture/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

`ServerArgs` 用固定顺序键值列表；`bitrate` 用 bps (`Mbps * 1000 * 1000`)；`video_codec_options=i-frame-interval=2` 作为默认但可配置。`ProbeSPS` 实现去掉 start code、定位 NAL type 7、解析 profile/level 和 pic_width/height 的 Exp-Golomb；只需支持 Common H.264 8-bit 4:2:0。不要为读取宽高引入第三方库。Proxy 使用 `io.Copy`，记录字节数；错误要带组件名。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/capture/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/capture
git commit -m "add scrcpy raw stream arguments and H264 resolution probe"
```

---

### Task 6: FFmpeg 与 MediaMTX 配置

**Files:**
- Create: `internal/stream/ffmpeg.go`
- Create: `internal/stream/ffmpeg_test.go`
- Create: `internal/stream/mediamtx.go`
- Create: `internal/stream/mediamtx_test.go`

**Interfaces:**
- `func FFmpegArgs(rtmpURL string) []string`。
- `type MediaMTXOptions struct { RTMPPort, HLSWebPort, WebRTCPort int; Path, ReadUser, ReadPass, PublishUser, PublishPass string }`
- `func RenderMediaMTXConfig(o MediaMTXOptions) ([]byte, error)`。
- `func ValidateMediaMTXOptions(o MediaMTXOptions) error`。

- [ ] **Step 1: 写失败测试**

`ffmpeg_test.go`：`TestFFmpegArgsIsCopyOnly` 断言含 `-f h264`、`-use_wallclock_as_timestamps 1`、`-i pipe:0`、`-an`、`-c:v copy`、`-f flv`、`rtmp://127.0.0.1:<port>/airtv`；不得含 `libx264`、`-filter:v`、`-vf`。
`mediamtx_test.go`：`TestRenderConfigBindsLoopback`：RTMP/API 绑 127.0.0.1；path=`airtv`；含 read 鉴权；无公网 STUN/TURN；不出现 `webrtcAllowOrigin: '*'`；`TestRenderConfigRejectsEmptyPass`。`TestRenderConfigNoSecretInError`（错误消息不含 pass）。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/stream/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

FFmpeg 只做 copy；不要加入解码/转码参数。MediaMTX 配置必须：RTMP 仅 127.0.0.1、RTSP/API 仅 127.0.0.1、WebRTC 启用、HLS 可选、发布与读取用户随机生成、authInternalUsers 中读权限限 path airtv、无公网 STUN/TURN。随机密码由调用方生成，配置写入 `$TRIM_PKGTMP` 时 0600。`Render` 返回的 YAML 用固定模板，不要用 shell 拼。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/stream/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/stream
git commit -m "add FFmpeg copy args and MediaMTX config rendering"
```

---

### Task 7: Pipeline orchestrator、状态机与进程组清理

**Files:**
- Create: `internal/pipeline/orchestrator.go`
- Create: `internal/pipeline/orchestrator_test.go`
- Create: `internal/proc/group.go`
- Create: `internal/proc/group_test.go`

**Interfaces:**
- `type Backend interface { Connect(ctx context.Context) (adb.State, error); StartCapture(ctx context.Context) (io.ReadCloser, error); StartStream(ctx context.Context, raw io.Reader) error; Stop(ctx context.Context) error }`
- `type Status struct { Phase string; Attempt int; LastError string; UpdatedAt time.Time }`
- `func NewOrchestrator(b Backend, s *state.Store, clock func() time.Time) *Orchestrator`
- `func (o *Orchestrator) Request(ctx context.Context, desired state.DesiredState) error`
- `func (o *Orchestrator) Snapshot() Status`
- `func (o *Orchestrator) Run(ctx context.Context) error`
- `internal/proc`: `func StartGroup(ctx context.Context, name string, args []string, env []string, out, err io.Writer) (*Group, error)`；`func (g *Group) Stop(ctx context.Context) error`。
- 状态 Phase 集合：`stopped|connecting|awaiting_authorization|starting|streaming|backoff|error`。

- [ ] **Step 1: 写失败测试**

`orchestrator_test.go` 用 fake Backend：
- `TestEngineStartOrder`：先 Connect，再 StartCapture，再 StartStream；Snapshot 变 streaming。
- `TestEngineConcurrentRequestsStartOnce`：100 个并发 `Request(running)`，Backend.StartCapture 调用次数 ==1；最终 desired 是最后写入值（用 controlled clock/sequence）。
- `TestEngineNoAutoRetryAfterStop`：`Request(stopped)` 后无 backoff 重试，state 写 stopped。
- `TestEngineFailureBackoff`：StartCapture 失败后进入 backoff，下一次延迟在 [1,2] 秒区间；`NextBackoff` cap 30s。
- `TestEngineStable60sResetsAttempt`：连续 streaming 60s 后 attempt 归零。
- `TestEngineSnapshotNeverClaimsStreamingWithoutBackend`。
`group_test.go` 在 Linux 上用 `sh -c 'sleep 60 & echo $!'` 起进程并读子 pid；Stop 后 kill(pid,0) 必须 ESRCH。至少含 `TestProcessGroupKillsChildren`。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/pipeline/... ./internal/proc/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

一个串行 reconcile 循环/队列：Request 只写 desired 并叫醒；任何失败只 Stop 当前管线并安排回退；`state.Store.Set` 持久化 desired；`Run` 处理 context 取消并回收 children。`proc.StartGroup` 用 `exec.CommandContext` + `SysProcAttr{Setpgid:true}`，Stop 先 SIGTERM，超时 SIGKILL 负 pid；不要 `pkill`。不加自动重试到 Stop 后的路径。任何错误都写 Status.LastError 并按阶段分类（别全是 error）。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/pipeline/... ./internal/proc/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/pipeline/orchestrator.go internal/pipeline/orchestrator_test.go internal/proc
git commit -m "add pipeline orchestrator and process group lifecycle"
```

---

### Task 8: 应用核心：路径、真实 Backend 与日志

**Files:**
- Create: `internal/app/app.go`
- Create: `internal/app/backend.go`
- Create: `internal/app/app_test.go`
- Create: `internal/logging/logger.go`
- Create: `internal/logging/logger_test.go`

**Interfaces:**
- `type Paths struct { AppDest, ConfigDir, VarDir, TmpDir, HomeDir string }`
- `func PathsFromEnv() (Paths, error)`：读取 `TRIM_APPDEST`、`TRIM_PKGETC`、`TRIM_PKGVAR`、`TRIM_PKGTMP`、`TRIM_PKGHOME`；缺任一返回带变量名的错误，不用 `/vol*` 兜底。
- `func NewBackend(p Paths, cfg config.Config, log *slog.Logger) (pipeline.Backend, error)`：用 Task 4–6 的 package 实现 `Connect/StartCapture/StartStream/Stop`。
- `logging.Options{ Dir string; MaxBytes int64; MaxFiles int }`；`func NewLogger(opts logging.Options) (*slog.Logger, io.Closer, error)`。

- [ ] **Step 1: 写失败测试**

- `TestPathsFromEnvRequiresAll`：t.Setenv 五变量齐全时返回对应路径；少一个时报变量名；不会产生 `/vol` 字符串。
- `TestNewBackend`：配置被校验；缺 binary 时返回包含组件名的错误，不 panic。
- `TestLoggerRotates`：写超过 MaxBytes 的日志后有 2 个文件且都小于阈值附近；`Close` 不丢最后一行。
- `TestStartCaptureArgsUseRawStream`：fake `adb` record 到的 shell 调用包含 `raw_stream=true`、`audio=false`、`control=false`，且引用 `scrcpy-server.jar` 的路径。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/app/... ./internal/logging/...`
Expected: FAIL（包不存在）。

- [ ] **Step 3: 实现**

- `internal/logging`：标准库 `log/slog` JSON handler 写 file；自写 `rotatingWriter`（按大小轮转）；`0600` 日志文件。
- `internal/app/backend.go`：`Connect` 调 `adb.Manager.Connect` + `Probe`；`StartCapture` 依次做 `Push(scrcpy-server.jar 到 /data/local/tmp/airtv-scrcpy.jar)`、`Forward(localPort)`、`Shell("CLASSPATH=... app_process / com.genymobile.scrcpy.Server", args...)`，返回 stdout reader；`StartStream` 先启动 MediaMTX（写临时配置，0600），再用 `proc.StartGroup` 启动 FFmpeg，并把 raw reader 拷到其 stdin；`Stop` 先停 FFmpeg/MediaMTX/adb shell，再移除 forward。
- `NewBackend` 必须先 `CheckDependencies`；缺组件返回 `"missing adb"` 等错误。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/app/... ./internal/logging/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/app internal/logging
git commit -m "add AIR_TV paths, real backend and structured logging"
```

---

### Task 9: 截图服务与共享目录

**Files:**
- Create: `internal/screenshot/service.go`
- Create: `internal/screenshot/service_test.go`

**Interfaces:**
- `type Snapshot struct { Name string; Size int64; CreatedAt time.Time }`
- `func NewService(dir string, capture func(context.Context) ([]byte, error), now func() time.Time) *Service`
- `func (s *Service) Take(ctx context.Context) (Snapshot, error)`
- `func (s *Service) List() ([]Snapshot, error)`
- `func (s *Service) Open(name string) (io.ReadCloser, error)`

- [ ] **Step 1: 写失败测试**

- `TestTakeWritesAtomicPNG`：假 capture 返回 PNG 字节，目录里出现完成的 `YYYYMMDD-HHMMSS.png`，无 `.tmp` 残留。
- `TestTakeNoPartialFileOnWriteError`：目录只读/不存在的父目录时错误且原目录无文件。
- `TestOpenRejectsTraversal`：`../x`、`%2e%2e`、带 slash 的名字必须 ErrInvalidName。
- `TestListOnlyPNG` 排序 newest first。
- `TestTakeUsesScreencapOutput`：fake capture 被调用一次（不发 shell）。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/screenshot/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

`Capture` 由上层用 `adb exec-out screencap -p` 提供；service 不认识 adb。文件名由 `now()` 生成，不使用用户输入。临时文件在同目录，`0600`，成功后 rename。`Open` 只接受 basename，`filepath.Base` + 正则 `^\d{8}-\d{6}\.png$`。第一版不提供删除。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/screenshot/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/screenshot
git commit -m "add screenshot storage service"
```

---

### Task 10: 遥控器注册表与 Home Assistant 适配器

**Files:**
- Create: `internal/remote/remote.go`
- Create: `internal/remote/ha.go`
- Create: `internal/remote/remote_test.go`

**Interfaces:**
- `type Action string`；8 个基础常量 `ActionPower=power`、`ActionVolumeUp=volume_up`、`ActionVolumeDown=volume_down`、`ActionChannelUp=channel_up`、`ActionChannelDown=channel_down`、`ActionMuteOn=mute_on`、`ActionMuteOff=mute_off`、`ActionInputSwitch=input_switch`。
- `type Command struct { Action Action; Value int }`。
- `type Controller interface { Capabilities() []Action; Send(context.Context, Command) error; Test(context.Context) error }`。
- `type HAConfig struct { BaseURL string; Actions map[string]config.RemoteActionConfig; TokenPath string; Client *http.Client }`。
- `func NewHAController(cfg HAConfig) (*HAController, error)`。
- 错误：`ErrRemoteNotConfigured`、`ErrInvalidAction`、`ErrRemoteBusy`、`ErrHAUnreachable`、`ErrHATimeout`、`ErrHAUnauthorized`、`ErrHAEntityNotFound`、`ErrHAError`（可包装）。

- [ ] **Step 1: 写失败测试**

`httptest.Server` 测试：
- `TestHASendButtonPress`：POST path `/api/services/button/press`，Authorization `Bearer token`，body 只有 `{"entity_id":"..."}`。
- `TestHASendNumberSetValue`：`/api/services/number/set_value` body 含 `value:1`，范围 1–20。
- `TestHAInvalidActionNoRequest`：非法 action 时请求数 0，返回 invalid action。
- `TestHA401MapsUnauthorized`；`TestHATimeout`；`TestHASingleAttempt`（失败时请求数 1，不重试）。
- `TestHABadRedirectRejected`：302 到另一个 host 不许跟随。
- `TestHANoTokenInErrors`：错误/日志字符串不含 token。
- `TestRemoteBusy`：并发第 2 个返回 ErrRemoteBusy（或写明由 API 层保证，但测试要固定 owner）。
- `TestCapabilityEight`：`Capabilities()` 只含 8 个基础动作（不含 power_off/volume_step）。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/remote/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

`HAController` 从 token file 读 token；从 config actions 取 domain/service/entity；构造 `{base}/api/services/{domain}/{service}`。不要接受调用方传 URL/service/entity。HTTP client：总超时 8s，不自动重试；`CheckRedirect` 拒绝跨 host；TLS 默认验证；错误分类映射稳定错误。`Capabilities()` 只列 8 个基础动作；`power_off` 仅在配置中，不列出。
- 不把 token 放错误或 `%+v`。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/remote/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/remote
git commit -m "add Home Assistant remote controller"
```

---

### Task 11: HTTP API（状态、配置、服务、截图、遥控）与 Unix Socket

**Files:**
- Create: `internal/api/server.go`
- Create: `internal/api/server_test.go`
- Create: `internal/app/run.go`
- Create: `internal/app/run_test.go`
- Create: `cmd/airtv/main.go`

**Interfaces:**
- `type StatusView map[string]any`：至少 `device`, `capture`, `stream`, `lastError`, `version`, `webrtcUrl`, `hlsUrl`。
- `type Deps struct { Status func(context.Context) StatusView; GetConfig func(context.Context) (config.Config, error); UpdateConfig func(context.Context, config.Config) error; Control func(context.Context, string) error; Screenshots *screenshot.Service; Remote remote.Controller }`
- `func New(d Deps) http.Handler`
- `func ServeUnix(ctx context.Context, sockPath string, h http.Handler) error`
- `func Run(ctx context.Context, p Paths) error`：load config → state store → logger → backend → orchestrator → API → ServeUnix(`$TRIM_APPDEST/airtv.sock`)；处理 SIGTERM/SIGINT，取消后等待子进程组退出。
- `main`: 只处理 `--version`（打印 buildinfo）和正常运行；不实现 start/stop 子命令（那是 `cmd/main` 的职责）。
- 路由：`/api/v1/status`、`/api/v1/config` GET/PUT、`/api/v1/service/{start|stop|restart}`、`/api/v1/device/{connect|disconnect}`（别名到同一 Control）、`/api/v1/screenshots` POST/GET、`/api/v1/screenshots/{name}` GET、`/api/v1/remote` GET、`/api/v1/remote/actions` POST、`/api/v1/remote/test` POST、`/api/v1/remote/config` PUT。
- 统一 JSON error：`{"error":{"code":"...","message":"..."}}`；请求体上限 64 KiB。

- [ ] **Step 1: 写失败测试**

用 `httptest.NewRecorder`：
- `TestStatusShape`：JSON 有 `device/capture/stream/lastError/version` 键；不含 token。
- `TestConfigPutValidates`：非法 config 400，不调用 UpdateConfig；合法先 Save 再 Control。
- `TestServiceRoutes` / `TestDeviceAliases`：调用 Control 的 action 值正确。
- `TestMethodNotAllowed`；`TestBodyLimit`（>64KiB→413）。
- `TestScreenshotPathTraversal`：`/api/v1/screenshots/..%2fx`→400/404 且不读到。
- `TestRemoteActionInvalid`：未知 action 400，Remote.Send 调用 0。
- `TestRemoteActionBusy`：并发/重复请求映射 409/`remote_busy`。
- `TestNoTokenInJSON`。
- `TestRunContextCancel`：用注入的 fake Backend 启动 `Run(ctx)`，cancel 后 `Run` 返回、fake.Stop 被调用、API socket 关闭。`app.newBackend` 用包级变量作 seam。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/api/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

`http.ServeMux` + 严格 method 检查（未定义 405）；JSON 编解码带 `DisallowUnknownFields`；`http.MaxBytesReader`；对截图文件名只向 `screenshot.Service.Open` 取；所有端点都经 `ServeUnix` 在 Unix socket 上（生产不监听 TCP）；不设 CORS `*`；`ServeUnix` 需删除旧 socket、`chmod 0600`、context 取消时关闭 listener。`UpdateConfig` 成功保存后，才调用 `Control("restart")`（如果影响采集的字段变化）。API 只返回 configured 不返回 HA token。

`Run` 的顺序：config load → `state.NewStore($TRIM_PKGVAR/state.json)` → logger → `NewBackend` → `NewOrchestrator` → `api.New` → `ServeUnix` + `orchestrator.Run` goroutine → 等 ctx cancel → 停止 orchestrator → 关闭 listener。不要调用 `os.Exit`（除 main 的 flag 错误），让 defer/context 清理生效。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/api/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add internal/api internal/app/run.go internal/app/run_test.go cmd/airtv/main.go
git commit -m "add HTTP API, app run wiring and fnOS socket server"
```

---

### Task 12: 前端：状态、视频、设置、遥控器面板

**Files:**
- Create: `web/index.html`
- Create: `web/app.css`
- Create: `web/app.js`
- Create: `web/state.mjs`（纯函数，可 Node 测试）
- Create: `web/state.test.mjs`
- Create: `internal/web/embed.go`
- Create: `internal/web/embed_test.go`

**Interfaces:**
- `internal/web`: `func Handler() http.Handler` 用 `go:embed` 提供 `web/*`，只返回 Get/Head；加 CSP（不允许外部源）、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`。
- JS 纯函数：`statusLabel(status)`、`remoteAvailability(remote)`、`formatCapture(capture)` 由 `web/state.mjs` 导出。
- 页面行为：`GET /api/v1/status` 每 2 秒轮询；显示顶部状态、视频、遥控器、设置；`<video>` 通过 WHEP，失败时按 API 返回的 hlsUrl 回退；按钮 `aria-label`；48px 最小；`role=alert` 错误；无 CDN/emoji。

- [ ] **Step 1: 写失败测试**

`state.test.mjs`（`node --test`）：
- `TestStatusLabel`：`stopped`→“已停止”，`streaming`→“实时”，`awaiting_authorization`→“等待电视确认”，`error`→显示错误而不是“加载中”。
- `TestRemoteAvailability`：未配置时 false；configured 时 true。
- `TestFormatCapture`：1080P/30 → `1080P · 30 FPS`。
`embed_test.go`：`TestNoExternalURL` 扫描 HTML/CSS/JS 无 `http://`/`https://` CDN；`TestContentSecurityPolicy`；`TestIndexHasSections`（状态栏、video、遥控器、设置）。

- [ ] **Step 2: 跑测试确认失败**

Run: `node --test web/state.test.mjs && go test ./internal/web/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

原生 HTML/CSS/JS，无构建步骤。宽屏：视频左、遥控右 320–360px；窄屏：遥控抽屉；全屏/剧场模式隐藏侧栏，右上角留“遥控器”按钮。第一版按键只显示 `/api/v1/remote` 返回的 8 个；未配置显示“尚未配置 Home Assistant → 去设置”。遥控发送时整组按钮禁用，成功提示“已提交到 HA”，失败用 `role=alert` 持久提示（不自动消失、不自动重试）；**不根据 `unknown` 状态显示已开机/已静音**。设置区含 IP/端口/分辨率/FPS/码率/启停/HA URL/token（password，回显只显示已配置）/测试连接。视频无信号时显示当前状态，不用永久“加载中”。

- [ ] **Step 4: 跑测试确认通过**

Run: `node --test web/state.test.mjs && go test ./internal/web/...`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add web internal/web
git commit -m "add embedded web UI with status, video, settings and remote panel"
```

---

### Task 13: fnOS 打包与生命周期脚本

**Files:**
- Create: `packaging/fnos/airtv/manifest`
- Create: `packaging/fnos/airtv/app/ui/config`
- Create: `packaging/fnos/airtv/config/privilege`
- Create: `packaging/fnos/airtv/config/resource`
- Create: `packaging/fnos/airtv/cmd/main`
- Create: `packaging/fnos/airtv/cmd/{install_init,install_callback,upgrade_init,upgrade_callback,uninstall_init,uninstall_callback,config_init,config_callback}`
- Create: `packaging/fnos/airtv/ICON.PNG`, `ICON_256.PNG`（占位需随后替换正式图）
- Create: `packaging/fnos/airtv/wizard/.gitkeep`
- Create: `internal/packaging/packaging_test.go`（读取验证）

**Interfaces:**
- manifest 必须：`appname=airtv`、`display_name=AIR_TV`、`source=thirdparty`、`platform=x86`、`desktop_uidir=ui`、`desktop_applaunchname=airtv.main`、`checkport=false`、无 `service_port`。
- `app/ui/config`：`airtv.main` → `type=iframe`、`gatewayPrefix=/app/airtv`、`gatewaySocket=airtv.sock`、`url=/app/airtv`、`allUsers=true`。
- `config/privilege`：`run-as=package`；`config/resource`：`data-share` → `airtv/screenshots`。
- `cmd/main`：`start` 启动 Go 进程、`stop` 优雅停止子进程组、`status` 未运行 exit 3；不 `pkill`。

- [ ] **Step 1: 写失败测试**

`packaging_test.go`：解析上述文件并断言键值/无 `service_port`/无 `platform=all`/无 `allUsers=false`/`run-as=package`；grep `cmd/main` 含 `start`/`stop`/`status` 且 `status` 分支返回 3；无 `/vol` 字面量；无 `pkill`。`TestGatewayConfig` 的 `gatewaySocket` 无路径分隔符；`TestDataShare`。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/packaging/...`
Expected: FAIL。

- [ ] **Step 3: 实现**

按规范创建；`cmd/main` 使用 `TRIM_APPDEST`/`TRIM_PKGETC`/`TRIM_PKGVAR`/`TRIM_PKGTMP`/`TRIM_PKGHOME`，PID 文件写 `$TRIM_PKGVAR/airtv.pid`；启动失败写 `TRIM_TEMP_LOGFILE`；`status` 不运行 exit 3。脚本循环调用可重复；不要拥有系统级服务；不使用 root。占位 icon 可先简单 PNG，但最终需有真实 256 图标。
- 所有 lifecycle 脚本可重复执行，`stop` 必须能处理不存在 PID 文件。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/packaging/... && bash -n packaging/fnos/airtv/cmd/main`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add packaging/fnos/airtv internal/packaging
git commit -m "add fnOS packaging skeleton and lifecycle scripts"
```

---

### Task 14: 构建流水线、锁定第三方版本与签名

**Files:**
- Create: `.github/workflows/build.yml`
- Create: `third_party/versions.env`
- Create: `scripts/fetch-third-party.sh`
- Create: `scripts/build-fnos.sh`
- Create: `scripts/check-pins.sh`

**Interfaces:**
- `third_party/versions.env`：精确版本 + 官方 URL + SHA256 三个字段；禁止 `latest`。
- `build.yml` triggers：`pull_request`、`push: tags: ['v*']`；PR 做无签名检查包，tag 做签名 Release。
- pipeline stage：prepare → `gofmt -l`/`go vet`/`go test ./...`（含 race）→ `CGO_ENABLED=0 go build linux/amd64` → fetch third-party/checksum → assemble `packaging/fnos/airtv` → `fnpack build` → inspect → sign (tag) → upload artifact/release。

- [ ] **Step 1: 写失败检查**

`scripts/check-pins.sh`：扫描 `versions.env`，没有 `latest`；每条有 64 位 SHA256；没有空 URL；并断言 `.github/workflows/build.yml` 存在且含 `CGO_ENABLED=0`、`go test`、`fnpack`、`pull_request`、`tags`。先写这些断言让其 FAIL（文件不存在）。

- [ ] **Step 2: 运行确认失败**

Run: `bash scripts/check-pins.sh`
Expected: FAIL（文件不存在）。

- [ ] **Step 3: 实现**

根据设计 §8.1：锁定 Go 1.26.x、fnpack 1.3.4、scrcpy 5.2、MediaMTX 1.23.0（实际以验证后固定）、FFmpeg 与 ADB platform-tools 的确定版本/SHA。流水线：
1. checkout + setup-go；
2. install fnpack（下载并校验）；
3. `gofmt -l`、`go vet ./...`、`go test ./...`；
4. `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags ... -o build/airtv ./cmd/airtv`；
5. 下载第三方到 `third_party/cache/`（不提交大二进制），组装 `packaging/fnos/airtv/app/bin/...`，复制 `scrcpy-server.jar`；
6. `fnpack build --nosign` 生成 PR artifact；
7. tag 时从 secret 取 cert/key，`fnpack build` 签名，输出 `dist/airtv-<ver>-x86_64.fpk` + sha256；上传 Release。
权限 `contents: write` 只在 release job；其它 job `contents: read`；所有 action 固定 SHA；不得在 PR 暴露 secrets。

- [ ] **Step 4: 本地验证可运行部分并提交**

Run: `bash scripts/check-pins.sh && go test ./...`
Expected: PASS。
提交：`git add .github third_party scripts ... && git commit -m "add AIR_TV pipeline and pinned third-party build"`

---

### Task 15: 端到端测试与 24 小时长稳验收脚本

**Files:**
- Create: `scripts/soak-test.sh`
- Create: `docs/acceptance-record.md`（模板）
- Create: `internal/pipeline/integration_test.go`（fake Adb/Capture/Stream backend end-to-end API）

**Interfaces:**
- `scripts/soak-test.sh --duration 24h --url <status-url>`：每 30 秒采一次 status，记录状态、RSS/CPU（如果环境可取）和错误；计算最大断流/累计不可用，输出总结。
- `docs/acceptance-record.md` 模板包括：Phase 0、fnOS 安装、浏览器播放、截图、HA（待联调）、24h 指标、CPU/RSS、结论、证据链接。

- [ ] **Step 1: 写失败测试**

`integration_test.go`：用 fake Backend 跑完整 API：`/api/v1/status` → `streaming`；调用 `/api/v1/service/stop` → `stopped`；检查 state.json 持久化；`/api/v1/screenshots` 生成/列出；`/api/v1/remote` 未配置时 returned disabled；所有响应无 token。`TestSoakScriptSyntax` 用 `bash -n`（可在 Go test 里 exec）。
- 先确认 `go test ./internal/pipeline -run Integration` FAIL（脚本/测试缺）。

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/pipeline -run Integration`；`bash -n scripts/soak-test.sh`
Expected: FAIL（不存在）。

- [ ] **Step 3: 实现脚本和集成测试**

`soak-test.sh` 解析 duration（`24h`、`30m`），每 30s curl `status`，只在有变化/失败时记录；输出：总采样数、streaming 占比、最长 non-streaming 秒数、重启次数。按设计阈值：单次>60s 或累计>1% 标 FAIL。脚本只访问本地 loopback dev server，不接受凭据参数，也不要内嵌 secret。文档记录必须“待用户/真机填写”，不要预填 PASS。

- [ ] **Step 4: 运行通过**

Run: `go test ./internal/pipeline -run Integration && bash -n scripts/soak-test.sh`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add scripts/soak-test.sh docs/acceptance-record.md internal/pipeline/integration_test.go
git commit -m "add AIR_TV integration and soak acceptance harness"
```

---

## Plan Completion Gate

- Phase 0 report has real device output before any Task 2 code exists.
- `go test ./...`, `node --test web/state.test.mjs` pass.
- `bash scripts/check-pins.sh` passes.
- CI produces a PR FPK and tag-signed FPK; no local package is treated as a release.
- Real fnOS install and TV/browser acceptance recorded with evidence; 24h soak uses defined thresholds.
- HA live verification is recorded separately; absent that, only fake-HA tests are reported.
