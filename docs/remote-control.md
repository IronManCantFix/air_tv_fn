# AIR_TV 遥控器设计

> 2026-12-29 · 状态：已按 `xiaomi_miot` 58 键 `select` 实体更新 / 待 HA 联调
>
> 目标：在 AIR_TV 的实时画面旁提供电视遥控器。NAS 不直接控制电视，而是调用家庭 Home Assistant（HA）的 REST API，由 HA 的 `xiaomi_miot` 集成驱动小爱音箱 Pro 发射红外（同时兼容原有 `xiaomi_home` 实体）。
>
> 当前开发电脑没有连接 HA，本文是界面与接口设计，不代表已经联调或 HA 连通。

## 1. 已知条件

来自用户提供的 HA 对接文档（已脱敏，不入库个人账号、UID、MAC 与 HA 内部凭据）：

- HA 地址：`http://192.168.5.100:8123`（仅作为待配置的默认值，最终以用户填写为准）。
- 主对接方式：**`xiaomi_miot`（cloud 账号模式）**，仅按 `filter_did: include` 筛选小爱音箱 Pro 单个设备，避免把同一米家账号下的其他设备与 `xiaomi_home` 重复导入。
- 主电视遥控实体：**`select.remote_ir_1936366888175165441`**（friendly 名「Xiaomi Smart Speaker Pro 电视」），包含米家云遥控器键表全部 **58 个 `option`**（含上下左右/确认/返回/主页/菜单/数字键/媒体键）。
- 调用服务：**`select.select_option`**，参数 `{"entity_id": "select.remote_ir_1936366888175165441", "option": "<选项名>"}`。
- 无状态特性：所有红外均为单向只发不收。实测调用 `select.select_option` 返回 HTTP 200 后，实体 `state` 会短暂显示所选按键名，随后恢复为 `unknown`。**绝不能用 `state` 推断电视开关/静音/频道状态。**
- 小米红外只走米家云：断网或米家云故障时无法发射。
- 键表刷新：如果后续在米家 App 学习了新按键，需要在 HA 重载 `xiaomi_miot` 集成条目后，`select` 的 `options` 列表才会刷新。
- 原有 `xiaomi_home` 集成保持不动，仍保留 `button.miir_cn_ir_1936366888175165441_ir01_*`（9 个 button）与 `number.miir_cn_ir_1936366888175165441_ir01_*`（2 个 number），Go 适配器保持兼容，用户仍可在配置中按需映射。

### 两种 HA 集成对比

| 维度 | `xiaomi_miot`（主用） | `xiaomi_home`（保留/兼容） |
|---|---|---|
| 数据源 | 米家云遥控器键表（58 键） | MIoT-Spec 规格（`miir.tv.ir01`） |
| 电视实体 | `select.remote_ir_1936366888175165441` | 9 个 `button` + 2 个 `number` |
| 调用服务 | `select.select_option` | `button.press` / `number.set_value` |
| 方向键 / 确认 / 返回 / 主页 / 菜单 | ✅ 完整支持 | ❌ 不提供 |

## 2. 界面设计

### 2.1 桌面布局

遥控器作为实时画面的右侧卡片出现。视频是主角，遥控器宽度固定，不抢画面比例。

```text
┌──────────────────────────────────────────────────┬─────────────────────────┐
│ AIR_TV  电视 192.168.5.20  已连接  1080P · 30 FPS │  遥控器        红外 · 无状态 │
├──────────────────────────────────────────────────┤                         │
│                                                  │  [电源]   [信源]   [静音] │
│                                                  │                         │
│                                                  │          [  上  ]        │
│                  实时画面 16:9                    │  [ 左 ]  [ 确认 ]  [ 右 ] │
│                                                  │          [  下  ]        │
│                                                  │                         │
│                                                  │  [返回]   [主页]   [菜单] │
│                                                  │                         │
│                                                  │  音量  [ − ] [ + ]      │
│                                                  │  频道  [ − ] [ + ]      │
│                                                  │                         │
│                                                  │  ┌─ HA 未配置 ────────┐ │
│                                                  │  │ 前往设置配置 HA     │ │
│                                                  │  └────────────────────┘ │
└──────────────────────────────────────────────────┴─────────────────────────┘
```

