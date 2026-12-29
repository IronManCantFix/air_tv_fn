# AIR_TV 遥控器设计

> 2026-12-29 · 状态：第一版界面与接口已确认 / 待 HA 联调
>
> 目标：在 AIR_TV 的实时画面旁提供电视遥控器。NAS 不直接控制电视，而是调用家庭 Home Assistant（HA）的 REST API，由 HA 的 `xiaomi_home` 集成驱动小爱音箱 Pro 发射红外。
>
> 当前开发电脑没有连接 HA，本文是界面与接口设计，不代表已经联调或 HA 连通。

## 1. 已知条件

来自用户提供的 `HA红外遥控-电视-简版.md`：

- HA 地址：`http://192.168.5.100:8123`（仅作为待配置的默认值，最终以用户填写为准）。
- 电视虚拟遥控器 did：`ir.1936366888175165441`（`miir.tv.ir01`）。
- 11 个实体在线。所有 `button` / `number` 实体的 `state` 永远是 `unknown`，这是红外单向、无状态反馈的正常现象。
- Button 实体前缀：`button.miir_cn_ir_1936366888175165441_ir01_`
- Number 实体前缀：`number.miir_cn_ir_1936366888175165441_ir01_`
- Button 动作通过 `button.press`；音量步数通过 `number.set_value`。
- 小米红外只走米家云：断网或米家云故障时无法发射。

可用实体（用户已给出）：

| 按钮 | 实体后缀 |
|---|---|
| 开机 | `turn_on_a_2_5` |
| 关机 | `turn_off_a_2_6` |
| 音量 + | `volume_up_a_2_4` |
| 音量 − | `volume_down_a_2_3` |
| 频道 + | `channel_up_a_2_2` |
| 频道 − | `channel_down_a_2_1` |
| 打开静音 | `mute_on_a_2_7` |
| 关闭静音 | `mute_off_a_2_8` |
| 信源切换 | `input_source_switch_a_2_9` |
| 音量增加步数 | `volume_increase_p_2_1`（number，1–20） |
| 音量减小步数 | `volume_decrease_p_2_2`（number，1–20） |

**没有**方向键、确认、返回、主页、菜单、数字键实体。第一期不显示这些按钮，也不能凭空编造红外码。

## 2. 界面设计

### 2.1 桌面布局

遥控器作为实时画面的右侧卡片出现。视频是主角，遥控器宽度固定，不抢画面比例。

```text
┌──────────────────────────────────────────────────┬─────────────────────────┐
│ AIR_TV  电视 192.168.5.20  已连接  1080P · 30 FPS │  遥控器        红外 · 无状态 │
├──────────────────────────────────────────────────┤                         │
│                                                  │   ┌─────────┐  ┌──────┐  │
│                                                  │   │  电源    │  │ 信源 │  │
│                                                  │   └─────────┘  └──────┘  │
│                  实时画面 16:9                    │                         │
│                                                  │   音量           −   +  │
│                                                  │   静音      [静音] [取消静音] │
│                                                  │   频道           −   +  │
│                                                  │                         │
│                                                  │   ┌─ HA 未配置 ────────┐  │
│                                                  │   │ 前往设置配置 HA     │  │
│                                                  │   └────────────────────┘  │
└──────────────────────────────────────────────────┴─────────────────────────┘
```

- 宽屏（约 ≥ 1100 px）：右侧栏 320–360 px，粘性定位，和视频顶部对齐。
- 中等宽度：遥控器退到视频下方，仍保持两列控制区。
- 窄屏：视频工具栏增加“遥控器”按钮，打开右侧抽屉或底部面板；不要横向溢出。
- 全屏/剧场模式：默认隐藏侧栏以最大化画面；右上角保留一个“遥控器”按钮，点击后以半透明抽屉形式打开。
- 视觉风格沿用 AIR_TV 的深色监控界面：中性深色卡片、细边框、状态用文字+颜色双编码；不要用大面积毛玻璃模糊（会占用 NAS/客户端 GPU，且降低可读性）。
- 图标全部用内联 SVG（带文字标签），不用 emoji，不引入外部 CDN 字体或图标。

