package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
	"github.com/IronManCantFix/air_tv_fn/internal/logging"
	"github.com/IronManCantFix/air_tv_fn/internal/remote"
	"github.com/IronManCantFix/air_tv_fn/internal/screenshot"
	"github.com/IronManCantFix/air_tv_fn/internal/update"
)

var testPNG = []byte{
	0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
}

type fakeRemoteController struct {
	provider   string
	configured bool
	caps       []remote.Action
	infos      []remote.ActionInfo
	last       *remote.LastCommand

	sendCalls atomic.Int32
	testCalls atomic.Int32
	sendFn    func(ctx context.Context, cmd remote.Command) error
	testFn    func(ctx context.Context) error
}

func newFakeRemote(configured bool) *fakeRemoteController {
	return &fakeRemoteController{
		provider:   "home_assistant",
		configured: configured,
		caps: []remote.Action{
			remote.ActionPower,
			remote.ActionInputSwitch,
			remote.ActionMute,
			remote.ActionUp,
			remote.ActionDown,
			remote.ActionLeft,
			remote.ActionRight,
			remote.ActionOK,
			remote.ActionBack,
			remote.ActionHome,
			remote.ActionMenu,
			remote.ActionVolumeUp,
			remote.ActionVolumeDown,
			remote.ActionChannelUp,
			remote.ActionChannelDown,
		},
		infos: []remote.ActionInfo{
			{Action: remote.ActionPower, Label: "电源", Group: "top", Enabled: true},
			{Action: remote.ActionLeft, Label: "左", Group: "dpad", Enabled: true},
			{Action: remote.ActionHome, Label: "主页", Group: "nav", Enabled: true},
		},
	}
}

func (f *fakeRemoteController) Provider() string              { return f.provider }
func (f *fakeRemoteController) Configured() bool              { return f.configured }
func (f *fakeRemoteController) Capabilities() []remote.Action { return f.caps }
func (f *fakeRemoteController) ActionInfos() []remote.ActionInfo {
	return f.infos
}
func (f *fakeRemoteController) LastCommand() *remote.LastCommand { return f.last }
func (f *fakeRemoteController) Send(ctx context.Context, cmd remote.Command) error {
	f.sendCalls.Add(1)
	if f.sendFn != nil {
		return f.sendFn(ctx, cmd)
	}
	return nil
}
func (f *fakeRemoteController) Test(ctx context.Context) error {
	f.testCalls.Add(1)
	if f.testFn != nil {
		return f.testFn(ctx)
	}
	return nil
}

func assertErrorJSON(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, wantCode string) {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, wantStatus, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
		t.Fatalf("unexpected Access-Control-Allow-Origin: %q", acao)
	}
	var env apiErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error json: %v; body = %s", err, rec.Body.String())
	}
	if env.Error.Code != wantCode {
		t.Fatalf("error.code = %q, want %q; body = %s", env.Error.Code, wantCode, rec.Body.String())
	}
	if strings.TrimSpace(env.Error.Message) == "" {
		t.Fatalf("error.message should be non-empty")
	}
}

func TestStatusShape(t *testing.T) {
	h := New(Deps{
		Status: func(context.Context) StatusResponse {
			return StatusResponse{
				Device: DeviceStatus{
					IP:    "192.168.5.20",
					Port:  5555,
					State: string(adb.StateAuthorized),
				},
				Capture: CaptureStatus{
					Phase:        "streaming",
					Resolution:   "1080P",
					FPS:          30,
					BitrateMbps:  4,
					ActualWidth:  1920,
					ActualHeight: 1080,
					Attempt:      0,
				},
				Stream: StreamStatus{
					Ready: true,
					Path:  "airtv",
				},
				LastError: "",
				Version:   "0.1.0",
			}
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unexpected CORS header")
	}

	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}

	for _, key := range []string{"device", "capture", "stream", "lastError", "version", "webrtcUrl", "hlsUrl"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("missing top-level key %q in %s", key, rec.Body.String())
		}
	}
	if got := raw["webrtcUrl"]; got != "./stream/whep" {
		t.Fatalf("webrtcUrl = %v, want ./stream/whep", got)
	}
	if got := raw["hlsUrl"]; got != "./stream/hls/index.m3u8" {
		t.Fatalf("hlsUrl = %v, want ./stream/hls/index.m3u8", got)
	}

	var typed StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &typed); err != nil {
		t.Fatalf("unmarshal typed status: %v", err)
	}
	if typed.Device.IP != "192.168.5.20" || typed.Device.Port != 5555 || typed.Device.State != "authorized" {
		t.Fatalf("unexpected device: %+v", typed.Device)
	}
	if typed.Capture.Phase != "streaming" || typed.Capture.ActualWidth != 1920 || typed.Capture.ActualHeight != 1080 {
		t.Fatalf("unexpected capture: %+v", typed.Capture)
	}
	if !typed.Stream.Ready || typed.Stream.Path != "airtv" {
		t.Fatalf("unexpected stream: %+v", typed.Stream)
	}
}