- 宽屏（约 ≥ 1100 px）：右侧栏 320–360 px，粘性定位，和视频顶部对齐。
- 中等宽度：遥控器退到视频下方，仍保持紧凑分块布局。
- 窄屏：视频工具栏增加“遥控器”按钮，打开右侧抽屉或底部面板；不要横向溢出。
- 全屏/剧场模式：默认隐藏侧栏以最大化画面；右上角保留一个“遥控器”按钮，点击后以半透明抽屉形式打开。
- 视觉风格沿用 AIR_TV 的深色监控界面：中性深色卡片、细边框、状态用文字+颜色双编码；不要用大面积毛玻璃模糊（会占用 NAS/客户端 GPU，且降低可读性）。
- 图标全部用内联 SVG（带文字标签），不用 emoji，不引入外部 CDN 字体或图标。

### 2.2 遥控器内的按键

按常用操作组织，第一版主面板放 **15 个核心按键**：

| 区域 | 控件 | Action ID | 默认 `select` option | 说明 |
|---|---|---|---|---|
| 顶行 | **电源** | `power` | `电源` | 切换红外码，不是“确定开机” |
| 顶行 | **信源** | `input_switch` | `信号源` | 切换电视输入信源 |
| 顶行 | **静音** | `mute` | `静音` | 切换红外码，不显示静音状态 |
| 方向区 | **上 / 下 / 左 / 右** | `up` / `down` / `left` / `right` | `上` / `下` / `NAVIGATE_LEFT` / `右` | 注意左键 option 为英文 `NAVIGATE_LEFT` |
| 方向区中心 | **确认** | `ok` | `确认` | 菜单确认 |
| 导航行 | **返回 / 主页 / 菜单** | `back` / `home` / `menu` | `返回` / `HOMEPAGE` / `菜单` | 注意主页 option 为英文 `HOMEPAGE` |
| 音量 | **音量 − / +** | `volume_down` / `volume_up` | `音量-` / `音量+` | 一次一档，不自动连发 |
| 频道 | **频道 − / +** | `channel_down` / `channel_up` | `频道-` / `频道+` | 一次一档 |

预留但第一版主面板默认不展开（可在服务端动作表预留，后续按需加“更多按键”折叠区）：

- 退出与设置：`exit`（`EXIT`）、`set`（`SET`）
- 数字键：`digit_0`–`digit_9`（`0`–`9`）
- 播放控制：`rewind`（`快退`）、`play`（`播放`）、`pause`（`暂停`）、`fast_forward`（`快进`）、`previous`（`PREVIOUS`）、`next`（`下一曲`）
- 其他键表已存在的辅助键：`display`（`屏显`）、`sleep`（`睡眠`）、`search`（`搜索`）、`last`（`交替`）等
- 兼容 `xiaomi_home` 实体预留：`power_off`、`mute_on`、`mute_off`、`volume_step_up`、`volume_step_down`

按钮文案必须描述“发出的动作”，不能暗示电视当前状态：

- ✅ `已提交到 HA` / `HA 已接受` / `电视是否响应无法确认（红外无状态）`
- ❌ `已开机`、`已静音`、`已关闭`、`音量 3/10`

### 2.3 状态和反馈

- **未配置 HA**：遥控器区域显示“尚未配置 Home Assistant”，提供“去设置”链接；不要显示能按下却无反应的按钮。
- **空/加载**：简单骨架或留白，不要显示 `unknown`。
- **发送中**：所有遥控按钮禁用，被点的按钮显示小的 loading，整个遥控区域 `aria-busy=true`；一次只允许一个命令（先按先发，不允许并发）。
- **成功**：`aria-live=polite` 的短提示，显示“已提交：上”或“已提交：音量 +”，2–4 秒后淡出；这是提交反馈，不是电视状态。
- **失败**：按键区内联显示 `role=alert` 的持久错误，不自动消失；提供“检查 HA 设置”。错误文案：
  - 未配置：`遥控器未配置，请先填写 HA 地址和令牌`
  - HA 连接失败：`无法连接 Home Assistant（192.168.5.100:8123）`
  - 认证失败：`Home Assistant 令牌无效，请重新设置`
  - 超时：`Home Assistant 未在 8 秒内响应；电视是否收到命令无法确认`
  - 实体缺失：`遥控实体不存在，请检查 HA 实体映射`
  - 参数错误：`Home Assistant 拒绝该按键选项，请检查实体键表是否一致`
  - 其他：`Home Assistant 返回错误`
- **不自动重试**：电源、静音、确认等红外命令不可幂等。失败后由用户决定是否再按；界面不提供自动 retry 循环。
- **不轮询 HA 状态**：不做 `/api/states` 轮询；红外无状态，且 `select` 会短暂显示上次按键名再变回 `unknown`，轮询既无意义又可能误导 UI。
- 任何遥控错误都不能改变或停止视频采集状态；反之视频断流也不应隐藏可用的遥控器（但需要在顶部警示中说明“画面不可用”）。

