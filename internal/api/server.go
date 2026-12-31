package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
	"github.com/IronManCantFix/air_tv_fn/internal/logging"
	"github.com/IronManCantFix/air_tv_fn/internal/remote"
	"github.com/IronManCantFix/air_tv_fn/internal/screenshot"
	"github.com/IronManCantFix/air_tv_fn/internal/update"
)

const (
	defaultBasePrefix = "/app/airtv"
	prefixHeader      = "X-AirTV-Prefix"
	// clientHeader marks requests made by the AIR_TV page itself. A cross-site page
	// cannot add a custom header without a CORS preflight, which this server never
	// approves, so its presence proves the write came from our own origin even when
	// a gateway has rewritten Host and stripped Sec-Fetch-Site.
	clientHeader      = "X-AirTV-Client"
	clientHeaderValue = "web"
	defaultWebRTCURL  = "./stream/whep"
	defaultHLSURL     = "./stream/hls/index.m3u8"
	maxJSONBodyBytes  = 64 << 10  // 64 KiB for JSON API payloads
	maxWHEPBodyBytes  = 256 << 10 // 256 KiB cap for WHEP SDP payloads
	defaultSocketPerm = 0o660
)

// ErrInvalidInput may be returned by dependency callbacks (such as UpdateRemoteConfig)
// to indicate a client validation failure that should map to HTTP 400.
var ErrInvalidInput = errors.New("invalid input")

// ErrUpdateInProgress is returned when a self update is already being applied.
var ErrUpdateInProgress = errors.New("update already in progress")

// DeviceStatus describes the current target TV connection status.
type DeviceStatus struct {
	IP    string `json:"ip"`
	Port  int    `json:"port"`
	State string `json:"state"`
}

// CaptureStatus describes the video capture pipeline state and parameters.
type CaptureStatus struct {
	Phase             string `json:"phase"`
	Resolution        string `json:"resolution"`
	FPS               int    `json:"fps"`
	BitrateMbps       int    `json:"bitrateMbps"`
	IFrameInterval    int    `json:"iFrameInterval"`
	BitrateMode       string `json:"bitrateMode"`
	AudioEnabled      bool   `json:"audioEnabled"`
	ActualWidth       int    `json:"actualWidth"`
	ActualHeight      int    `json:"actualHeight"`
	SourceBitrateKbps int    `json:"sourceBitrateKbps"`
	Attempt           int    `json:"attempt"`
}

// StreamStatus describes MediaMTX stream readiness and media tracks.
type StreamStatus struct {
	Ready bool   `json:"ready"`
	Path  string `json:"path"`
	Audio bool   `json:"audio"`
}

// StatusResponse is the strongly typed response payload for GET /api/v1/status.
type StatusResponse struct {
	Device    DeviceStatus  `json:"device"`
	Capture   CaptureStatus `json:"capture"`
	Stream    StreamStatus  `json:"stream"`
	LastError string        `json:"lastError"`
	Version   string        `json:"version"`
	WebRTCURL string        `json:"webrtcUrl"`
	HLSURL    string        `json:"hlsUrl"`
	// Desired is the persisted user intent: "running" keeps retrying, "stopped" means
	// the user disconnected and the pipeline must stay down until they reconnect.
	Desired string `json:"desired"`
}

// RemoteConfigPatch carries Home Assistant remote configuration updates.
// Token is write-only and must never be echoed back in responses or logs.
type RemoteConfigPatch struct {
	HABaseURL string  `json:"haBaseUrl"`
	Token     *string `json:"token,omitempty"`
}

// Deps supplies the backend collaborators used by the HTTP API server.
type Deps struct {
	BasePrefix         string
	Status             func(context.Context) StatusResponse
	GetConfig          func(context.Context) (config.Config, error)
	UpdateConfig       func(context.Context, config.Config) error
	Control            func(context.Context, string) error
	TestDevice         func(context.Context, string, int) (adb.State, error)
	Screenshots        *screenshot.Service
	Remote             func() remote.Controller
	UpdateRemoteConfig func(context.Context, RemoteConfigPatch) error
	Updater            *update.Service
	ApplySelfUpdate    func(context.Context) (update.SelfUpdateResult, error)
	LogBuffer          *logging.RingBuffer
	WHEPProxy          func() http.Handler
	HLSProxy           func() http.Handler
	WebHandler         http.Handler
}

type apiErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type apiErrorEnvelope struct {
	Error apiErrorBody `json:"error"`
}