func TestGatewayPrefixRouting(t *testing.T) {
	var gotWHEPPath, gotWHEPPrefix string
	var gotHLSPath string
	var gotWebPath string

	h := New(Deps{
		Status: func(context.Context) StatusResponse {
			return StatusResponse{
				Capture: CaptureStatus{Phase: "streaming"},
				Stream:  StreamStatus{Ready: true, Path: "airtv"},
				Version: "1.0.0",
			}
		},
		WHEPProxy: func() http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotWHEPPath = r.URL.Path
				gotWHEPPrefix = r.Header.Get(prefixHeader)
				w.WriteHeader(http.StatusCreated)
			})
		},
		HLSProxy: func() http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotHLSPath = r.URL.Path
				w.WriteHeader(http.StatusOK)
			})
		},
		WebHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotWebPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
		}),
	})

	// Both prefixed and unprefixed status routes must return 200.
	for _, target := range []string{"/api/v1/status", "/app/airtv/api/v1/status"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", target, rec.Code)
		}
	}

	// Prefixed WHEP must strip prefix from URL path and forward X-AirTV-Prefix.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/app/airtv/stream/whep", strings.NewReader("v=0"))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /app/airtv/stream/whep = %d, want 201", rec.Code)
	}
	if gotWHEPPath != "/stream/whep" || gotWHEPPrefix != "/app/airtv" {
		t.Fatalf("WHEP got path=%q prefix=%q, want /stream/whep and /app/airtv", gotWHEPPath, gotWHEPPrefix)
	}

	// Unprefixed WHEP must NOT allow client-spoofed X-AirTV-Prefix.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/stream/whep/sess-1", strings.NewReader("v=0"))
	req.Header.Set(prefixHeader, "/evil")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /stream/whep/sess-1 = %d, want 201", rec.Code)
	}
	if gotWHEPPath != "/stream/whep/sess-1" || gotWHEPPrefix != "" {
		t.Fatalf("unprefixed WHEP got path=%q prefix=%q, want /stream/whep/sess-1 and empty", gotWHEPPath, gotWHEPPrefix)
	}

	// Prefixed HLS.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/airtv/stream/hls/index.m3u8", nil))
	if rec.Code != http.StatusOK || gotHLSPath != "/stream/hls/index.m3u8" {
		t.Fatalf("HLS got code=%d path=%q", rec.Code, gotHLSPath)
	}

	// Bare prefix redirects to trailing slash; trailing slash delegates to WebHandler with "/".
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/airtv", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/app/airtv/" {
		t.Fatalf("GET /app/airtv got code=%d location=%q, want 302 /app/airtv/", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/airtv/", nil))
	if rec.Code != http.StatusOK || gotWebPath != "/" {
		t.Fatalf("GET /app/airtv/ got code=%d webPath=%q", rec.Code, gotWebPath)
	}

	// Nil WHEP/HLS proxies return 503 stream_not_ready.
	hNil := New(Deps{})
	rec = httptest.NewRecorder()
	hNil.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/stream/whep", strings.NewReader("v=0")))
	assertErrorJSON(t, rec, http.StatusServiceUnavailable, "stream_not_ready")

	rec = httptest.NewRecorder()
	hNil.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stream/hls/index.m3u8", nil))
	assertErrorJSON(t, rec, http.StatusServiceUnavailable, "stream_not_ready")
}

func TestOriginValidationOnMutations(t *testing.T) {
	var calls int
	h := New(Deps{
		Control: func(context.Context, string) error {
			calls++
			return nil
		},
	})

	// Cross-origin POST must be rejected with 403 forbidden_origin.
	req := httptest.NewRequest(http.MethodPost, "http://nas.local:5666/api/v1/service/stop", strings.NewReader("{}"))
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusForbidden, "forbidden_origin")
	if calls != 0 {
		t.Fatalf("Control called %d times on cross-origin request, want 0", calls)
	}

	// Null origin on mutation must also be rejected.
	req = httptest.NewRequest(http.MethodPost, "http://nas.local:5666/api/v1/service/stop", strings.NewReader("{}"))
	req.Header.Set("Origin", "null")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusForbidden, "forbidden_origin")

	// Port mismatch must be rejected.
	req = httptest.NewRequest(http.MethodPost, "http://nas.local:5666/api/v1/service/stop", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://nas.local:9999")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusForbidden, "forbidden_origin")

	// Same-origin POST succeeds.
	req = httptest.NewRequest(http.MethodPost, "http://nas.local:5666/api/v1/service/stop", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://nas.local:5666")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("same-origin POST got code=%d calls=%d, want 200 and 1", rec.Code, calls)
	}

	// Same-origin without Origin header (e.g. local unix-socket curl) succeeds.
	req = httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/service/stop", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || calls != 2 {
		t.Fatalf("no-origin POST got code=%d calls=%d, want 200 and 2", rec.Code, calls)
	}
}