### 2.4 设置区

“电视遥控 / Home Assistant”设置项：

- `HA 地址`：`http://192.168.5.100:8123`，可编辑。
- `访问令牌`：password 输入框；保存后只显示“已配置”，不回显、不复制。
- 「测试连接」：只调用 HA 根 API（`GET /api/`）校验地址、网络和令牌，不按遥控键、不向电视发红外。
- 实体与按键映射：第一版使用内置默认值（见第 4 节），高级用户可在 `config.json` 修改；不做花哨的实体选择器。
- 说明：“遥控通过 Home Assistant（`xiaomi_miot`）驱动小爱音箱 Pro 红外，依赖米家云；红外只能发送，不能确认电视是否收到。”

### 2.5 可用性

- 所有按钮是原生 `<button>`，最小点击区域 48×48 px，按钮间距 ≥ 8 px；有可见的键盘焦点和 `:focus-visible`。
- 按钮必须同时有图标 + 文字（或 `aria-label` 提供完整名称），不能只靠图标或颜色。
- 支持键盘 Enter/Space；按 Tab 的顺序从左到右、从上到下；不设置可能与浏览器或视频冲突的全局快捷键。
- 尊重 `prefers-reduced-motion`；不使用 0ms 的逻辑依赖 `transitionend`；快速状态变化以最终状态为准。
- 视觉 token 沿用 AIR_TV 深色主题：背景 `#0F172A`、卡片 `#1B2336`、正文 `#F8FAFC`、次要文字 `#94A3B8`、边框 `#475569`、正常/在线 `#22C55E`、警告 `#F59E0B`、错误 `#EF4444`。颜色不是唯一信号。

## 3. 架构与边界

```text
 浏览器（同源页面）
      │  POST /api/v1/remote/actions {"action":"up"}
      ▼
 Go  API + RemoteController
      │  POST http://<HA>:8123/api/services/select/select_option
      │  Authorization: Bearer <ha-token>
      │  {"entity_id":"select.remote_ir_1936366888175165441","option":"上"}
      ▼
 Home Assistant（xiaomi_miot / 兼容 xiaomi_home）
      │
 小爱音箱 Pro ──红外──▶ 电视
```

- 浏览器只知道 Action ID（如 `up`、`left`、`home`），不知道 HA 令牌、实体 ID、底层 `option` 字符串或 HA 地址（设置页由用户填写后提交给 Go）。
- Go 是唯一运行 `RemoteController` 的位置；禁止前端 `fetch` HA。
- 遥控器独立于采集管线：HA 失败不影响 ADB/scrcpy/FFmpeg/MediaMTX；修改遥控配置不得重启视频采集管线。
- 不引入 HA WebSocket、状态订阅或事件流；第一期只需要 REST。
- 不在 Go 中实现小米红外协议、米家云登录或读取 HA 内部 `.storage` 凭据，也不在 NAS 上接本地红外发射器。

## 4. 动作与 HA 实体映射

动作 ID 是稳定的接口名；HA 的 `domain` / `service` / `entity_id` / `option` 是配置值，可以替换。

默认实体：

```text
TV_SELECT = select.remote_ir_1936366888175165441
```

### 4.1 第一版默认映射（15 个 UI 动作）

| Action ID | UI 标签 | 分组 | HA 调用 | 实体 | `option`（精确值） |
|---|---|---|---|---|---|
| `power` | 电源 | top | `select.select_option` | `TV_SELECT` | `电源` |
| `input_switch` | 信源 | top | `select.select_option` | `TV_SELECT` | `信号源` |
| `mute` | 静音 | top | `select.select_option` | `TV_SELECT` | `静音` |
| `up` | 上 | dpad | `select.select_option` | `TV_SELECT` | `上` |
| `down` | 下 | dpad | `select.select_option` | `TV_SELECT` | `下` |
| `left` | 左 | dpad | `select.select_option` | `TV_SELECT` | `NAVIGATE_LEFT` |
| `right` | 右 | dpad | `select.select_option` | `TV_SELECT` | `右` |
| `ok` | 确认 | dpad | `select.select_option` | `TV_SELECT` | `确认` |
| `back` | 返回 | nav | `select.select_option` | `TV_SELECT` | `返回` |
| `home` | 主页 | nav | `select.select_option` | `TV_SELECT` | `HOMEPAGE` |
| `menu` | 菜单 | nav | `select.select_option` | `TV_SELECT` | `菜单` |
| `volume_up` | 音量 + | volume | `select.select_option` | `TV_SELECT` | `音量+` |
| `volume_down` | 音量 − | volume | `select.select_option` | `TV_SELECT` | `音量-` |
| `channel_up` | 频道 + | channel | `select.select_option` | `TV_SELECT` | `频道+` |
| `channel_down` | 频道 − | channel | `select.select_option` | `TV_SELECT` | `频道-` |