### 2.2 遥控器内的按键

按实际设备能力，第一版只放这些：

| 区域 | 控件 | 行为 |
|---|---|---|
| 顶行 | **电源**（大按钮） | 调用 `power`，实际映射 `turn_on_a_2_5`。这是切换码，不是“确定开机” |
| 顶行 | **信源** | 调用 `input_switch`，循环切换电视信源 |
| 音量 | `−` / `+` | 调用 `volume_down` / `volume_up`，一次一档 |
| 静音 | **静音** / **取消静音** | 分别为两个独立按钮，调用 `mute_on` / `mute_off`；不做“静音切换” |
| 频道 | `−` / `+` | 调用 `channel_down` / `channel_up`，一次一档 |

预留但第一版 UI 不显示：

- `volume_step_up` / `volume_step_down`：对应两个 number 实体，`number.set_value` 的值范围 1–20。等有明确需要时作为“高级”展开。
- `power_off`：对应 `turn_off_a_2_6`。用户已确认第一版只做一个“电源”切换按钮，不显示开机/关机双键；`power_off` 仅保留在配置和接口中。
- 方向键、确认、返回、主页、菜单：需要 HA 先提供对应实体，不能显示假按钮。

按钮文案必须描述“发出的动作”，不能暗示电视当前状态：

- ✅ `已提交到 HA` / `HA 已接受` / `电视是否响应无法确认（红外无状态）`
- ❌ `已开机`、`已静音`、`已关闭`、`音量 3/10`

### 2.3 状态和反馈

- **未配置 HA**：遥控器区域显示“尚未配置 Home Assistant”，提供“去设置”链接；不要显示能按下却无反应的按钮。
- **空/加载**：简单骨架或留白，不要显示 `unknown`。
- **发送中**：所有遥控按钮禁用，被点的按钮显示小的 loading，整个遥控区域 `aria-busy=true`；一次只允许一个命令（先按先发，不允许并发）。
- **成功**：`aria-live=polite` 的短提示，显示“已提交：音量 +”，2–4 秒后淡出；这是提交反馈，不是电视状态。
- **失败**：按键区内联显示 `role=alert` 的持久错误，不自动消失；提供“检查 HA 设置”。错误文案：
  - 未配置：`遥控器未配置，请先填写 HA 地址和令牌`
  - HA 连接失败：`无法连接 Home Assistant（192.168.5.100:8123）`
  - 认证失败：`Home Assistant 令牌无效，请重新设置`
  - 超时：`Home Assistant 未在 8 秒内响应；电视是否收到命令无法确认`
  - 实体缺失：`遥控实体不存在，请检查 HA 实体映射`
  - 其他：`Home Assistant 返回错误`
- **不自动重试**：电源、静音等红外命令不可幂等。失败后由用户决定是否再按；界面不提供自动 retry 循环。
- **不轮询 HA 状态**：不做 `/api/states` 轮询；按钮无状态，轮询既无意义又增加米家云/ HA 请求。
- 任何遥控错误都不能改变或停止视频采集状态；反之视频断流也不应隐藏可用的遥控器（但需要在顶部警示中说明“画面不可用”）。

### 2.4 设置区

新增“电视遥控 / Home Assistant”：

- `HA 地址`：`http://192.168.5.100:8123`，可编辑。
- `访问令牌`：password 输入框；保存后只显示“已配置”，不回显、不复制。
- 「测试连接」：只调用 HA 根 API 校验地址、网络和令牌，不按遥控键、不向电视发红外。
- 实体映射：第一版使用内置默认值（见第 4 节），高级用户可在 `config.json` 修改；不做花哨的实体选择器。
- 说明：“遥控通过 Home Assistant 的小米音箱 Pro 红外，依赖米家云；红外只能发送，不能确认电视是否收到。”