func TestConfigPutValidates(t *testing.T) {
	stored := config.Default()
	var updateCalls int
	fr := newFakeRemote(true)

	h := New(Deps{
		GetConfig: func(context.Context) (config.Config, error) {
			return stored, nil
		},
		UpdateConfig: func(_ context.Context, cfg config.Config) error {
			updateCalls++
			stored = cfg
			return nil
		},
		Remote: func() remote.Controller { return fr },
	})

	// Invalid public IP -> 400, UpdateConfig not called.
	badCfg := config.Default()
	badCfg.Device.IP = "8.8.8.8"
	body, _ := json.Marshal(badCfg)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(body)))
	assertErrorJSON(t, rec, http.StatusBadRequest, "invalid_config")
	if updateCalls != 0 {
		t.Fatalf("UpdateConfig called %d times for invalid IP, want 0", updateCalls)
	}

	// Unknown field -> 400 invalid_json.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"schema_version":1,"unknownField":true}`)))
	assertErrorJSON(t, rec, http.StatusBadRequest, "invalid_json")

	// Round-trip GET -> spread -> PUT (matching web/app.js behavior with haTokenConfigured).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/config", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/config = %d, want 200", rec.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal GET config: %v", err)
	}
	if got["haTokenConfigured"] != true {
		t.Fatalf("haTokenConfigured = %v, want true", got["haTokenConfigured"])
	}
	got["device"] = map[string]any{"ip": "192.168.5.20", "adb_port": 5555}
	putBytes, _ := json.Marshal(got)

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/config", bytes.NewReader(putBytes)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/config = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if updateCalls != 1 || stored.Device.IP != "192.168.5.20" {
		t.Fatalf("unexpected updateCalls=%d stored.Device.IP=%q", updateCalls, stored.Device.IP)
	}
}

func TestRemoteConfigPutNoTokenEcho(t *testing.T) {
	const secretToken = "eyJ0eXAiOiJKV1QiLCJhbGciOiJIUzI1NiJ9.super-secret-ha-token"
	var gotPatch RemoteConfigPatch
	fr := newFakeRemote(true)

	h := New(Deps{
		Remote: func() remote.Controller { return fr },
		UpdateRemoteConfig: func(_ context.Context, patch RemoteConfigPatch) error {
			gotPatch = patch
			return nil
		},
	})

	payload := `{"haBaseUrl":"http://192.168.5.100:8123","token":"` + secretToken + `"}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/remote/config", strings.NewReader(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/remote/config = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if gotPatch.HABaseURL != "http://192.168.5.100:8123" || gotPatch.Token == nil || *gotPatch.Token != secretToken {
		t.Fatalf("unexpected patch passed to UpdateRemoteConfig: %+v", gotPatch)
	}
	if strings.Contains(rec.Body.String(), secretToken) {
		t.Fatalf("response echoed HA token: %s", rec.Body.String())
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), `"token"`) {
		t.Fatalf("response must not include token field: %s", rec.Body.String())
	}

	// Reject public HA URL with 400.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/remote/config", strings.NewReader(`{"haBaseUrl":"http://8.8.8.8:8123"}`)))
	assertErrorJSON(t, rec, http.StatusBadRequest, "invalid_remote_config")
}

func TestServiceRoutes(t *testing.T) {
	var actions []string
	h := New(Deps{
		Control: func(_ context.Context, action string) error {
			actions = append(actions, action)
			return nil
		},
	})

	for _, tc := range []struct {
		path   string
		action string
	}{
		{"/api/v1/service/start", "start"},
		{"/api/v1/service/stop", "stop"},
		{"/api/v1/service/restart", "restart"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader("{}")))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s = %d, want 200; body = %s", tc.path, rec.Code, rec.Body.String())
		}
	}

	want := []string{"start", "stop", "restart"}
	if len(actions) != len(want) {
		t.Fatalf("actions = %v, want %v", actions, want)
	}
	for i := range want {
		if actions[i] != want[i] {
			t.Fatalf("actions[%d] = %q, want %q", i, actions[i], want[i])
		}
	}
}

func TestDeviceAliases(t *testing.T) {
	var actions []string
	h := New(Deps{
		Control: func(_ context.Context, action string) error {
			actions = append(actions, action)
			return nil
		},
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/device/connect", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/device/connect = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/device/disconnect", strings.NewReader("{}")))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/device/disconnect = %d, want 200", rec.Code)
	}

	// connect is its own action now: an explicit retry that cuts the backoff short.
	if len(actions) != 2 || actions[0] != "connect" || actions[1] != "stop" {
		t.Fatalf("alias actions = %v, want [connect stop]", actions)
	}
}

func TestDeviceTestRoute(t *testing.T) {
	cfg := config.Default()
	cfg.Device.IP = "192.168.5.30"
	cfg.Device.ADBPort = 5556

	var gotIP string
	var gotPort int
	h := New(Deps{
		GetConfig: func(context.Context) (config.Config, error) { return cfg, nil },
		TestDevice: func(_ context.Context, ip string, port int) (adb.State, error) {
			gotIP = ip
			gotPort = port
			return adb.StateAuthorized, nil
		},
	})

	// Explicit ip + port.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/device/test", strings.NewReader(`{"ip":"192.168.5.20","port":5555}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/device/test = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if gotIP != "192.168.5.20" || gotPort != 5555 {
		t.Fatalf("TestDevice got (%q, %d), want (192.168.5.20, 5555)", gotIP, gotPort)
	}
	var resp deviceTestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.State != adb.StateAuthorized || !resp.OK {
		t.Fatalf("unexpected device test response: %+v", resp)
	}

	// Empty body falls back to current config.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/device/test", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback POST /api/v1/device/test = %d, want 200", rec.Code)
	}
	if gotIP != "192.168.5.30" || gotPort != 5556 {
		t.Fatalf("fallback TestDevice got (%q, %d), want (192.168.5.30, 5556)", gotIP, gotPort)
	}

	// Invalid public IP rejected with 400.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/device/test", strings.NewReader(`{"ip":"1.1.1.1","port":5555}`)))
	assertErrorJSON(t, rec, http.StatusBadRequest, "invalid_device")
}