type configResponse struct {
	SchemaVersion     int                  `json:"schema_version"`
	Device            config.DeviceConfig  `json:"device"`
	Capture           config.CaptureConfig `json:"capture"`
	Remote            config.RemoteConfig  `json:"remote"`
	HATokenConfigured bool                 `json:"haTokenConfigured"`
}

type configPutRequest struct {
	SchemaVersion     int                  `json:"schema_version"`
	Device            config.DeviceConfig  `json:"device"`
	Capture           config.CaptureConfig `json:"capture"`
	Remote            config.RemoteConfig  `json:"remote"`
	HATokenConfigured *bool                `json:"haTokenConfigured,omitempty"`
}

type deviceTestRequest struct {
	IP      string `json:"ip"`
	Port    int    `json:"port"`
	ADBPort int    `json:"adb_port"`
}

type deviceTestResponse struct {
	IP    string    `json:"ip"`
	Port  int       `json:"port"`
	State adb.State `json:"state"`
	OK    bool      `json:"ok"`
}

type remoteStatusResponse struct {
	Provider    string              `json:"provider"`
	Configured  bool                `json:"configured"`
	Actions     []remote.ActionInfo `json:"actions"`
	LastCommand *remote.LastCommand `json:"lastCommand,omitempty"`
}

type remoteActionRequest struct {
	Action string `json:"action"`
	Value  int    `json:"value,omitempty"`
}

type remoteConfigResponse struct {
	OK         bool   `json:"ok"`
	HABaseURL  string `json:"haBaseUrl"`
	Configured bool   `json:"configured"`
}

type server struct {
	deps       Deps
	basePrefix string
}

// New constructs the AIR_TV HTTP handler with fnOS gateway prefix compatibility,
// same-origin mutation checks, strict method validation, and body limits.
func New(d Deps) http.Handler {
	prefix := normalizeBasePrefix(d.BasePrefix)
	return &server{
		deps:       d,
		basePrefix: prefix,
	}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Redirect bare gateway prefix (e.g. GET /app/airtv -> /app/airtv/) so browser
	// relative assets (./app.css, ./app.js, ./api/v1/...) resolve inside /app/airtv/.
	if s.basePrefix != "" && r.URL.EscapedPath() == s.basePrefix && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		target := s.basePrefix + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	req, strippedEscaped := s.stripGatewayPrefix(r)

	// Enforce same-origin Origin checks on all state-mutating requests.
	if isMutatingMethod(req.Method) {
		if origin := strings.TrimSpace(req.Header.Get("Origin")); origin != "" {
			if !isSameOriginRequest(origin, req) {
				if s.deps.LogBuffer != nil {
					s.deps.LogBuffer.Add("warn", "api", fmt.Sprintf(
						"拒绝跨源写请求 method=%s path=%s origin=%q host=%q xfh=%q xfp=%q sec-fetch-site=%q client=%q",
						req.Method, req.URL.Path, origin, req.Host,
						req.Header.Get("X-Forwarded-Host"), req.Header.Get("X-Forwarded-Port"),
						req.Header.Get("Sec-Fetch-Site"), req.Header.Get(clientHeader),
					))
				}
				writeError(w, http.StatusForbidden, "forbidden_origin", "拒绝跨源请求")
				return
			}
		}
	}

	switch {
	case strippedEscaped == "/api/v1/status":
		s.handleStatus(w, req)
	case strippedEscaped == "/api/v1/config":
		s.handleConfig(w, req)
	case strippedEscaped == "/api/v1/service/start":
		s.handleControl(w, req, "start")
	case strippedEscaped == "/api/v1/service/stop":
		s.handleControl(w, req, "stop")
	case strippedEscaped == "/api/v1/service/restart":
		s.handleControl(w, req, "restart")
	case strippedEscaped == "/api/v1/device/connect":
		// An explicit reconnect: retries immediately instead of waiting out the backoff.
		s.handleControl(w, req, "connect")
	case strippedEscaped == "/api/v1/device/disconnect":
		s.handleControl(w, req, "stop")
	case strippedEscaped == "/api/v1/device/test":
		s.handleDeviceTest(w, req)
	case strippedEscaped == "/api/v1/screenshots":
		s.handleScreenshots(w, req)
	case strings.HasPrefix(strippedEscaped, "/api/v1/screenshots/"):
		rawName := strings.TrimPrefix(strippedEscaped, "/api/v1/screenshots/")
		s.handleScreenshotGet(w, req, rawName)
	case strippedEscaped == "/api/v1/remote":
		s.handleRemoteStatus(w, req)
	case strippedEscaped == "/api/v1/remote/actions":
		s.handleRemoteAction(w, req)
	case strippedEscaped == "/api/v1/remote/test":
		s.handleRemoteTest(w, req)
	case strippedEscaped == "/api/v1/remote/config":
		s.handleRemoteConfig(w, req)
	case strippedEscaped == "/api/v1/update":
		s.handleUpdateStatus(w, req)
	case strippedEscaped == "/api/v1/update/check":
		s.handleUpdateCheck(w, req)
	case strippedEscaped == "/api/v1/update/fetch":
		s.handleUpdateFetch(w, req)
	case strippedEscaped == "/api/v1/update/download":
		s.handleUpdateDownload(w, req)
	case strippedEscaped == "/api/v1/logs":
		s.handleLogs(w, req)
	case strippedEscaped == "/api/v1/update/apply":
		s.handleUpdateApply(w, req)
	case strippedEscaped == "/api/v1/logs/client":
		s.handleClientLog(w, req)
	case strippedEscaped == "/stream/whep" || strings.HasPrefix(strippedEscaped, "/stream/whep/"):
		s.handleWHEP(w, req)
	case strippedEscaped == "/stream/hls" || strings.HasPrefix(strippedEscaped, "/stream/hls/"):
		s.handleHLS(w, req)
	case strippedEscaped == "/api" || strings.HasPrefix(strippedEscaped, "/api/"):
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
	default:
		if s.deps.WebHandler != nil {
			s.deps.WebHandler.ServeHTTP(w, req)
			return
		}
		writeError(w, http.StatusNotFound, "not_found", "资源不存在")
	}
}