### 2.5 可用性

- 所有按钮是原生 `<button>`，最小点击区域 48×48 px，按钮间距 ≥ 8 px；有可见的键盘焦点和 `:focus-visible`。
- 按钮必须同时有图标 + 文字（或 `aria-label` 提供完整名称），不能只靠图标或颜色。
- 支持键盘 Enter/Space；按 Tab 的顺序从左到右、从上到下；不设置无意义的快捷键。
- 尊重 `prefers-reduced-motion`；不使用 0ms 的逻辑依赖 `transitionend`；快速状态变化以最终状态为准。
- 视觉 token 可沿用 AIR_TV 深色主题：背景 `#0F172A`、卡片 `#1B2336`、正文 `#F8FAFC`、次要文字 `#94A3B8`、边框 `#475569`、正常/在线 `#22C55E`、警告 `#F59E0B`、错误 `#EF4444`。颜色不是唯一信号。

## 3. 架构与边界

```text
 浏览器（同源页面）
      │  POST /api/v1/remote/actions {"action":"volume_up"}
      ▼
 Go  API + RemoteController
      │  POST http://<HA>:8123/api/services/button/press
      │  Authorization: Bearer <ha-token>
      ▼
 Home Assistant（xiaomi_home）
      │
 小爱音箱 Pro ──红外──▶ 电视
```

- 浏览器只知道动作名，不知道 HA 令牌、实体 ID 或 HA 地址（设置页由用户填写后提交给 Go）。
- Go 是唯一运行 `RemoteController` 的位置；禁止前端 `fetch` HA。
- 遥控器独立于采集管线：HA 失败不影响 ADB/scrcpy/FFmpeg/MediaMTX。
- 不引入 HA WebSocket、状态订阅或事件流；第一期只需要 REST。
- 不在 Go 中实现小米红外协议、米家云登录，也不在 NAS 上接本地红外发射器。

## 4. 动作与 HA 实体映射

动作 ID 是稳定的接口名；HA 实体 ID 是配置值，可以替换。

定义前缀：

```text
BTN = button.miir_cn_ir_1936366888175165441_ir01_
NUM = number.miir_cn_ir_1936366888175165441_ir01_
```

默认映射（`docs` 中的用户输出）：

| Action ID | UI 标签 | HA 调用 | 实体 |
|---|---|---|---|
| `power` | 电源（切换） | `button.press` | `BTN + turn_on_a_2_5` |
| `power_off` | 预留，不显示 | `button.press` | `BTN + turn_off_a_2_6` |
| `volume_up` | 音量 + | `button.press` | `BTN + volume_up_a_2_4` |
| `volume_down` | 音量 − | `button.press` | `BTN + volume_down_a_2_3` |
| `channel_up` | 频道 + | `button.press` | `BTN + channel_up_a_2_2` |
| `channel_down` | 频道 − | `button.press` | `BTN + channel_down_a_2_1` |
| `mute_on` | 静音 | `button.press` | `BTN + mute_on_a_2_7` |
| `mute_off` | 取消静音 | `button.press` | `BTN + mute_off_a_2_8` |
| `input_switch` | 信源 | `button.press` | `BTN + input_source_switch_a_2_9` |
| `volume_step_up` | 预留，不显示 | `number.set_value` value 1–20 | `NUM + volume_increase_p_2_1` |
| `volume_step_down` | 预留，不显示 | `number.set_value` value 1–20 | `NUM + volume_decrease_p_2_2` |

说明：