func TestMethodNotAllowed(t *testing.T) {
	h := New(Deps{
		Status: func(context.Context) StatusResponse { return StatusResponse{} },
	})

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/status"},
		{http.MethodDelete, "/api/v1/config"},
		{http.MethodGet, "/api/v1/service/start"},
		{http.MethodGet, "/api/v1/device/connect"},
		{http.MethodGet, "/api/v1/device/test"},
		{http.MethodDelete, "/api/v1/screenshots"},
		{http.MethodPost, "/api/v1/screenshots/20261229-120000-001.png"},
		{http.MethodPost, "/api/v1/remote"},
		{http.MethodGet, "/api/v1/remote/actions"},
		{http.MethodGet, "/api/v1/remote/test"},
		{http.MethodPost, "/api/v1/remote/config"},
		{http.MethodGet, "/stream/whep"},
		{http.MethodPost, "/stream/hls/index.m3u8"},
	}

	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		assertErrorJSON(t, rec, http.StatusMethodNotAllowed, "method_not_allowed")
		if rec.Header().Get("Allow") == "" {
			t.Fatalf("%s %s missing Allow header", tc.method, tc.path)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	h := New(Deps{
		UpdateConfig: func(context.Context, config.Config) error { return nil },
		Remote:       func() remote.Controller { return newFakeRemote(true) },
		WHEPProxy: func() http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, err := io.ReadAll(r.Body)
				if err != nil {
					var maxErr *http.MaxBytesError
					if errors.As(err, &maxErr) {
						writeError(w, http.StatusRequestEntityTooLarge, "body_too_large", "请求体过大")
						return
					}
				}
				w.WriteHeader(http.StatusCreated)
			})
		},
	})

	// >64 KiB JSON body -> 413 body_too_large.
	bigJSON := `{"action":"` + strings.Repeat("a", maxJSONBodyBytes+1024) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/remote/actions", strings.NewReader(bigJSON))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusRequestEntityTooLarge, "body_too_large")

	// Also verify streaming body with unknown ContentLength (-1) triggers 413 via MaxBytesReader.
	streamReq := httptest.NewRequest(http.MethodPost, "/api/v1/remote/actions", io.NopCloser(strings.NewReader(bigJSON)))
	streamReq.ContentLength = -1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, streamReq)
	assertErrorJSON(t, rec, http.StatusRequestEntityTooLarge, "body_too_large")

	// >256 KiB WHEP SDP body -> 413 body_too_large.
	bigSDP := strings.Repeat("a", maxWHEPBodyBytes+1024)
	whepReq := httptest.NewRequest(http.MethodPost, "/stream/whep", strings.NewReader(bigSDP))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, whepReq)
	assertErrorJSON(t, rec, http.StatusRequestEntityTooLarge, "body_too_large")
}

func TestScreenshotPathTraversal(t *testing.T) {
	dir := t.TempDir()
	// Create a secret file outside screenshots dir and a valid PNG inside screenshots dir.
	secretPath := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(secretPath, []byte("TOP-SECRET"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	shotsDir := filepath.Join(dir, "screenshots")
	fixedTime := time.Date(2026, 12, 29, 12, 0, 0, 1000000, time.UTC)
	svc := screenshot.NewService(shotsDir, func(context.Context) ([]byte, error) {
		return testPNG, nil
	}, func() time.Time { return fixedTime })

	h := New(Deps{Screenshots: svc})

	// Take a valid screenshot via POST, then list and download it.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/screenshots", strings.NewReader("{}")))
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/screenshots = %d, want 201; body = %s", rec.Code, rec.Body.String())
	}
	var snap screenshot.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal snap: %v", err)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/screenshots/"+snap.Name, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET valid screenshot = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `inline; filename="`+snap.Name+`"` {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if !bytes.Equal(rec.Body.Bytes(), testPNG) {
		t.Fatalf("downloaded PNG bytes mismatch")
	}

	// Traversal attempts must return 400 or 404 and never leak secret content.
	traversalPaths := []string{
		"/api/v1/screenshots/..%2fx",
		"/api/v1/screenshots/..%2fsecret.txt",
		"/api/v1/screenshots/..%2Fsecret.txt",
		"/api/v1/screenshots/..%5csecret.txt",
		"/api/v1/screenshots/../secret.txt",
		"/api/v1/screenshots/%2e%2e%2fsecret.txt",
		"/app/airtv/api/v1/screenshots/..%2fsecret.txt",
	}
	for _, p := range traversalPaths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 400 or 404; body = %s", p, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "TOP-SECRET") {
			t.Fatalf("GET %s leaked secret file!", p)
		}
	}
}