func (s *server) stripGatewayPrefix(r *http.Request) (*http.Request, string) {
	req := r.Clone(r.Context())
	// Never trust client-supplied prefix headers; only set when prefix is stripped here.
	req.Header.Del(prefixHeader)

	escaped := req.URL.EscapedPath()
	if s.basePrefix != "" && (escaped == s.basePrefix || strings.HasPrefix(escaped, s.basePrefix+"/")) {
		req.Header.Set(prefixHeader, s.basePrefix)

		newEscaped := strings.TrimPrefix(escaped, s.basePrefix)
		if newEscaped == "" {
			newEscaped = "/"
		}
		if strings.HasPrefix(req.URL.Path, s.basePrefix) {
			newPath := strings.TrimPrefix(req.URL.Path, s.basePrefix)
			if newPath == "" {
				newPath = "/"
			}
			req.URL.Path = newPath
		}
		if req.URL.RawPath != "" && strings.HasPrefix(req.URL.RawPath, s.basePrefix) {
			newRaw := strings.TrimPrefix(req.URL.RawPath, s.basePrefix)
			if newRaw == "" {
				newRaw = "/"
			}
			req.URL.RawPath = newRaw
		}
		return req, newEscaped
	}
	if escaped == "" {
		escaped = "/"
	}
	return req, escaped
}

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if s.deps.Status == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "状态服务暂不可用")
		return
	}
	st := s.deps.Status(r.Context())
	if st.WebRTCURL == "" {
		st.WebRTCURL = defaultWebRTCURL
	}
	if st.HLSURL == "" {
		st.HLSURL = defaultHLSURL
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if s.deps.GetConfig == nil {
			writeError(w, http.StatusServiceUnavailable, "service_unavailable", "配置服务暂不可用")
			return
		}
		cfg, err := s.deps.GetConfig(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "config_read_failed", "读取配置失败")
			return
		}
		writeJSON(w, http.StatusOK, s.toConfigResponse(cfg))

	case http.MethodPut:
		if s.deps.UpdateConfig == nil {
			writeError(w, http.StatusServiceUnavailable, "service_unavailable", "配置服务暂不可用")
			return
		}
		var req configPutRequest
		if !decodeJSONBody(w, r, &req, false) {
			return
		}
		req.Remote.HAURL = config.NormalizeHAURL(req.Remote.HAURL)
		cfg := config.Config{
			SchemaVersion: req.SchemaVersion,
			Device:        req.Device,
			Capture:       req.Capture,
			Remote:        req.Remote,
		}
		cfg.Capture.Normalize()
		if err := cfg.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_config", "配置参数无效，请检查电视地址、端口和采集参数")
			return
		}
		if err := s.deps.UpdateConfig(r.Context(), cfg); err != nil {
			if errors.Is(err, ErrInvalidInput) {
				writeError(w, http.StatusBadRequest, "invalid_config", "配置参数无效")
				return
			}
			writeError(w, http.StatusInternalServerError, "config_update_failed", "保存或应用配置失败")
			return
		}
		writeJSON(w, http.StatusOK, s.toConfigResponse(cfg))

	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodPut)
	}
}

