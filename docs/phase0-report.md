# AIR_TV Phase 0 真机预检报告

> **状态**：`PENDING`（待在目标安卓电视与飞牛 fnOS NAS 上逐项实测并填写；禁止预填 `PASS`）

## 1. 基本信息

| 字段 | 实测值 |
|---|---|
| 状态 | `PENDING` |
| 日期 | _待填写_ |
| 测试人员 | _待填写_ |
| 电视型号 | _待填写_ |
| Android 版本 | _待填写_ |
| 电视 ADB 地址与端口 | _待填写（例如 `192.168.x.x:5555`）_ |
| NAS 型号 / 架构 / fnOS 版本 | _待填写（x86_64）_ |
| 本机独立 ADB Server 端口 | _待填写（默认 `5038`）_ |
| `scrcpy-server.jar` 版本与 SHA-256 | _待填写（评估基线 `5.2`）_ |

## 2. Gate 1：`adb connect` 与 `adb get-state`

执行命令（参考 `scripts/phase0-preflight.sh --host <tv_ip> --port <tv_port> --adb-server-port 5038`）：

```text
# 粘贴实际命令与完整输出
```

- 结论：`PENDING`

## 3. Gate 2：首次授权提示确认

- 是否由用户在电视屏幕上手动确认“允许 USB 调试”：`PENDING`
- 是否存在绕过/静默授权：否（禁止）
- 授权前后 `adb get-state` 变化记录：

```text
# 粘贴授权前（unauthorized）与授权后（device）的实际输出
```

- 结论：`PENDING`

## 4. Gate 3：`scrcpy-server.jar` standalone TCP `raw_stream=true` 与静止画面实测

### 4.1 Push、Forward 与 TCP 原始流验证

- `adb push` 到 `/data/local/tmp/airtv-scrcpy.jar`：_待记录_
- `adb forward tcp:27183 localabstract:scrcpy_<scid>`：_待记录_
- `app_process` 以普通 `shell` 身份启动（`tunnel_forward=true audio=false control=false cleanup=false raw_stream=true`）：_待记录_
- 通过本机 `127.0.0.1:27183` 读取原始 H.264（非 `adb shell` stdout）：_待记录_

```text
# 粘贴 scrcpy-server 启动日志与 ffprobe 输出
```

### 4.2 静止画面出帧与首帧延迟实测

- `video_codec_options=i-frame-interval=2,repeat-previous-frame-after:long=100000` 是否被目标电视编码器接受：_待记录_
- 电视完全静止画面下是否持续出帧/按预期发送关键帧：_待记录_
- 新连接获取首帧延迟（秒）：_待记录_
- 如某选项不被电视编码器接受，记录实际报错与调整方案：_待记录_

- 结论：`PENDING`

## 5. Gate 4：1080P/30 FPS 30 分钟稳定性与 FFmpeg 封装方式

- 目标参数：`1080P` / `30 FPS` / `4 Mbps` / `H.264`
- 实际编码器输出分辨率与帧率：_待记录_
- 连续运行 30 分钟是否稳定无断流：_待记录_
- FFmpeg 封装方式：_待选择并记录（`FLV/RTMP 127.0.0.1` 或备选 `RTSP TCP 127.0.0.1`，均仅 `-c:v copy` 不转码）_
- `-use_wallclock_as_timestamps 1` 播放时序检查（是否出现快进、停顿或漂移）：_待记录_
- NAS 侧 CPU / 内存（RSS）基线：_待记录_

```text
# 粘贴 FFmpeg 命令与关键日志/资源占用记录
```

- 结论：`PENDING`

## 6. Gate 5：WHEP 播放、H.264 Profile、HLS 回退与 fnOS 集成检查

### 6.1 浏览器 WHEP 首帧与 H.264 Profile

- H.264 Profile / Level（来自 `ffprobe`）：_待记录_
- Chrome 播放与首帧延迟：_待记录_
- Edge 播放与首帧延迟：_待记录_
- Safari 播放与首帧延迟：_待记录_
- HLS 回退验证（如 WebRTC 兼容性受限或作为备选）：_待记录_

### 6.2 fnOS 统一网关路径前缀与 Socket 权限验证

- 网关转发路径前缀行为（是否保留 `/app/airtv` 前缀）：_待记录_
- `airtv.sock` 所需最小文件权限与网关进程运行用户/组：_待记录_
- 桌面 iframe 内全屏 API / 剧场模式验证：_待记录_

### 6.3 `adb` 在 fnOS 的 glibc 兼容性

```text
# 粘贴目标 fnOS 上 ldd $(command -v adb) 与 adb version 输出
```

- 结论：`PENDING`

## 7. 总结论

- Phase 0 最终结论：`PENDING`（未通过前不得宣称完成真机门槛）

## 8. 未决风险与备注

- 电视重启/断电后 ADB 是否保持开启及授权状态：按决策作为后置真机验证项，不承诺无条件自动恢复。
- Home Assistant 遥控器真实联调：开发机无 HA 环境，需用户提供可用 HA 地址与令牌后在目标 NAS 单独验证并记录。
- 其他现场发现的问题：_待填写_
