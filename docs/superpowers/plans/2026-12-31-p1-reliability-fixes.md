# P1 Reliability Fixes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 修复审查答复中的全部六类 P1 安全与可靠性问题，并保留“电视投屏”名称修改。

**Architecture:** 保留现有 Go 标准库、原生 JS 和串行 Orchestrator。仅对 Backend 增加真实就绪回调，对更新服务增加原子 apply 门闩，其他修复限定在所属模块。

**Tech Stack:** Go 1.26.2、原生 HTML/JavaScript、Node.js 内置 test runner、fnOS Shell 生命周期脚本。

**Spec:** `docs/superpowers/specs/2026-12-31-p1-reliability-fixes-design.md`

## Global Constraints

- 不新增第三方依赖，不改变固定技术标识、API 路径、采集协议和 root/发布决策。
- 每个缺陷先写失败测试并核对失败原因，再写最小实现。
- 不修改或提交第三方二进制、FPK、运行密钥和截图。
- 所有面向用户的名称保留“电视投屏”；`AIR_TV` 只作为技术/项目代号。
- 未经用户另行要求，不执行 git commit、push 或发布。

## Review Focus

- 陈旧 PID 指向无关进程：`status` 必须返回未运行，`stop` 不得发送信号（Task 1）。
- 合法截图文件名是指向目录外的 symlink：必须拒绝且不能返回目标内容（Task 2）。
- 最后一次采集连接持续 EOF/沉默：必须在截止期限后进入既有退避，而非永久 `starting`（Task 3）。
- 首批视频字节已到达但 MediaMTX 未发布：不得标记 `streaming`，超时必须可回滚/重连（Task 4）。
- 两个 apply 并发或目标版本不高于当前：只能一个执行，另一个/同版/降级必须拒绝且不能替换文件（Task 5）。
- 状态 fetch 永不 settle：超时后释放轮询锁，下一次调用可以执行（Task 6）。

---

### Task 1: fnOS PID 身份校验

**Files:**
- Modify: `packaging/fnos/airtv/cmd/main`
- Test: `internal/packaging/packaging_test.go`

**Interfaces:** 保持 `main start|stop|status` 和数字 `airtv.pid` 兼容；可增加仅含进程启动标记的辅助文件。

- [ ] 新增 `TestCmdMainRejectsUnrelatedPID`：启动受控辅助进程，仅把其 PID 写入临时 pidfile；断言 `status` 退出 3、`stop` 后辅助进程仍存活。
- [ ] 运行 `go test -count=1 ./internal/packaging -run TestCmdMainRejectsUnrelatedPID`，确认旧实现误报并失败。
- [ ] 在启动时记录进程启动标记；`is_running` 和停止路径验证 PID 与标记。旧格式 pidfile 只能用可执行文件身份做保守校验，绝不能对身份不明的 PID 发信号。
- [ ] 增加正常启动/优雅停止及自更新后同 PID 的回归验证，运行整个 `internal/packaging` 测试。

### Task 2: 截图目录约束

**Files:**
- Modify: `internal/screenshot/service.go`
- Test: `internal/screenshot/service_test.go`

**Interfaces:** `Service.Open(name string) (io.ReadCloser, error)` 签名和现有 API 不变。

- [ ] 新增 `TestOpenRejectsSymlinkEscape`：合法名称的 symlink 指向目录外 PNG，断言 `Open` 失败、reader 为空。
- [ ] 运行该测试，确认旧实现读出目录外内容而失败。
- [ ] 使用 `os.OpenRoot(s.dir)` + `Root.Open(name)`，关闭 root 并保留已打开文件；继续检查 regular file。
- [ ] 运行 `go test -race -count=1 ./internal/screenshot`，同时验证正常文件和 `..` 路径拒绝。

### Task 3: 所有采集尝试的启动期限

**Files:**
- Modify: `internal/app/backend.go`
- Test: `internal/app/backend_test.go`

**Interfaces:** `StartCapture(ctx, cfg)` 签名不变；新增最终尝试超时常量，测试可用较短注入值。

- [ ] 新增“无 fallback 的最终尝试持续 EOF/无首帧”测试，断言在测试截止期限内返回可识别错误并清理 forward/shell。
- [ ] 运行测试并确认旧实现只能靠外层 cancel 退出。
- [ ] 将每次 `startCaptureOnce` 都包在独立 `context.WithTimeout` 中；保留现有可选能力 8 秒降级，最终尝试使用独立、保守的 15 秒期限。
- [ ] 运行 `go test -race -count=1 ./internal/app ./internal/capture`，检查 fallback、取消和资源清理不回归。