func (s *server) toConfigResponse(cfg config.Config) configResponse {
	return configResponse{
		SchemaVersion:     cfg.SchemaVersion,
		Device:            cfg.Device,
		Capture:           cfg.Capture,
		Remote:            cfg.Remote,
		HATokenConfigured: s.remoteConfigured(),
	}
}

func (s *server) handleControl(w http.ResponseWriter, r *http.Request, action string) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if !consumeOptionalEmptyJSON(w, r) {
		return
	}
	if s.deps.Control == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "采集控制服务暂不可用")
		return
	}
	if err := s.deps.Control(r.Context(), action); err != nil {
		writeError(w, http.StatusInternalServerError, "control_failed", "执行采集控制操作失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"action": action,
	})
}

func (s *server) handleDeviceTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req deviceTestRequest
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	if req.Port != 0 && req.ADBPort != 0 && req.Port != req.ADBPort {
		writeError(w, http.StatusBadRequest, "invalid_device", "端口参数冲突")
		return
	}

	ip := strings.TrimSpace(req.IP)
	port := req.Port
	if port == 0 {
		port = req.ADBPort
	}

	if ip == "" && s.deps.GetConfig != nil {
		if cfg, err := s.deps.GetConfig(r.Context()); err == nil {
			ip = strings.TrimSpace(cfg.Device.IP)
			if port == 0 {
				port = cfg.Device.ADBPort
			}
		}
	}
	if port == 0 {
		port = config.DefaultADBPort
	}
	if ip == "" {
		writeError(w, http.StatusBadRequest, "invalid_device", "请先填写电视 IP 地址")
		return
	}

	tmp := config.Default()
	tmp.Device = config.DeviceConfig{IP: ip, ADBPort: port}
	if err := tmp.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_device", "电视 IP 或 ADB 端口无效")
		return
	}

	if s.deps.TestDevice == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "设备测试服务暂不可用")
		return
	}
	st, err := s.deps.TestDevice(r.Context(), ip, port)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			writeError(w, http.StatusGatewayTimeout, "device_test_timeout", "连接电视超时，请检查网络和网络调试开关")
			return
		}
		writeError(w, http.StatusBadGateway, "device_test_failed", "无法连接电视，请检查网络和 ADB 调试状态")
		return
	}
	writeJSON(w, http.StatusOK, deviceTestResponse{
		IP:    ip,
		Port:  port,
		State: st,
		OK:    st == adb.StateAuthorized,
	})
}

func (s *server) handleScreenshots(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if s.deps.Screenshots == nil {
			writeError(w, http.StatusServiceUnavailable, "service_unavailable", "截图服务暂不可用")
			return
		}
		items, err := s.deps.Screenshots.List()
		if err != nil {
			writeError(w, http.StatusInternalServerError, "screenshot_list_failed", "读取截图列表失败")
			return
		}
		if items == nil {
			items = []screenshot.Snapshot{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"screenshots": items,
		})

	case http.MethodPost:
		if !consumeOptionalEmptyJSON(w, r) {
			return
		}
		if s.deps.Screenshots == nil {
			writeError(w, http.StatusServiceUnavailable, "service_unavailable", "截图服务暂不可用")
			return
		}
		snap, err := s.deps.Screenshots.Take(r.Context())
		if err != nil {
			if errors.Is(err, screenshot.ErrInvalidPNG) {
				writeError(w, http.StatusBadGateway, "screenshot_failed", "电视返回了无效的截图数据")
				return
			}
			writeError(w, http.StatusBadGateway, "screenshot_failed", "截图失败，请确认电视已连接并授权")
			return
		}
		writeJSON(w, http.StatusCreated, snap)

	default:
		writeMethodNotAllowed(w, http.MethodGet, http.MethodPost)
	}
}

