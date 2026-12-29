package remote

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// Action is a stable, UI-facing remote control action identifier.
type Action string

const (
	ActionPower       Action = "power"
	ActionInputSwitch Action = "input_switch"
	ActionMute        Action = "mute"
	ActionUp          Action = "up"
	ActionDown        Action = "down"
	ActionLeft        Action = "left"
	ActionRight       Action = "right"
	ActionOK          Action = "ok"
	ActionBack        Action = "back"
	ActionHome        Action = "home"
	ActionMenu        Action = "menu"
	ActionVolumeUp    Action = "volume_up"
	ActionVolumeDown  Action = "volume_down"
	ActionChannelUp   Action = "channel_up"
	ActionChannelDown Action = "channel_down"
)

// ActionInfo describes a UI-visible remote action without exposing backend entity IDs or raw options.
type ActionInfo struct {
	Action  Action `json:"action"`
	Label   string `json:"label"`
	Group   string `json:"group"`
	Enabled bool   `json:"enabled"`
}

// Command represents a single remote control command to dispatch.
type Command struct {
	Action Action
	Value  int
}

// LastCommand records the most recent remote command submission result.
type LastCommand struct {
	Action Action    `json:"action"`
	At     time.Time `json:"at"`
	OK     bool      `json:"ok"`
}

// Controller is the server-side remote control abstraction exposed to HTTP handlers.
type Controller interface {
	Provider() string
	Configured() bool
	Capabilities() []Action
	ActionInfos() []ActionInfo
	LastCommand() *LastCommand
	Send(ctx context.Context, cmd Command) error
	Test(ctx context.Context) error
}

// Sentinel errors returned by remote controllers.
var (
	ErrRemoteNotConfigured = errors.New("remote not configured")
	ErrInvalidAction       = errors.New("invalid remote action")
	ErrRemoteBusy          = errors.New("remote busy")
	ErrHAUnreachable       = errors.New("home assistant unreachable")
	ErrHATimeout           = errors.New("home assistant timeout")
	ErrHAUnauthorized      = errors.New("home assistant unauthorized")
	ErrHAEntityNotFound    = errors.New("home assistant entity not found")
	ErrHABadRequest        = errors.New("home assistant bad request")
	ErrHAError             = errors.New("home assistant error")
)

type coreActionSpec struct {
	Action Action
	Label  string
	Group  string
}

// coreActionSpecs defines the canonical order, Chinese labels, and UI groups
// for the 15 v1 core remote actions (see docs/remote-control.md §4.1).
var coreActionSpecs = []coreActionSpec{
	{Action: ActionPower, Label: "电源", Group: "top"},
	{Action: ActionInputSwitch, Label: "信源", Group: "top"},
	{Action: ActionMute, Label: "静音", Group: "top"},
	{Action: ActionUp, Label: "上", Group: "dpad"},
	{Action: ActionDown, Label: "下", Group: "dpad"},
	{Action: ActionLeft, Label: "左", Group: "dpad"},
	{Action: ActionRight, Label: "右", Group: "dpad"},
	{Action: ActionOK, Label: "确认", Group: "dpad"},
	{Action: ActionBack, Label: "返回", Group: "nav"},
	{Action: ActionHome, Label: "主页", Group: "nav"},
	{Action: ActionMenu, Label: "菜单", Group: "nav"},
	{Action: ActionVolumeUp, Label: "音量 +", Group: "volume"},
	{Action: ActionVolumeDown, Label: "音量 −", Group: "volume"},
	{Action: ActionChannelUp, Label: "频道 +", Group: "channel"},
	{Action: ActionChannelDown, Label: "频道 −", Group: "channel"},
}

// ErrorCode maps remote sentinel errors to an HTTP status code, stable machine-readable code,
// and concise Chinese user message without leaking tokens, URLs, or entity IDs.
func ErrorCode(err error) (status int, code string, message string) {
	if err == nil {
		return http.StatusOK, "", ""
	}
	switch {
	case errors.Is(err, ErrRemoteNotConfigured):
		return http.StatusServiceUnavailable, "remote_not_configured", "遥控器未配置，请先填写 HA 地址和令牌"
	case errors.Is(err, ErrInvalidAction):
		return http.StatusBadRequest, "remote_invalid_action", "不支持的遥控动作或参数无效"
	case errors.Is(err, ErrRemoteBusy):
		return http.StatusConflict, "remote_busy", "上一条遥控指令正在发送中，请稍候"
	case errors.Is(err, ErrHAUnreachable):
		return http.StatusBadGateway, "ha_unreachable", "无法连接 Home Assistant，请检查地址和网络"
	case errors.Is(err, ErrHATimeout):
		return http.StatusGatewayTimeout, "ha_timeout", "Home Assistant 未在规定时间内响应，电视是否收到命令无法确认"
	case errors.Is(err, ErrHAUnauthorized):
		return http.StatusBadGateway, "ha_unauthorized", "Home Assistant 令牌无效，请重新设置"
	case errors.Is(err, ErrHAEntityNotFound):
		return http.StatusBadGateway, "ha_entity_not_found", "遥控实体不存在，请检查 HA 实体映射"
	case errors.Is(err, ErrHABadRequest):
		return http.StatusBadGateway, "ha_bad_request", "Home Assistant 拒绝该按键选项，请检查实体键表是否一致"
	case errors.Is(err, ErrHAError):
		return http.StatusBadGateway, "ha_error", "Home Assistant 返回错误"
	default:
		return http.StatusBadGateway, "ha_error", "Home Assistant 返回错误"
	}
}