### Task 4: 真实发布就绪与超时传播

**Files:**
- Modify: `internal/pipeline/orchestrator.go`
- Modify: `internal/app/backend.go`
- Test: `internal/pipeline/orchestrator_test.go`
- Test: `internal/pipeline/integration_test.go`
- Test: `internal/app/backend_test.go`
- Test: `internal/app/run_test.go`（仅适配接口）

**Interfaces:**
- `Backend.StartStream(ctx, cfg, firstChunk, raw, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error`
- `RealBackend.waitStreamPublished(...) error`：成功返回 nil，截止期限/上下文失败返回错误。

- [ ] 新增两个失败测试：未调用 `onReady` 时不得进入 `streaming`；探测超时必须从 `StartStream` 返回错误并进入既有失败/回滚路径。
- [ ] 运行测试，确认旧的 metrics/15ms 路径会误报成功，且发布超时没有传播。
- [ ] 修改接口及所有 fake；真实 Backend 的发布 goroutine 将结果送入主 select，仅在成功时调用一次 `onReady`。Orchestrator 只选择 ready、stream error 或 context cancel，删除 `defaultStartupGrace`。
- [ ] 运行 `go test -race -count=1 ./internal/pipeline ./internal/app`，覆盖延迟失败回滚、正常 ready、取消和重连。

### Task 5: 热更新门闩、版本与 bundle 校验

**Files:**
- Modify: `internal/update/selfupdate.go`
- Modify: `internal/app/run.go`（仅必要的状态映射）
- Modify: `internal/api/server.go`（仅必要的错误映射）
- Test: `internal/update/selfupdate_test.go`
- Test: `internal/api/server_test.go`

**Interfaces:** 新增 `update.ErrApplyInProgress`、`update.ErrNoUpdate`；`ApplyBinary(ctx)` 签名不变。可增加解析 `airtv --version` 输出的私有 helper。

- [ ] 分别新增并发 apply、同版、降级、缺失 bundle、版本输出与 Release 不一致测试；断言错误且原二进制不变，并发场景第二个调用立即失败。
- [ ] 运行测试并确认旧实现缺少各防护。
- [ ] 用 `sync.Mutex.TryLock` 或等价的原子状态在函数入口占用 apply，defer 释放；下载前拒绝 `!HasUpdate`；冒烟后要求解析版本等于 `info.LatestVersion`，且当前/新 bundle 非空并完全相同。
- [ ] 将新错误映射为稳定的中文 409 响应；运行 `go test -race -count=1 ./internal/update ./internal/api ./internal/app`。

### Task 6: 前端状态请求超时

**Files:**
- Create: `web/api.mjs`
- Create: `web/api.test.mjs`
- Modify: `web/app.js`
- Modify: `web/embed.go`（嵌入新增的 `api.mjs`）
- Modify: `web/embed_test.go`（验证生产 Handler 可提供该模块）
- Modify: `.github/workflows/build.yml`
- Modify: `README.md`
- Test: `web/api.test.mjs`

**Interfaces:** `apiRequest(url, options = {}, fetchImpl = globalThis.fetch)`；`options.timeoutMs` 为毫秒；`app.js` 状态请求使用 `STATUS_REQUEST_TIMEOUT_MS = 5000`。

- [ ] 用 fake fetch 新增“永不 settle 的请求在 5ms 测试超时后 abort，并能发起下一次请求”测试；另覆盖正常 JSON 和 HTTP 错误不变。
- [ ] 运行 `node --test web/api.test.mjs`，确认旧路径不可测试/无超时而失败。
- [ ] 提取真实请求函数，确保 timeout 在响应体解析后清除、外部取消可传播；`pollStatus` 传 5000ms，保留 `finally` 释放 `pollInFlight`。
- [ ] CI 与 README 改为运行全部 `web/*.test.mjs`；执行 `node --test web/*.test.mjs` 和 `go test -race -count=1 ./web`。

### Task 7: 集成验证

**Files:** 无新增产品文件。

- [ ] 审查完整 diff，确认六类 P1 和中文名称均有对应修改，没有 P2 范围蔓延。
- [ ] 运行 `gofmt` 检查、`go vet ./...`、`go test -race -count=1 ./...`。
- [ ] 运行 `node --test web/*.test.mjs`、`bash scripts/phase0-preflight_test.sh`、`bash scripts/check-pins.sh`、`bash -n packaging/fnos/airtv/cmd/* scripts/*.sh`。
- [ ] 运行 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /dev/null ./cmd/airtv`。
- [ ] 报告实际输出和未做的 fnOS/电视/HA 真机验证，不宣称真机验收通过。