func (s *server) handleScreenshotGet(w http.ResponseWriter, r *http.Request, rawName string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet, http.MethodHead)
		return
	}
	if s.deps.Screenshots == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "截图服务暂不可用")
		return
	}

	// Reject any path separators, traversal segments, or encoded slashes before unescaping.
	lowerRaw := strings.ToLower(rawName)
	if rawName == "" ||
		strings.Contains(rawName, "..") ||
		strings.ContainsAny(rawName, `/\`) ||
		strings.Contains(lowerRaw, "%2f") ||
		strings.Contains(lowerRaw, "%5c") {
		writeError(w, http.StatusBadRequest, "invalid_screenshot_name", "无效的截图文件名")
		return
	}

	name, err := url.PathUnescape(rawName)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_screenshot_name", "无效的截图文件名")
		return
	}

	rc, err := s.deps.Screenshots.Open(name)
	if err != nil {
		switch {
		case errors.Is(err, screenshot.ErrInvalidName):
			writeError(w, http.StatusBadRequest, "invalid_screenshot_name", "无效的截图文件名")
		case errors.Is(err, os.ErrNotExist):
			writeError(w, http.StatusNotFound, "screenshot_not_found", "截图不存在")
		default:
			writeError(w, http.StatusInternalServerError, "screenshot_read_failed", "读取截图失败")
		}
		return
	}
	defer rc.Close()

	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, name))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, no-cache")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, rc)
}

func (s *server) handleRemoteStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	ctrl := s.currentRemote()
	if ctrl == nil {
		writeJSON(w, http.StatusOK, remoteStatusResponse{
			Provider:   "home_assistant",
			Configured: false,
			Actions:    []remote.ActionInfo{},
		})
		return
	}

	actions := ctrl.ActionInfos()
	if actions == nil {
		actions = []remote.ActionInfo{}
	}
	writeJSON(w, http.StatusOK, remoteStatusResponse{
		Provider:    ctrl.Provider(),
		Configured:  ctrl.Configured(),
		Actions:     actions,
		LastCommand: ctrl.LastCommand(),
	})
}

func (s *server) handleRemoteAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	var req remoteActionRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	actionID := strings.TrimSpace(req.Action)
	if actionID == "" {
		status, code, msg := remote.ErrorCode(remote.ErrInvalidAction)
		writeError(w, status, code, msg)
		return
	}

	ctrl := s.currentRemote()
	if ctrl == nil {
		status, code, msg := remote.ErrorCode(remote.ErrRemoteNotConfigured)
		writeError(w, status, code, msg)
		return
	}

	// Validate action against the controller's advertised capability whitelist
	// before invoking Send so unknown actions never hit Home Assistant.
	act := remote.Action(actionID)
	caps := ctrl.Capabilities()
	if len(caps) > 0 && !hasAction(caps, act) {
		status, code, msg := remote.ErrorCode(remote.ErrInvalidAction)
		writeError(w, status, code, msg)
		return
	}

	if err := ctrl.Send(r.Context(), remote.Command{Action: act, Value: req.Value}); err != nil {
		status, code, msg := remote.ErrorCode(err)
		writeError(w, status, code, msg)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"action": actionID,
	})
}

func (s *server) handleRemoteTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if !consumeOptionalEmptyJSON(w, r) {
		return
	}
	ctrl := s.currentRemote()
	if ctrl == nil {
		status, code, msg := remote.ErrorCode(remote.ErrRemoteNotConfigured)
		writeError(w, status, code, msg)
		return
	}
	if err := ctrl.Test(r.Context()); err != nil {
		status, code, msg := remote.ErrorCode(err)
		writeError(w, status, code, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true,
	})
}

func (s *server) handleRemoteConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeMethodNotAllowed(w, http.MethodPut)
		return
	}
	if s.deps.UpdateRemoteConfig == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "遥控配置服务暂不可用")
		return
	}

	var patch RemoteConfigPatch
	if !decodeJSONBody(w, r, &patch, false) {
		return
	}

	patch.HABaseURL = config.NormalizeHAURL(patch.HABaseURL)
	if patch.HABaseURL != "" {
		tmp := config.Default()
		tmp.Remote.HAURL = patch.HABaseURL
		if err := tmp.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_remote_config", "Home Assistant 地址无效：请填写本机（如 http://127.0.0.1:8123）或局域网地址，不支持公网地址或路径后缀")
			return
		}
	}
	if patch.Token != nil {
		trimmed := strings.TrimSpace(*patch.Token)
		if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
			writeError(w, http.StatusBadRequest, "invalid_remote_config", "Home Assistant 令牌格式无效")
			return
		}
		patch.Token = &trimmed
	}

	if err := s.deps.UpdateRemoteConfig(r.Context(), patch); err != nil {
		if errors.Is(err, ErrInvalidInput) {
			writeError(w, http.StatusBadRequest, "invalid_remote_config", "Home Assistant 配置无效")
			return
		}
		writeError(w, http.StatusInternalServerError, "remote_config_failed", "保存 Home Assistant 配置失败")
		return
	}

	writeJSON(w, http.StatusOK, remoteConfigResponse{
		OK:         true,
		HABaseURL:  patch.HABaseURL,
		Configured: s.remoteConfigured(),
	})
}

func (s *server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if s.deps.Updater == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "在线更新服务暂不可用")
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Updater.Snapshot())
}

func (s *server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if !consumeOptionalEmptyJSON(w, r) {
		return
	}
	if s.deps.Updater == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "在线更新服务暂不可用")
		return
	}
	if _, err := s.deps.Updater.Check(r.Context()); err != nil {
		if errors.Is(err, update.ErrNoRelease) {
			writeError(w, http.StatusNotFound, "update_not_found", "GitHub 上暂未找到可用的 x86_64 安装包")
			return
		}
		writeError(w, http.StatusBadGateway, "update_check_failed", "连接 GitHub 检查最新版本失败，请确认 NAS 可访问外网")
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Updater.Snapshot())
}

func (s *server) handleUpdateFetch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if !consumeOptionalEmptyJSON(w, r) {
		return
	}
	if s.deps.Updater == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "在线更新服务暂不可用")
		return
	}
	if _, err := s.deps.Updater.StartFetch(r.Context()); err != nil {
		switch {
		case errors.Is(err, update.ErrDownloadInProgress):
			writeError(w, http.StatusConflict, "update_busy", "新版本安装包正在下载中，请稍候")
		case errors.Is(err, update.ErrNoRelease):
			writeError(w, http.StatusNotFound, "update_not_found", "未找到可下载的新版本安装包")
		case errors.Is(err, update.ErrUntrustedURL):
			writeError(w, http.StatusBadGateway, "update_untrusted_url", "拒绝非 GitHub 官方下载地址")
		default:
			writeError(w, http.StatusBadGateway, "update_fetch_failed", "拉取 GitHub 安装包失败，请重试")
		}
		return
	}
	writeJSON(w, http.StatusAccepted, s.deps.Updater.Snapshot())
}

func (s *server) handleUpdateDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet, http.MethodHead)
		return
	}
	if s.deps.Updater == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "在线更新服务暂不可用")
		return
	}
	name, rc, size, err := s.deps.Updater.OpenReady()
	if err != nil {
		writeError(w, http.StatusNotFound, "update_not_ready", "尚未拉取并校验新版本安装包，请先点击拉取")
		return
	}
	defer rc.Close()

	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	h.Set("Content-Length", fmt.Sprintf("%d", size))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, rc)
}

// handleUpdateApply performs a one-click binary update: download, SHA-256 verify,
// smoke test, atomic swap, then restart into the new binary. Only the Go binary is
// replaced; a changed companion set is refused so users fall back to a full .fpk.
// POST /api/v1/update/apply
func (s *server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if !consumeOptionalEmptyJSON(w, r) {
		return
	}
	if s.deps.ApplySelfUpdate == nil || s.deps.Updater == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "在线更新服务暂不可用")
		return
	}
	if snap := s.deps.Updater.Snapshot(); !snap.SelfUpdate.Capable {
		reason := snap.SelfUpdate.Reason
		if reason == "" {
			reason = "当前安装方式不支持一键更新，请下载 .fpk 覆盖安装"
		}
		writeError(w, http.StatusConflict, "update_unsupported", reason)
		return
	}

	res, err := s.deps.ApplySelfUpdate(r.Context())
	if err != nil {
		switch {
		case errors.Is(err, ErrUpdateInProgress) || errors.Is(err, update.ErrApplyInProgress):
			writeError(w, http.StatusConflict, "update_busy", "更新正在进行中，请稍候")
		case errors.Is(err, update.ErrNoUpdate):
			writeError(w, http.StatusConflict, "update_no_update", "当前已是最新版本，无需更新")
		case errors.Is(err, update.ErrSelfUpdateUnavailable):
			writeError(w, http.StatusConflict, "update_unsupported", "当前安装方式不支持一键更新，"+"请下载 .fpk 覆盖安装")
		case errors.Is(err, update.ErrNoSelfUpdateAsset):
			writeError(w, http.StatusBadGateway, "update_no_asset", "该版本未提供一键更新包，请下载 .fpk 覆盖安装")
		case errors.Is(err, update.ErrBundleMismatch):
			writeError(w, http.StatusConflict, "update_bundle_mismatch", "本次更新包含底层组件变更，需要完整 .fpk 安装包")
		case errors.Is(err, update.ErrChecksumMismatch):
			writeError(w, http.StatusBadGateway, "update_checksum", "更新包 SHA-256 校验失败，已中止")
		case errors.Is(err, update.ErrSmokeTestFailed):
			writeError(w, http.StatusBadGateway, "update_smoke_failed", "新版本程序自检失败，已保留当前版本")
		case errors.Is(err, update.ErrUntrustedURL):
			writeError(w, http.StatusBadGateway, "update_untrusted_url", "拒绝非 GitHub 官方下载地址")
		default:
			writeError(w, http.StatusInternalServerError, "update_apply_failed", "应用更新失败，请稍后重试")
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"version":    res.Version,
		"restarting": res.Restarting,
	})
}

// handleLogs returns the newest captured log records for the in-app log panel.
// GET /api/v1/logs?tail=300
func (s *server) handleLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, http.MethodGet)
		return
	}
	if s.deps.LogBuffer == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "日志服务暂不可用")
		return
	}

	tail := 300
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 2000 {
			tail = n
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"entries": s.deps.LogBuffer.Tail(tail),
		"now":     time.Now(),
	})
}

// handleClientLog records a browser-side event (player negotiation, fallback
// decisions) next to the server logs so one copy captures the whole picture.
// POST /api/v1/logs/client
func (s *server) handleClientLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, http.MethodPost)
		return
	}
	if s.deps.LogBuffer == nil {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "日志服务暂不可用")
		return
	}

	var body struct {
		Level   string `json:"level"`
		Message string `json:"message"`
	}
	if !decodeJSONBody(w, r, &body, false) {
		return
	}

	level := strings.ToLower(strings.TrimSpace(body.Level))
	switch level {
	case "info", "warn", "error":
	default:
		level = "info"
	}

	message := strings.TrimSpace(body.Message)
	if message == "" {
		writeError(w, http.StatusBadRequest, "invalid_input", "日志内容不能为空")
		return
	}
	if len(message) > logging.MaxEntryMessageBytes {
		message = message[:logging.MaxEntryMessageBytes]
	}

	s.deps.LogBuffer.Add(level, "web", message)
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleWHEP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodOptions:
	default:
		writeMethodNotAllowed(w, http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodOptions)
		return
	}
	if r.ContentLength > maxWHEPBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体过大")
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxWHEPBodyBytes)
	}

	var proxy http.Handler
	if s.deps.WHEPProxy != nil {
		proxy = s.deps.WHEPProxy()
	}
	if proxy == nil {
		writeError(w, http.StatusServiceUnavailable, "stream_not_ready", "视频流尚未就绪")
		return
	}
	proxy.ServeHTTP(w, r)
}

func (s *server) handleHLS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeMethodNotAllowed(w, http.MethodGet, http.MethodHead)
		return
	}

	var proxy http.Handler
	if s.deps.HLSProxy != nil {
		proxy = s.deps.HLSProxy()
	}
	if proxy == nil {
		writeError(w, http.StatusServiceUnavailable, "stream_not_ready", "视频流尚未就绪")
		return
	}
	proxy.ServeHTTP(w, r)
}

func (s *server) currentRemote() remote.Controller {
	if s.deps.Remote == nil {
		return nil
	}
	return s.deps.Remote()
}

func (s *server) remoteConfigured() bool {
	ctrl := s.currentRemote()
	return ctrl != nil && ctrl.Configured()
}

// ServeUnix serves h over a Unix domain socket at sockPath with file mode perm
// (defaulting to 0660 when perm is 0 so fnOS gateway access is configurable).
// It removes a stale socket before listening, shuts down gracefully when ctx is
// canceled, and removes the socket file on exit.
func ServeUnix(ctx context.Context, sockPath string, perm fs.FileMode, h http.Handler) error {
	if strings.TrimSpace(sockPath) == "" {
		return errors.New("api: socket path is required")
	}
	if h == nil {
		return errors.New("api: http handler is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil
	}

	if info, err := os.Lstat(sockPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("api: %s exists and is not a unix socket", sockPath)
		}
		if err := os.Remove(sockPath); err != nil {
			return fmt.Errorf("api: remove stale socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("api: stat socket: %w", err)
	}

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("api: listen unix socket: %w", err)
	}

	if perm == 0 {
		perm = defaultSocketPerm
	}
	if err := os.Chmod(sockPath, perm); err != nil {
		_ = ln.Close()
		_ = os.Remove(sockPath)
		return fmt.Errorf("api: chmod unix socket: %w", err)
	}

	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()

	select {
	case err := <-errCh:
		_ = os.Remove(sockPath)
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		shutdownErr := srv.Shutdown(shutdownCtx)
		serveErr := <-errCh
		_ = os.Remove(sockPath)
		if shutdownErr != nil {
			return shutdownErr
		}
		return serveErr
	}
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) bool {
	if r.ContentLength > maxJSONBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体过大")
		return false
	}
	if r.Body == nil {
		if allowEmpty {
			return true
		}
		writeError(w, http.StatusBadRequest, "invalid_json", "请求体不能为空")
		return false
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) && allowEmpty {
			return true
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体过大")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_json", "请求 JSON 格式或字段无效")
		return false
	}

	// Reject trailing non-whitespace content after the JSON object.
	var extra any
	if err := dec.Decode(&extra); err != nil {
		if errors.Is(err, io.EOF) {
			return true
		}
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体过大")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_json", "请求 JSON 格式无效")
		return false
	}

	writeError(w, http.StatusBadRequest, "invalid_json", "请求体只允许单个 JSON 对象")
	return false
}

func consumeOptionalEmptyJSON(w http.ResponseWriter, r *http.Request) bool {
	var empty struct{}
	return decodeJSONBody(w, r, &empty, true)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "encode_failed", "响应编码失败")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	data, _ := json.Marshal(apiErrorEnvelope{
		Error: apiErrorBody{
			Code:    code,
			Message: message,
		},
	})
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeMethodNotAllowed(w http.ResponseWriter, allowed ...string) {
	if len(allowed) > 0 {
		w.Header().Set("Allow", strings.Join(allowed, ", "))
	}
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "不支持的请求方法")
}

func normalizeBasePrefix(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultBasePrefix
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "/" || cleaned == "." {
		return ""
	}
	return strings.TrimRight(cleaned, "/")
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func isSameOriginRequest(origin string, r *http.Request) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}

	for _, candidate := range sameOriginHostCandidates(r) {
		if isSameOriginHost(origin, candidate) {
			return true
		}
	}

	// Fetch Metadata: browsers set Sec-Fetch-Site themselves and page scripts cannot
	// override it, so "same-origin" is a trustworthy signal that the request came
	// from a page on this very origin. Some gateways strip it, hence the next check.
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "same-origin") {
		return true
	}

	// Custom request header from our own page. Cross-site scripts cannot set it
	// without triggering a CORS preflight, which this server does not allow.
	return strings.EqualFold(strings.TrimSpace(r.Header.Get(clientHeader)), clientHeaderValue)
}

// sameOriginHostCandidates lists every host spelling a reverse proxy may have left
// on the request: the raw Host, X-Forwarded-Host (comma list, optionally paired with
// X-Forwarded-Port) and the RFC 7239 Forwarded header.
func sameOriginHostCandidates(r *http.Request) []string {
	var out []string
	seen := map[string]bool{}
	add := func(host string) {
		host = strings.TrimSpace(host)
		if host == "" || seen[host] {
			return
		}
		seen[host] = true
		out = append(out, host)
	}

	add(r.Host)

	xfhPort := firstHeaderValue(r.Header.Get("X-Forwarded-Port"))
	for _, raw := range strings.Split(r.Header.Get("X-Forwarded-Host"), ",") {
		host := strings.TrimSpace(raw)
		if host == "" {
			continue
		}
		// Some proxies keep the port only in X-Forwarded-Port; reconstruct it.
		if xfhPort != "" && !strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			add(net.JoinHostPort(host, xfhPort))
		}
		add(host)
	}

	for _, forwarded := range strings.Split(r.Header.Get("Forwarded"), ",") {
		for _, part := range strings.Split(forwarded, ";") {
			part = strings.TrimSpace(part)
			if len(part) > 5 && strings.EqualFold(part[:5], "host=") {
				add(strings.Trim(part[5:], `"`))
			}
		}
	}
	return out
}

func firstHeaderValue(raw string) string {
	if idx := strings.Index(raw, ","); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(raw)
}

func isSameOriginHost(origin, reqHost string) bool {
	reqHost = strings.TrimSpace(reqHost)
	if reqHost == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return false
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return strings.EqualFold(normalizeHostPort(u.Host, u.Scheme), normalizeHostPort(reqHost, u.Scheme))
}

func normalizeHostPort(hostPort, scheme string) string {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return strings.TrimPrefix(strings.TrimSuffix(hostPort, "]"), "[")
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		return host
	}
	return net.JoinHostPort(host, port)
}

func hasAction(list []remote.Action, target remote.Action) bool {
	for _, a := range list {
		if a == target {
			return true
		}
	}
	return false
}