- `turn_on` 与 `turn_off` 很可能是同一个红外切换码。用户已确认第一版只把 `power` 放到 UI，调用 `turn_on_a_2_5`，不把它的结果当作“已开机”。`power_off` 只保留在配置和接口中，不显示为按钮。
- `mute_on` / `mute_off` 保持两个独立按钮：无状态可读，不能做可靠的 mute toggle。
- 每次 `volume_up` / `volume_down` 只调一次 button，不自动重复；需要连续调由用户逐次点击。
- 值类型：`button.press` 只带 `entity_id`；`number.set_value` 必须带 `value`，范围 1–20，由 Go 再次校验。
- 新增动作（如方向键）必须先有 HA 实体，再在服务端动作注册表和 UI 能力表中加入；不允许客户端传入任意实体。
- HA REST 路径固定为：
  - `POST {haBaseUrl}/api/services/button/press`
  - `POST {haBaseUrl}/api/services/number/set_value`
  - `GET {haBaseUrl}/api/`（仅测试连接）

## 5. 服务端接口合同

Go 内部建议的抽象（实现时可微调命名，语义不变）：

```go
type Action string

type Command struct {
    Action Action
    Value  int // 仅 volume_step_* 使用；其他动作忽略
}

type Controller interface {
    Capabilities() []Action
    Send(ctx context.Context, cmd Command) error
    Test(ctx context.Context) error
}
```

`HomeAssistantController` 是第一期唯一实现：从配置的动作表里查 `{domain, service, entity_id, value}`，构造固定 HA 请求；不接受调用方传入的 URL、service、domain 或 entity_id。后续可换其他 provider，但 UI 和 API 仍只认识 Action。

HTTP API（全部经 fnOS 网关，同源）：

| 方法 | 路径 | 请求/响应 |
|---|---|---|
| `GET` | `/api/v1/remote` | `{provider, configured, actions:[{action,label,group,enabled}], lastCommand?}`；绝不返回令牌或实体 ID |
| `POST` | `/api/v1/remote/actions` | 请求 `{"action":"volume_up"}`；成功 `200 {"ok":true,"action":"volume_up"}`；错误见下表 |
| `POST` | `/api/v1/remote/test` | 测试 HA 根 API；成功 `{"ok":true}` |
| `PUT` | `/api/v1/remote/config` | `{haBaseUrl, token?}`；只写入，`token` 字段只进不出；可省略 token 保持原值 |

错误码（稳定，供前端区分）：

- `remote_not_configured`
- `remote_invalid_action`
- `remote_busy`（同一时刻只允许一个命令）
- `ha_unreachable`
- `ha_timeout`
- `ha_unauthorized`
- `ha_entity_not_found`
- `ha_bad_request`
- `ha_error`

行为：

- `POST /api/v1/remote/actions` 的 action 必须命中服务端注册表；未知 action 返回 400，不向 HA 发任何请求。
- 全局最多一个 in-flight 命令；第二个立即返回 `remote_busy`（前端也已禁用按钮）。不要排队把电源按两次。
- HA 请求超时 8 秒；Go 不自动重试。调用方收到失败后，UI 显示“未确认”而非断言电视没动。
- 只做这些 HA 调用；不要读 `states` 做显示，不用 HA WebSocket。
- 请求带 `Authorization: Bearer <token>`、`Content-Type: application/json`。
- 禁止跨 host 重定向，TLS 证书必须校验；`haBaseUrl` 只能是 http/https 的普通 URL，不接受 `file:`、带用户名密码的 URL 或任意路径前缀拼接。
- 所有接口沿用 fnOS 网关的登录态；用户已确认不限制普通用户访问，不额外加管理员检查。仍在 JSON 响应和日志中隐藏令牌。

## 6. 配置

