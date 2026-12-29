# AIR_TV 真机验收记录

> **状态**：`PENDING`（待在目标安卓电视与飞牛 fnOS NAS 上逐项实测并填入命令输出、指标和证据；**严禁预填 `PASS`**）

## 0. 基本信息与前置门槛

| 字段 | 实测值 |
|---|---|
| 验收总状态 | `PENDING` |
| 验收日期 | _待填写_ |
| 验收人员 | _待填写_ |
| 构建版本 / Git Tag / Commit | _待填写（仅接受 GitHub Actions 流水线产物）_ |
| FPK 文件名与 SHA-256 | _待填写_ |
| NAS 型号 / CPU / 内存 / 架构 | _待填写（`x86_64`）_ |
| fnOS 版本 | _待填写_ |
| 电视型号 / Android 版本 / ADB 地址 | _待填写_ |
| Phase 0 报告链接与状态 | [`docs/phase0-report.md`](./phase0-report.md) — `PENDING` |

---

## 1. fnOS 原生安装、桌面入口与生命周期

| 检查项 | 预期标准 | 实测结果 | 状态 |
|---|---|---|---|
| FPK 安装 | 流水线生成的 `x86` FPK 在 fnOS 应用中心成功安装 | _待填写_ | `PENDING` |
| 桌面入口 | 桌面出现 `AIR_TV`（`airtv.main`），经统一网关 `/app/airtv` 与 `airtv.sock` 打开，不开放固定 TCP 端口 | _待填写_ | `PENDING` |
| 多用户访问（`allUsers=true`） | 管理员与普通已登录 fnOS 用户均可正常打开与使用 | _待填写_ | `PENDING` |
| `cmd/main start/stop/status` | 启动、停止正常；停止后 `status` 退出码为 `3`；无残留子进程 | _待填写_ | `PENDING` |
| 应用升级 | 升级安装后 `$TRIM_PKGETC/config.json`、`ha-token` 与共享目录截图完整保留 | _待填写_ | `PENDING` |
| 应用卸载 | 默认卸载不删除共享目录 `airtv/screenshots` 下的用户截图 | _待填写_ | `PENDING` |

---

## 2. 电视 ADB 连接、scrcpy 采集与重连

| 检查项 | 预期标准 | 实测结果 | 状态 |
|---|---|---|---|
| ADB 局域网连接 | NAS 独立 ADB server（`-P`）连接电视局域网 IP，仅绑定 `-s <ip>:<port>` | _待填写_ | `PENDING` |
| 首次调试授权 | UI 明确提示“等待电视确认”；用户在电视上手动允许后进入采集（无绕过/静默授权） | _待填写_ | `PENDING` |
| scrcpy standalone 原始流 | 使用 `/data/local/tmp/airtv-scrcpy.jar`，`raw_stream=true audio=false control=false`，走 `adb forward` 本机 TCP 取流 | _待填写_ | `PENDING` |
| 基准画质（1080P / 30 FPS / 4 Mbps） | 持续稳定出流，状态栏显示实测宽高（如 `1920x1080`） | _待填写_ | `PENDING` |
| 参数修改与回滚 | 切换 720P/1080P/4K、FPS、码率走受控重启；若电视编码器拒绝（如 4K）自动回滚到先前可用配置并报明确错误 | _待填写_ | `PENDING` |
| 断网重连与重新授权 | 电视断网恢复后按退避自动重连；撤销授权后展示可操作提示，重新授权后恢复 | _待填写_ | `PENDING` |
| 电视重启/断电后恢复（后置项） | 按用户决策不阻塞本期验收；保留重连实现，不承诺无条件自动恢复 | _后置记录_ | `PENDING` |

---

## 3. 浏览器播放、全屏/剧场与截图

| 检查项 | 预期标准 | 实测结果 | 状态 |
|---|---|---|---|
| WebRTC 同源播放（WHEP） | Chrome / Edge / Safari 经同源 `./stream/whep` 正常播放；记录 H.264 profile/level 与是否需要 HLS 回退 | _待填写_ | `PENDING` |
| 全屏 / 剧场模式 | fnOS iframe 内验证全屏 API；受限时剧场模式正常降级并可退出 | _待填写_ | `PENDING` |
| 首帧延迟（管线已 `streaming`） | 多次新开页面实测：**p95 ≤ 3 秒，最大 ≤ 5 秒** | _p50 / p95 / max：待填写_ | `PENDING` |
| 端到端延迟（局域网，1080P30 4 Mbps） | 记录项（目标 p95 ≤ 2 秒；如实记录，不谎报） | _median / p95：待填写_ | `PENDING` |
| 浏览器刷新与播放器恢复 | 页面关闭不影响后台采集；手动刷新播放器不重启后台管线 | _待填写_ | `PENDING` |
| 手动截图与历史截图 | `POST /api/v1/screenshots` 生成毫秒级命名 PNG；列表按最新排序；可正常查看与下载；共享目录可见 | _待填写_ | `PENDING` |

---

## 4. 24 小时长稳验收（设计 §8.3 阈值）

执行命令示例（在目标 fnOS NAS 上运行）：

```bash
scripts/soak-test.sh \
  --duration 24h \
  --unix-socket "$TRIM_APPDEST/airtv.sock" \
  --interval 30 \
  --pid "$(cat "$TRIM_PKGVAR/airtv.pid")"
```