func TestRemoteActionInvalid(t *testing.T) {
	fr := newFakeRemote(true)
	h := New(Deps{
		Remote: func() remote.Controller { return fr },
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/remote/actions", strings.NewReader(`{"action":"factory_reset"}`)))
	assertErrorJSON(t, rec, http.StatusBadRequest, "remote_invalid_action")
	if fr.sendCalls.Load() != 0 {
		t.Fatalf("Send called %d times for unknown action, want 0", fr.sendCalls.Load())
	}
}

func TestRemoteActionBusy(t *testing.T) {
	fr := newFakeRemote(true)
	fr.sendFn = func(context.Context, remote.Command) error {
		return remote.ErrRemoteBusy
	}
	h := New(Deps{
		Remote: func() remote.Controller { return fr },
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/remote/actions", strings.NewReader(`{"action":"power"}`)))
	assertErrorJSON(t, rec, http.StatusConflict, "remote_busy")
}

func TestNoTokenInJSON(t *testing.T) {
	const secretToken = "ha-secret-token-never-leak-987654"
	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "ha-token")
	if err := remote.SaveToken(tokenPath, secretToken); err != nil {
		t.Fatalf("SaveToken: %v", err)
	}

	fakeHA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"message":"API running."}`))
	}))
	defer fakeHA.Close()

	cfg := config.Default()
	cfg.Remote.HAURL = fakeHA.URL
	ctrl, err := remote.NewHAController(remote.HAConfig{
		Enabled:       true,
		BaseURL:       fakeHA.URL,
		Actions:       cfg.Remote.Actions,
		TokenPath:     tokenPath,
		Client:        fakeHA.Client(),
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("NewHAController: %v", err)
	}

	h := New(Deps{
		Status: func(context.Context) StatusResponse {
			return StatusResponse{Version: "0.1.0"}
		},
		GetConfig: func(context.Context) (config.Config, error) { return cfg, nil },
		Remote:    func() remote.Controller { return ctrl },
		UpdateRemoteConfig: func(context.Context, RemoteConfigPatch) error {
			return nil
		},
	})

	requests := []*http.Request{
		httptest.NewRequest(http.MethodGet, "/api/v1/status", nil),
		httptest.NewRequest(http.MethodGet, "/api/v1/config", nil),
		httptest.NewRequest(http.MethodGet, "/api/v1/remote", nil),
		httptest.NewRequest(http.MethodPost, "/api/v1/remote/test", strings.NewReader("{}")),
		httptest.NewRequest(http.MethodPost, "/api/v1/remote/actions", strings.NewReader(`{"action":"left"}`)),
		httptest.NewRequest(http.MethodPut, "/api/v1/remote/config", strings.NewReader(`{"haBaseUrl":"`+fakeHA.URL+`","token":"`+secretToken+`"}`)),
	}

	for _, req := range requests {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s = %d, want 200; body = %s", req.Method, req.URL.Path, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, secretToken) {
			t.Fatalf("%s %s leaked HA token in response: %s", req.Method, req.URL.Path, body)
		}
		if req.URL.Path == "/api/v1/remote" {
			if strings.Contains(body, config.DefaultTVSelectEntity) || strings.Contains(body, "NAVIGATE_LEFT") {
				t.Fatalf("GET /api/v1/remote leaked entity_id or raw option: %s", body)
			}
		}
	}
}

func TestServeUnixLifecycle(t *testing.T) {
	// Keep unix socket path short to stay well within macOS sun_path length limits.
	sockDir, err := os.MkdirTemp("", "airtv-sock-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "a.sock")

	// Create a stale socket beforehand to verify ServeUnix removes it cleanly.
	staleLn, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("create stale socket: %v", err)
	}
	if uln, ok := staleLn.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	_ = staleLn.Close()

	h := New(Deps{
		Status: func(context.Context) StatusResponse {
			return StatusResponse{
				Capture: CaptureStatus{Phase: "streaming"},
				Version: "0.1.0",
			}
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var serveErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		serveErr = ServeUnix(ctx, sockPath, 0, h)
	}()

	// Wait for socket to accept connections.
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}

	var resp *http.Response
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err = client.Get("http://localhost/app/airtv/api/v1/status")
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		cancel()
		wg.Wait()
		t.Fatalf("GET over unix socket failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		wg.Wait()
		t.Fatalf("unix socket GET status = %d, want 200; body = %s", resp.StatusCode, string(body))
	}

	// Verify default socket permissions are 0660 (not hardcoded 0600).
	info, err := os.Stat(sockPath)
	if err != nil {
		cancel()
		wg.Wait()
		t.Fatalf("stat socket: %v", err)
	}
	if gotPerm := info.Mode().Perm(); gotPerm != 0o660 {
		cancel()
		wg.Wait()
		t.Fatalf("socket perm = %04o, want 0660", gotPerm)
	}

	// Cancel context and verify clean shutdown and socket file removal.
	cancel()
	wg.Wait()
	if serveErr != nil {
		t.Fatalf("ServeUnix returned error on graceful cancel: %v", serveErr)
	}
	if _, err := os.Lstat(sockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket file still exists after shutdown: err=%v", err)
	}
}

func TestGatewayPrefixRootRedirectsToTrailingSlash(t *testing.T) {
	webCalled := false
	h := New(Deps{
		BasePrefix: "/app/airtv",
		WebHandler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			webCalled = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok:" + r.URL.Path))
		}),
	})

	// Bare /app/airtv must redirect to /app/airtv/ so relative ./app.css & ./app.js resolve inside /app/airtv/.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/airtv?foo=1", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("GET /app/airtv = %d, want 302", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/app/airtv/?foo=1" {
		t.Fatalf("Location = %q, want /app/airtv/?foo=1", got)
	}
	if webCalled {
		t.Fatalf("WebHandler should not be called on bare /app/airtv redirect")
	}

	// Trailing-slash /app/airtv/ serves WebHandler at "/".
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/airtv/", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok:/" {
		t.Fatalf("GET /app/airtv/ = %d %q, want 200 ok:/", rec.Code, rec.Body.String())
	}

	// Relative asset /app/airtv/app.css serves WebHandler at "/app.css".
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/airtv/app.css", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "ok:/app.css" {
		t.Fatalf("GET /app/airtv/app.css = %d %q, want 200 ok:/app.css", rec.Code, rec.Body.String())
	}
}

func TestOriginValidationAllowsForwardedHost(t *testing.T) {
	h := New(Deps{
		Control: func(context.Context, string) error { return nil },
	})

	// fnOS gateway proxying over unix socket may set Host=localhost while passing X-Forwarded-Host.
	req := httptest.NewRequest(http.MethodPost, "/app/airtv/api/v1/service/start", nil)
	req.Host = "localhost"
	req.Header.Set("X-Forwarded-Host", "192.168.5.10:5666")
	req.Header.Set("Origin", "http://192.168.5.10:5666")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST with matching X-Forwarded-Host = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	// Cross-origin attacker still rejected even when X-Forwarded-Host is set.
	bad := httptest.NewRequest(http.MethodPost, "/app/airtv/api/v1/service/start", nil)
	bad.Host = "localhost"
	bad.Header.Set("X-Forwarded-Host", "192.168.5.10:5666")
	bad.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, bad)
	assertErrorJSON(t, rec, http.StatusForbidden, "forbidden_origin")
}

func TestUpdateRoutes(t *testing.T) {
	upd := update.NewService(update.Options{
		CurrentVersion: "0.1.7",
		CacheDir:       t.TempDir(),
	})
	h := New(Deps{Updater: upd})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/update", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/update = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/update", nil))
	assertErrorJSON(t, rec, http.StatusMethodNotAllowed, "method_not_allowed")

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/update/check", nil))
	assertErrorJSON(t, rec, http.StatusMethodNotAllowed, "method_not_allowed")

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/update/download", nil))
	assertErrorJSON(t, rec, http.StatusNotFound, "update_not_ready")
}

func TestLogsEndpointReturnsEntries(t *testing.T) {
	buf := logging.NewRingBuffer(10)
	buf.Add("info", "capture", "pipeline started")
	buf.Add("error", "ffmpeg", "ffmpeg exited: exit status 224")

	h := New(Deps{LogBuffer: buf})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/logs?tail=50", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/logs = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	var payload struct {
		Entries []logging.Entry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode logs response: %v; body=%s", err, rec.Body.String())
	}
	if len(payload.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(payload.Entries))
	}
	if payload.Entries[1].Level != "error" || payload.Entries[1].Source != "ffmpeg" {
		t.Fatalf("newest entry = %+v, want error/ffmpeg", payload.Entries[1])
	}
}

func TestLogsEndpointHonoursTailParameter(t *testing.T) {
	buf := logging.NewRingBuffer(50)
	for i := 0; i < 20; i++ {
		buf.Add("info", "test", "line")
	}
	h := New(Deps{LogBuffer: buf})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/logs?tail=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var payload struct {
		Entries []logging.Entry `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Entries) != 5 {
		t.Fatalf("entries = %d, want 5 (tail)", len(payload.Entries))
	}
}

func TestLogsEndpointRejectsBadTailAndMethods(t *testing.T) {
	buf := logging.NewRingBuffer(10)
	buf.Add("info", "test", "one")
	h := New(Deps{LogBuffer: buf})

	// An out-of-range or non-numeric tail falls back to the default window, not an error.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/logs?tail=abc", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("tail=abc status = %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/logs", nil))
	assertErrorJSON(t, rec, http.StatusMethodNotAllowed, "method_not_allowed")
}

func TestLogsEndpointWithoutBuffer(t *testing.T) {
	h := New(Deps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/logs", nil))
	assertErrorJSON(t, rec, http.StatusServiceUnavailable, "service_unavailable")
}

func TestClientLogAppendsEntry(t *testing.T) {
	buf := logging.NewRingBuffer(10)
	h := New(Deps{LogBuffer: buf})

	body := strings.NewReader(`{"level":"warn","message":"WebRTC 未出图，回退 HLS"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/logs/client", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /api/v1/logs/client = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}

	entries := buf.Tail(5)
	if len(entries) != 1 {
		t.Fatalf("buffer length = %d, want 1", len(entries))
	}
	if entries[0].Level != "warn" || entries[0].Source != "web" {
		t.Fatalf("entry = %+v, want warn/web", entries[0])
	}
	if !strings.Contains(entries[0].Message, "回退 HLS") {
		t.Fatalf("message = %q, want it to contain the browser text", entries[0].Message)
	}
}

func TestClientLogNormalisesUnknownLevel(t *testing.T) {
	buf := logging.NewRingBuffer(10)
	h := New(Deps{LogBuffer: buf})

	body := strings.NewReader(`{"level":"verbose","message":"hello"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/logs/client", body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if got := buf.Tail(1)[0].Level; got != "info" {
		t.Fatalf("level = %q, want info fallback", got)
	}
}

func TestClientLogRejectsEmptyMessageAndBadJSON(t *testing.T) {
	buf := logging.NewRingBuffer(10)
	h := New(Deps{LogBuffer: buf})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/logs/client", strings.NewReader(`{"level":"info","message":"   "}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusBadRequest, "invalid_input")

	req = httptest.NewRequest(http.MethodPost, "/api/v1/logs/client", strings.NewReader(`{not json`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusBadRequest, "invalid_json")

	if entries := buf.Tail(5); len(entries) != 0 {
		t.Fatalf("rejected requests must not append entries, got %+v", entries)
	}
}

func TestClientLogRejectsCrossOrigin(t *testing.T) {
	buf := logging.NewRingBuffer(10)
	h := New(Deps{LogBuffer: buf})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/logs/client", strings.NewReader(`{"level":"info","message":"x"}`))
	req.Host = "nas.local:8888"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusForbidden, "forbidden_origin")
}

func TestClientLogWorksBehindGatewayPrefix(t *testing.T) {
	buf := logging.NewRingBuffer(10)
	h := New(Deps{BasePrefix: "/app/airtv", LogBuffer: buf})

	req := httptest.NewRequest(http.MethodPost, "/app/airtv/api/v1/logs/client", strings.NewReader(`{"level":"info","message":"prefixed"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204; body=%s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app/airtv/api/v1/logs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("prefixed GET logs = %d, want 200", rec.Code)
	}
}

func TestUpdateApplyEndpointGuards(t *testing.T) {
	// No updater wired at all.
	h := New(Deps{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/update/apply", nil))
	assertErrorJSON(t, rec, http.StatusMethodNotAllowed, "method_not_allowed")

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/update/apply", nil))
	assertErrorJSON(t, rec, http.StatusServiceUnavailable, "service_unavailable")
}

func TestUpdateApplyEndpointReportsUnsupportedInstall(t *testing.T) {
	// An executable path in a missing directory makes self-update unavailable,
	// which is how a package-owned (non-root) installation reports itself.
	svc := update.NewService(update.Options{
		CurrentVersion: "0.1.11",
		CacheDir:       t.TempDir(),
		ExecutablePath: filepath.Join(t.TempDir(), "missing", "airtv"),
	})
	called := false
	h := New(Deps{
		Updater: svc,
		ApplySelfUpdate: func(context.Context) (update.SelfUpdateResult, error) {
			called = true
			return update.SelfUpdateResult{}, nil
		},
	})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/update/apply", nil))
	assertErrorJSON(t, rec, http.StatusConflict, "update_unsupported")
	if called {
		t.Fatal("ApplySelfUpdate must not run when the install cannot self-update")
	}
}

func TestUpdateApplyEndpointRejectsUnknownFields(t *testing.T) {
	svc := update.NewService(update.Options{
		CurrentVersion: "0.1.11",
		CacheDir:       t.TempDir(),
		ExecutablePath: filepath.Join(t.TempDir(), "missing", "airtv"),
	})
	h := New(Deps{
		Updater:         svc,
		ApplySelfUpdate: func(context.Context) (update.SelfUpdateResult, error) { return update.SelfUpdateResult{}, nil },
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/update/apply", strings.NewReader(`{"url":"https://evil.example/x"}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusBadRequest, "invalid_json")
}

func TestUpdateApplyEndpointMapsApplyGuardsToChineseConflict(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		wantCode    string
		wantMessage string
	}{
		{
			name:        "apply already running",
			err:         update.ErrApplyInProgress,
			wantCode:    "update_busy",
			wantMessage: "更新正在进行中，请稍候",
		},
		{
			name:        "no newer release",
			err:         update.ErrNoUpdate,
			wantCode:    "update_no_update",
			wantMessage: "当前已是最新版本，无需更新",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exePath := filepath.Join(t.TempDir(), "airtv")
			if err := os.WriteFile(exePath, []byte("current binary"), 0o755); err != nil {
				t.Fatalf("write current binary: %v", err)
			}
			updater := update.NewService(update.Options{
				CurrentVersion: "0.1.11",
				CacheDir:       t.TempDir(),
				ExecutablePath: exePath,
			})
			h := New(Deps{
				Updater: updater,
				ApplySelfUpdate: func(context.Context) (update.SelfUpdateResult, error) {
					return update.SelfUpdateResult{}, tc.err
				},
			})

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/update/apply", nil))
			assertErrorJSON(t, rec, http.StatusConflict, tc.wantCode)
			var body apiErrorEnvelope
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error body: %v", err)
			}
			if body.Error.Message != tc.wantMessage {
				t.Fatalf("error.message = %q, want %q", body.Error.Message, tc.wantMessage)
			}
		})
	}
}

func TestOriginAllowsSecFetchSiteSameOriginDespiteRewrittenHost(t *testing.T) {
	var calls int
	h := New(Deps{
		Control: func(context.Context, string) error {
			calls++
			return nil
		},
	})

	// LAN access through the fnOS gateway: the browser's Origin is the LAN address,
	// while the gateway may present a different Host / X-Forwarded-Host. The browser
	// still asserts Sec-Fetch-Site: same-origin, which page scripts cannot forge.
	req := httptest.NewRequest(http.MethodPost, "http://192.168.5.100:5666/app/airtv/api/v1/service/stop", strings.NewReader("{}"))
	req.Host = "localhost"
	req.Header.Set("X-Forwarded-Host", "huangjia.pw:8888")
	req.Header.Set("Origin", "http://192.168.5.100:5666")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("same-origin POST via LAN got code=%d calls=%d, want 200/1; body=%s", rec.Code, calls, rec.Body.String())
	}

	// A cross-site page cannot pass this check: browsers send cross-site and scripts
	// are not allowed to set Sec-Fetch-Site.
	for _, site := range []string{"cross-site", "same-site"} {
		req := httptest.NewRequest(http.MethodPost, "http://192.168.5.100:5666/app/airtv/api/v1/service/stop", strings.NewReader("{}"))
		req.Host = "localhost"
		req.Header.Set("X-Forwarded-Host", "huangjia.pw:8888")
		req.Header.Set("Origin", "http://evil.example")
		req.Header.Set("Sec-Fetch-Site", site)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertErrorJSON(t, rec, http.StatusForbidden, "forbidden_origin")
	}
	if calls != 1 {
		t.Fatalf("cross-site requests must not reach Control, calls=%d", calls)
	}
}