```json
{
  "schema_version": 1,
  "remote": {
    "enabled": true,
    "provider": "home_assistant",
    "ha_base_url": "http://192.168.5.100:8123",
    "actions": {
      "power": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_turn_on_a_2_5"},
      "power_off": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_turn_off_a_2_6"},
      "volume_up": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_volume_up_a_2_4"},
      "volume_down": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_volume_down_a_2_3"},
      "channel_up": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_channel_up_a_2_2"},
      "channel_down": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_channel_down_a_2_1"},
      "mute_on": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_mute_on_a_2_7"},
      "mute_off": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_mute_off_a_2_8"},
      "input_switch": {"domain": "button", "service": "press", "entity_id": "button.miir_cn_ir_1936366888175165441_ir01_input_source_switch_a_2_9"},
      "volume_step_up": {"domain": "number", "service": "set_value", "entity_id": "number.miir_cn_ir_1936366888175165441_ir01_volume_increase_p_2_1", "value": 1},
      "volume_step_down": {"domain": "number", "service": "set_value", "entity_id": "number.miir_cn_ir_1936366888175165441_ir01_volume_decrease_p_2_2", "value": 1}
    }
  }
}
```

- `ha-token` 独立文件位于 `$TRIM_PKGETC/ha-token`，权限 0600；`GET /api/v1/remote` 只返回 `configured`，不返回它。
- `ha_base_url` 没有默认连接时不要猜测可用性；用户填的地址才生效。默认值可以来自上表，但必须先通过“测试连接”。
- `enabled=true` 但缺 URL 或令牌 → UI 走“未配置”状态；不报错，也不隐藏整个遥控器入口。
- 实体映射可整体从默认值复制；以后 HA 重新生成实体或换设备时只改配置，不改前端。
- `number` 的 `value` 由服务端限制为 1–20；`volume_step_*` 不在第一版 UI 暴露。
- 动作配置更新属于普通配置更新，必须走配置校验和原子保存；不影响正在采集的视频管线。

## 7. 失败处理和验收

无 HA（当前开发机）时必须能测：

- `httptest.Server` 模拟 HA：验证 `POST /api/services/button/press` 的 path、Authorization、JSON body；验证 `number.set_value` 的 `value`。
- 401/404/500/超时/连接拒绝全部映射到稳定错误码，界面显示对应文案。
- 请求非法 action 不发 HA 请求；并发请求第二个返回 `remote_busy`；超时不自动重试。
- 响应和日志没有 token；`GET /api/v1/remote` 不泄露实体映射里的敏感值（实体 ID 本身不敏感，但按最小暴露可不返回）。
- 未配置、已配置、发送中、成功、失败、超时六种 UI 状态均可用假 HA 重现。
- 页面通过网关或以本地 loopback dev server 访问；不直接打开跨域 HA。

用户提供可用 HA 后（在目标 NAS 上）再验收：

1. `GET /api/` + token 成功；错误 token 得到 401。
2. 8 个基础动作逐一真机确认：电源切换、音量±、静音、取消静音、频道±、信源。
3. 按一次只发一次红外；不自动重复；超时有“未确认”提示，不声称成功。
4. 遥控操作不中断视频流；持续操作不影响 24 小时稳定性。
5. HA 不在、令牌错误、米家云断开时的错误提示可读。
6. UI 不出现任何电视状态猜测（如“已开机”“已静音”）。

## 8. 已确认与剩余事项

**已确认（2026-12-29）**

1. **第一版只做基础按键**：电源、信源、音量 −/+、静音/取消静音、频道 −/+，共 8 个。方向键、确认、返回、主页、菜单暂不做；当前 HA 也没有这些实体。以后要做，先在 HA 补实体再扩展。
2. **电源只做一个按钮**：UI 只保留一个“电源”切换按钮，调用 `power`（`turn_on_a_2_5`）；不显示“开机/关机”双键。“电源”是切换码，不代表已开机。

**仍按当前设计处理 / 待联调**

- **音量步数 number 实体**：第一版不使用，只留接口和配置；需要的话可后续加「音量步数」高级区。
- **HA 令牌**：开发机没有 HA，无法验证。等 NAS 环境提供地址和长期令牌后，再做真实联调；在此之前只出 mock 测试结果。
