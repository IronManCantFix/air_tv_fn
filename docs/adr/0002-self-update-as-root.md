# ADR 0002：以 root 运行并支持二进制原地热更新

- 状态：已接受
- 日期：2026-12-29
- 决策者：项目所有者
- 相关：`internal/update/selfupdate.go`、`packaging/fnos/airtv/config/privilege`、`.github/workflows/build.yml`

## 背景

AIR_TV 原先按最小权限原则以 `run-as: package`（飞牛专用包用户）运行。在线更新只能做到「NAS 后台下载并校验 `.fpk`，用户到飞牛应用中心手动覆盖安装」。每版约 95 MB（含 `adb`、`ffmpeg`、`MediaMTX`、`scrcpy-server.jar`），远程使用时不方便。

同仓库生态里的 `bowel_fn` 采用另一种做法：以 root 运行，从 GitHub Release 下载轻量程序包，校验后**原地替换自身可执行文件**，再 `syscall.Exec` 拉起新版本，实现一键更新。用户要求 AIR_TV 采用相同方案（方案 A）。

## 决策

1. `packaging/fnos/airtv/config/privilege` 由 `run-as: package` 改为 `run-as: root`。
2. CI 在每次发布时额外产出两个资产，与 `.fpk` 并列：
   - `airtv-linux-amd64.tar.gz`：仅含 `airtv` Go 二进制（约 10 MB → 压缩后约 5 MB）；
   - `SHA256SUMS.txt`：`.fpk` 与该 tarball 的 SHA-256。
3. 新增 `POST /api/v1/update/apply`：下载 → 校验 SHA-256 → 解包 → **冒烟测试** → 原子替换 → 优雅关闭采集管线 → `syscall.Exec` 原地重启（PID 不变，`cmd/main` 写入的 pidfile 继续有效）。
4. 保留完整 `.fpk` 更新路径：一键更新不可用或需要更新底层组件时，仍引导用户手动覆盖安装。

## 关键约束与防护

### 只换 Go 二进制，不换底层组件

`ffmpeg`、`MediaMTX`、`adb`、`scrcpy-server.jar` 只在安装 `.fpk` 时更新。为避免「新 Go 代码 + 旧 MediaMTX」这种静默不兼容，构建时注入 **bundle ID**：

- CI：`-X main.bundleID=<sha256 of third_party/versions.env>`；
- 运行时：`airtv --version` 输出 `bundle=<id>`；
- 热更新：替换前对新二进制跑 `--version` 读出其 bundle ID，与当前进程比较，**不一致则拒绝更新**并返回 `update_bundle_mismatch`，前端提示改用 `.fpk`。

同一冒烟测试同时验证新二进制可执行、架构正确、未被截断。

### 无法自动回滚

fnOS 没有守护进程替应用重启或回滚。若新二进制通过冒烟测试但运行时崩溃，应用会停在「已停止」状态，需要用户到应用中心重启或重新安装 `.fpk`。因此在替换前保留 `<exe>.bak`，并依赖冒烟测试尽量前置拦截。

### 子进程必须先回收

`adb`、`ffmpeg`、`MediaMTX` 运行在独立进程组。`syscall.Exec` 只替换进程映像，不会结束子进程，遗留进程会占住 MediaMTX 的 loopback 端口导致新实例启动失败。因此重启顺序固定为：

1. HTTP 响应先写出（用户看到「正在重启」）；
2. `cancelRun()` 停止编排器，回收全部子进程组；
3. 关闭 backend 与日志；
4. `syscall.Exec`。

### 首次仍需完整安装

权限变更只能由完整 `.fpk` 生效，因此已经安装旧版本的用户必须手动装一次带 root 权限的 `.fpk`，之后才能一键热更新。文档与更新页都明确说明这一点。

## 备选方案

| 方案 | 未采用原因 |
|---|---|
| 保持 `run-as: package` + 手动覆盖 `.fpk` | 每次 95 MB 且需人工操作，远程使用体验差 |
| `run-as: package` + 调用 `appcenter-cli` 安装 `.fpk` | 包用户无权限执行系统 CLI；且要确认未签名包的 CLI 参数行为 |
| 仅热更新 Go 二进制、不校验底层组件 | 组件升级后会出现难以定位的运行时不兼容 |
| 引入外部守护进程实现自动回滚 | 与 AGENTS.md「不安装 systemd/cron，使用 fnOS 应用生命周期」冲突 |

## 风险与缓解

| 风险 | 缓解 |
|---|---|
| 应用以 root 运行，权限面变大 | 仍只监听 Unix Socket、只连局域网 ADB 与 HA、所有外部输入保持原有校验；无新增监听端口 |
| 更新包完整性只依赖 GitHub TLS | 强制校验 Release 提供的 SHA-256；下载地址限定 GitHub HTTPS 白名单，拒绝任意 URL |
| 更新期间采集中断 | 只有 `syscall.Exec` 前后约数秒；配置、截图、`state.json` 均保留 |
| 网络不可达 / 限流 | 复用既有 update 服务的超时与错误映射，失败不改动任何文件 |

## 影响

- `AGENTS.md` 4.1 的权限约定、8 的发布约定同步更新；
- 前端「设置 → 在线更新」新增「立即更新并重启」按钮，并在不可用时显示具体原因；
- 需要真机验证：root 权限安装、一键更新后 PID 与网关 Socket 恢复、子进程无残留、`.bak` 存在。