> **关键坑点**：`xiaomi_miot` 的 `option` 名称**不是统一中文**。左键必须是 `NAVIGATE_LEFT`、主页必须是 `HOMEPAGE`、退出必须是 `EXIT`、上一曲必须是 `PREVIOUS`；不能擅自“汉化”成 `左` 或 `首页`，否则 HA 会报 400。

### 4.2 已知完整 58 键参考（预留扩展用）

`select.remote_ir_1936366888175165441` 其余可用 `option` 供后续扩展（不凭空编造未在表中的键）：

- 导航/控制：`EXIT`、`SET`、`交替`
- 数字：`0`–`9`、`0-9`
- 媒体：`快退`、`播放`、`暂停`、`快进`、`PREVIOUS`、`下一曲`
- 电视功能：`语音`、`屏显`、`画面冻结`、`全球播`、`睡眠`、`LIVETV`、`回看`、`EPG`、`电子节目菜单`、`最近观看`、`智能音箱`、`搜索`、`3D`、`比例调整`、`收藏`、`HOTKEYS`、`图效`、`信息窗`、`历史记录`
- 彩键：`红`、`绿`、`蓝`、`黄`

### 4.3 支持的 HA 服务白名单

Go 适配器只允许以下 3 种受控 HA 服务（按动作配置选择，不允许调用方任选）：

1. **`select.select_option`**（主用）：
   - `POST {haBaseUrl}/api/services/select/select_option`
   - Body：`{"entity_id": "<entity_id>", "option": "<option>"}`（`option` 必填且非空）
2. **`button.press`**（兼容 `xiaomi_home` 的 `button.miir_cn_ir_1936366888175165441_ir01_*`）：
   - `POST {haBaseUrl}/api/services/button/press`
   - Body：`{"entity_id": "<entity_id>"}`
3. **`number.set_value`**（预留，兼容 `xiaomi_home` 音量步数）：
   - `POST {haBaseUrl}/api/services/number/set_value`
   - Body：`{"entity_id": "<entity_id>", "value": <1..20>}`（由 Go 校验范围 1–20）

测试连接专用：
- `GET {haBaseUrl}/api/`（只验证连通与 Bearer Token，不触发任何红外发送）

## 5. 服务端接口合同

Go 内部建议的抽象（实现时可微调命名，语义不变）：

```go
type Action string

type Command struct {
    Action Action
    Value  int // 仅 number.set_value 类动作使用；select/button 忽略
}

type Controller interface {
    Capabilities() []Action
    Send(ctx context.Context, cmd Command) error
    Test(ctx context.Context) error
}
```

`HomeAssistantController` 是第一期唯一实现：从配置的动作表里查 `{domain, service, entity_id, option, value}`，构造固定 HA 请求；不接受调用方传入的 URL、service、domain、entity_id 或 option。后续可换其他 provider，但 UI 和 API 仍只认识 Action ID。

HTTP API（全部经 fnOS 网关，同源）：

| 方法 | 路径 | 请求/响应 |
|---|---|---|
| `GET` | `/api/v1/remote` | `{provider, configured, actions:[{action,label,group,enabled}], lastCommand?}`；绝不返回令牌、实体 ID 或原始 option |
| `POST` | `/api/v1/remote/actions` | 请求 `{"action":"left"}`；成功 `200 {"ok":true,"action":"left"}`；错误见下表 |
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
- `ha_bad_request`（如 `select` 实体缺少对应 `option` 时 HA 返回 400）
- `ha_error`

行为：