func TestOriginMatchesForwardedHostLists(t *testing.T) {
	h := New(Deps{Control: func(context.Context, string) error { return nil }})

	// X-Forwarded-Host may carry a list; either the first or a later entry counts.
	req := httptest.NewRequest(http.MethodPost, "http://localhost/app/airtv/api/v1/service/start", nil)
	req.Host = "localhost"
	req.Header.Set("X-Forwarded-Host", "huangjia.pw:8888, 192.168.5.100:5666")
	req.Header.Set("Origin", "http://192.168.5.100:5666")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list X-Forwarded-Host got code=%d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	// Port supplied separately via X-Forwarded-Port.
	req = httptest.NewRequest(http.MethodPost, "http://localhost/app/airtv/api/v1/service/start", nil)
	req.Host = "localhost"
	req.Header.Set("X-Forwarded-Host", "nas.lan")
	req.Header.Set("X-Forwarded-Port", "5666")
	req.Header.Set("Origin", "http://nas.lan:5666")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("X-Forwarded-Port got code=%d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	// RFC 7239 Forwarded: host=
	req = httptest.NewRequest(http.MethodPost, "http://localhost/app/airtv/api/v1/service/start", nil)
	req.Host = "localhost"
	req.Header.Set("Forwarded", `for=192.168.5.20;host="192.168.5.100:5666";proto=http`)
	req.Header.Set("Origin", "http://192.168.5.100:5666")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Forwarded host got code=%d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

func TestOriginRejectionIsLoggedForDiagnosis(t *testing.T) {
	buf := logging.NewRingBuffer(10)
	h := New(Deps{
		Control:   func(context.Context, string) error { return nil },
		LogBuffer: buf,
	})

	req := httptest.NewRequest(http.MethodPost, "http://192.168.5.100:5666/app/airtv/api/v1/service/stop", strings.NewReader("{}"))
	req.Host = "localhost"
	req.Header.Set("Origin", "http://192.168.5.100:5666")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusForbidden, "forbidden_origin")

	entries := buf.Tail(10)
	if len(entries) == 0 {
		t.Fatal("origin rejection must be recorded in the log buffer")
	}
	msg := entries[len(entries)-1].Message
	for _, want := range []string{"拒绝跨源写请求", "192.168.5.100:5666", "sec-fetch-site"} {
		if !strings.Contains(msg, want) {
			t.Errorf("log entry %q missing %q", msg, want)
		}
	}
}

func TestOriginAcceptsClientHeaderFromOwnPage(t *testing.T) {
	var calls int
	h := New(Deps{
		Control: func(context.Context, string) error {
			calls++
			return nil
		},
	})

	// LAN access via the fnOS gateway: Host/X-Forwarded-Host are rewritten and some
	// proxies strip Sec-Fetch-Site, so the page's own custom header is the signal.
	req := httptest.NewRequest(http.MethodPost, "http://192.168.5.100:5666/app/airtv/api/v1/service/start", strings.NewReader("{}"))
	req.Host = "localhost"
	req.Header.Set("X-Forwarded-Host", "huangjia.pw:8888")
	req.Header.Set("Origin", "http://192.168.5.100:5666")
	req.Header.Set("X-AirTV-Client", "web")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("write with client header got code=%d calls=%d, want 200/1; body=%s", rec.Code, calls, rec.Body.String())
	}

	// Without the header and without a matching host or Sec-Fetch-Site it is still refused.
	req = httptest.NewRequest(http.MethodPost, "http://192.168.5.100:5666/app/airtv/api/v1/service/start", strings.NewReader("{}"))
	req.Host = "localhost"
	req.Header.Set("X-Forwarded-Host", "huangjia.pw:8888")
	req.Header.Set("Origin", "http://192.168.5.100:5666")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertErrorJSON(t, rec, http.StatusForbidden, "forbidden_origin")

	// A cross-site page cannot forge the header (it would need an approved preflight).
	req = httptest.NewRequest(http.MethodPost, "http://192.168.5.100:5666/app/airtv/api/v1/service/start", strings.NewReader("{}"))
	req.Host = "localhost"
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("X-AirTV-Client", "web")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("client header should be accepted regardless of Host rewrite, got %d", rec.Code)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
}

func TestOriginDoesNotApprovePreflight(t *testing.T) {
	h := New(Deps{Control: func(context.Context, string) error { return nil }})

	// A cross-origin preflight must not be approved, otherwise a page could set
	// X-AirTV-Client and defeat the check above.
	req := httptest.NewRequest(http.MethodOptions, "http://192.168.5.100:5666/app/airtv/api/v1/service/start", nil)
	req.Host = "localhost"
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "X-AirTV-Client")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
		t.Fatalf("server must never grant CORS access, got Allow-Origin=%q", acao)
	}
	if acah := rec.Header().Get("Access-Control-Allow-Headers"); acah != "" {
		t.Fatalf("server must not allow the custom header via preflight, got %q", acah)
	}
}