| 指标 | 验收阈值（设计 §8.3） | 实测值 | 状态 |
|---|---|---|---|
| 连续运行时长（无人工干预） | ≥ 24 小时 | _待填写_ | `PENDING` |
| 总采样数 / `streaming` 占比 | 记录实测值 | _待填写_ | `PENDING` |
| 断流次数与自动恢复时间 | 每次断流 ≤ 30 秒内自动恢复 | _待填写_ | `PENDING` |
| 最大单次持续非 `streaming` 时长 | **≤ 60 秒**（超限即 `FAIL`） | _待填写_ | `PENDING` |
| 累计不可用占比 | **≤ 1%**（超限即 `FAIL`） | _待填写_ | `PENDING` |
| 退避计数重置 | 连续 `streaming` 60 秒后 `attempt` 归零 | _待填写_ | `PENDING` |

```text
# 粘贴 scripts/soak-test.sh 完整 Summary 输出
```

---

## 5. NAS 重启与进程异常恢复

| 检查项 | 预期标准 | 实测结果 | 状态 |
|---|---|---|---|
| `desired_state=running` 时 NAS 重启 | NAS 重启后应用随 fnOS 生命周期恢复，并自动恢复采集管线 | _待填写_ | `PENDING` |
| `desired_state=stopped` 时重启应用/NAS | 保持 `stopped`，不得偷偷自动恢复采集 | _待填写_ | `PENDING` |
| Go 进程异常退出恢复 | `kill -9` 模拟崩溃后由 fnOS 恢复；重启后无孤儿 FFmpeg / MediaMTX / adb 占端口 | _待填写_ | `PENDING` |

---

## 6. 安全边界验证

| 检查项 | 预期标准 | 实测结果 | 状态 |
|---|---|---|---|
| 未登录访问阻断 | 未登录浏览器/请求直接访问 `/app/airtv` 与 `/app/airtv/api/v1/status` 被 fnOS 网关拦截 | _待填写_ | `PENDING` |
| 局域网直连 MediaMTX 阻断 | 局域网其他主机无法直连 MediaMTX 的 RTMP / RTSP / API / WHEP HTTP / HLS HTTP（仅绑 `127.0.0.1` 且启用内部鉴权） | _待填写_ | `PENDING` |
| 电视端无 APK 安装 | `adb shell pm list packages` 无 AIR_TV/scrcpy APK；仅 `/data/local/tmp/airtv-scrcpy.jar` | _待填写_ | `PENDING` |
| 最小权限与凭据隔离 | 以 `run-as=package` 非 root 运行；API 响应与日志均不含 HA 令牌、ADB 私钥或 MediaMTX 密码；无公网 STUN/TURN | _待填写_ | `PENDING` |

---

## 7. 资源占用基线（1080P / 30 FPS / 4 Mbps，无软件转码）

| 进程 | 实测 CPU（%） | 实测 RSS（MB） | 说明 |
|---|---|---|---|
| `airtv`（Go 主进程） | _待填写_ | _待填写_ | _待填写_ |
| `ffmpeg`（仅 `-c:v copy`） | _待填写_ | _待填写_ | 确认命令行无 `libx264` / `-vf` 转码 |
| `mediamtx` | _待填写_ | _待填写_ | _待填写_ |
| `adb` server | _待填写_ | _待填写_ | _待填写_ |
| 合计 | _待填写_ | _待填写_ | _待填写_ |

- 状态：`PENDING`

---

## 8. 遥控器验证（Home Assistant + 小爱音箱 Pro 红外）

> **重要区分**：自动化测试（`httptest` 假 HA）仅验证代码逻辑与协议格式，**不构成**真实 Home Assistant / 小爱音箱 Pro 联调通过。真实联调须待用户提供可用 HA 地址与长期访问令牌后，在目标 NAS 上逐项执行。

### 8.1 自动化假 HA 测试记录（CI / 本地 `httptest`）

| 项目 | 验证内容 | 状态 |
|---|---|---|
| `go test -race ./internal/remote/... ./internal/api/... ./internal/pipeline/...` | 15 个核心动作映射（含 `NAVIGATE_LEFT` / `HOMEPAGE`）、Bearer 令牌隔离、单次 in-flight 防并发、失败不重试、跨 host 重定向拒绝 | `PENDING`（填入实际 CI/测试输出） |

### 8.2 真实 Home Assistant + 小爱音箱 Pro 联调（目标 NAS）

| 检查项 | 预期标准 | 实测结果 | 状态 |
|---|---|---|---|
| HA 配置与连接测试 | 设置界面配置局域网 HA 地址与令牌，令牌写入 `$TRIM_PKGETC/ha-token`（`0600`），`POST /api/v1/remote/test` 通过且不重启视频采集 | _待填写_ | `PENDING` |
| 15 个核心按键逐一实测 | `power`、`input_switch`、`mute`、`up`、`down`、`left`（`NAVIGATE_LEFT`）、`right`、`ok`、`back`、`home`（`HOMEPAGE`）、`menu`、`volume_up`、`volume_down`、`channel_up`、`channel_down` 均触发电视红外响应 | _待填写_ | `PENDING` |
| 连续重复同键 | 连续多次点击 `volume_up` / `left` / `down` 均可靠发射红外 | _待填写_ | `PENDING` |
| 无状态与防连点 | 发送期间整组按钮禁用；成功只提示“已提交到 HA”，不显示“已开机/已静音”等推断状态；电源仅单一切换键 | _待填写_ | `PENDING` |
| 故障隔离与不重试 | 错误令牌 / HA 断开时给出明确错误且不自动重试，同时视频采集管线持续稳定不受影响 | _待填写_ | `PENDING` |

---

## 9. 证据链接与总结论

- GitHub Actions 流水线运行记录：_待填写_
- 长稳测试日志文件 / 终端输出：_待填写_
- 浏览器播放与截图验证记录：_待填写_
- 已知未决风险 / 后续跟进事项：
  - 电视重启/断电后 ADB 保持与自动恢复：后置验证项。
  - 其他现场发现的问题：_待填写_
- **最终验收结论**：`PENDING`