- `POST /api/v1/remote/actions` 的 action 必须命中服务端注册表；未知 action 返回 400，不向 HA 发任何请求。
- 全局最多一个 in-flight 命令；第二个立即返回 `remote_busy`（前端也已禁用按钮）。不要排队把电源或确认键按两次。
- HA 请求超时 8 秒；Go 不自动重试。调用方收到失败后，UI 显示“未确认”而非断言电视没动。
- 只做上述 HA 调用；不要读 `states` 做显示，不用 HA WebSocket。
- 请求带 `Authorization: Bearer <token>`、`Content-Type: application/json`。
- 禁止跨 host 重定向，TLS 证书必须校验；`haBaseUrl` 只能是 http/https 的普通 URL，不接受 `file:`、带用户名密码的 URL 或任意路径前缀拼接；生产校验限定为局域网/私有单播地址（避免 SSRF；单测或本地调试可显式放行 loopback）。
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
      "power": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "电源"},
      "input_switch": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "信号源"},
      "mute": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "静音"},
      "up": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "上"},
      "down": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "下"},
      "left": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "NAVIGATE_LEFT"},
      "right": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "右"},
      "ok": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "确认"},
      "back": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "返回"},
      "home": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "HOMEPAGE"},
      "menu": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "菜单"},
      "volume_up": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "音量+"},
      "volume_down": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "音量-"},
      "channel_up": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "频道+"},
      "channel_down": {"domain": "select", "service": "select_option", "entity_id": "select.remote_ir_1936366888175165441", "option": "频道-"}
    }
  }
}
```

- `ha-token` 独立文件位于 `$TRIM_PKGETC/ha-token`，权限 0600；`GET /api/v1/remote` 只返回 `configured`，不返回它。
- `ha_base_url` 没有默认连接时不要猜测可用性；用户填的地址才生效。默认值可以来自上表，但必须先通过“测试连接”。
- `enabled=true` 但缺 URL 或令牌 → UI 走“未配置”状态；不报错，也不隐藏整个遥控器入口。
- 实体映射可整体从默认值复制；如果后续 HA 重建实体、换设备或想切回 `xiaomi_home` 的 `button.press`，只改配置，不改前端。
- `select.select_option` 的 `option` 必须非空；`number.set_value` 的 `value` 由服务端限制为 1–20。
- 动作配置更新属于普通配置更新，必须走配置校验和原子保存；不影响正在采集的视频管线。

## 7. 失败处理和验收

无 HA（当前开发机）时必须能测：

- `httptest.Server` 模拟 HA：
  - 验证 `POST /api/services/select/select_option` 的 path、Authorization、JSON body（含 `entity_id` 与精确 `option`，如 `NAVIGATE_LEFT`、`HOMEPAGE`、`上`）；
  - 验证兼容模式 `POST /api/services/button/press` 与 `POST /api/services/number/set_value`。
- 400/401/404/500/超时/连接拒绝全部映射到稳定错误码（含 `ha_bad_request`），界面显示对应文案。
- 请求非法 action 不发 HA 请求；并发请求第二个返回 `remote_busy`；超时不自动重试。
- 响应和日志没有 token；`GET /api/v1/remote` 不泄露实体 ID 或原始 option。
- 未配置、已配置、发送中、成功、失败、超时六种 UI 状态均可用假 HA 重现。
- 页面通过网关或以本地 loopback dev server 访问；不直接打开跨域 HA。

用户提供可用 HA 后（在目标 NAS 上）再验收：

1. `GET /api/` + token 成功；错误 token 得到 401。
2. 15 个核心动作逐一真机确认：电源、信源、静音、上/下/左（`NAVIGATE_LEFT`）/右/确认、返回/主页（`HOMEPAGE`）/菜单、音量±、频道±。
3. **连续按同一个键**（例如连续按两次「上」或两次「音量+」），确认 `select.select_option` 在 state 尚未回到 `unknown` 前仍能两次都发射红外。
4. 按一次只发一次红外；不自动重复；超时有“未确认”提示，不声称成功。
5. 遥控操作不中断视频流；持续操作不影响 24 小时稳定性。
6. HA 不在、令牌错误、option 不存在（400）、米家云断开时的错误提示可读。
7. UI 不出现任何电视状态猜测（如“已开机”“已静音”）。

## 8. 已确认与剩余事项

**已确认（2026-12-29）**

1. **HA 接入升级为 `xiaomi_miot`（cloud 模式）**：通过 `select.remote_ir_1936366888175165441` 获得全部 58 个电视遥控键，解决原来 `xiaomi_home` 缺方向键/确认/返回/主页的问题。
2. **第一版主面板做 15 个核心按键**：电源（单切换键）、信源、静音、十字方向键（上/下/左/右）+ 确认、返回/主页/菜单、音量 −/+、频道 −/+；其余键表按键（数字键、播放键等）预留，后续按需加“更多按键”折叠区。
3. **电源只做一个按钮**：调用 `power`（`option: "电源"`），不显示“开机/关机”双键，不推断开关状态。

**待联调**

- **HA 令牌与联调**：开发机没有 HA，无法验证。等 NAS 环境提供地址和长期令牌后，再做真实联调（重点含英文 option 名称与连按同键行为）；在此之前只出 mock 测试结果。
