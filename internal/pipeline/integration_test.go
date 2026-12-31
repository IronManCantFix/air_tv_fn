package pipeline_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/api"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
	"github.com/IronManCantFix/air_tv_fn/internal/pipeline"
	"github.com/IronManCantFix/air_tv_fn/internal/remote"
	"github.com/IronManCantFix/air_tv_fn/internal/screenshot"
	"github.com/IronManCantFix/air_tv_fn/internal/state"
	"github.com/IronManCantFix/air_tv_fn/web"
)

type integrationBackend struct {
	mu      sync.Mutex
	stopped int
}

func (b *integrationBackend) Connect(ctx context.Context, cfg config.Config) (adb.State, error) {
	return adb.StateAuthorized, nil
}

func (b *integrationBackend) ScreenOn(ctx context.Context, cfg config.Config) (bool, error) {
	return true, nil
}

func (b *integrationBackend) StartCapture(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
	return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
}

func (b *integrationBackend) StartStream(
	ctx context.Context,
	cfg config.Config,
	firstChunk []byte,
	raw io.ReadCloser,
	onReady func(),
	onMetrics func(pipeline.StreamMetrics),
	onResolutionChange func(),
) error {
	if onReady != nil {
		onReady()
	}
	if onMetrics != nil {
		onMetrics(pipeline.StreamMetrics{
			ActualWidth:  1920,
			ActualHeight: 1080,
			LastFrameAt:  time.Now(),
		})
	}
	<-ctx.Done()
	return ctx.Err()
}

func (b *integrationBackend) Stop(ctx context.Context) error {
	b.mu.Lock()
	b.stopped++
	b.mu.Unlock()
	return nil
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestIntegrationFullAPIFlow(t *testing.T) {
	const secretHAToken = "ha-integration-secret-token-987654321"

	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "state.json")
	screenshotsDir := filepath.Join(tmpDir, "screenshots")
	tokenPath := filepath.Join(tmpDir, "ha-token")

	// 1. Real state store + real orchestrator with fake pipeline backend.
	store := state.NewStore(statePath)
	initialCfg := config.Default()
	initialCfg.Device.IP = "192.168.5.20"
	initialCfg.Device.ADBPort = 5555

	backend := &integrationBackend{}
	orch := pipeline.NewOrchestrator(backend, store, initialCfg, pipeline.Options{
		WatchdogTimeout:  5 * time.Second,
		StableResetAfter: 5 * time.Second,
	})

	runCtx, cancelRun := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- orch.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancelRun()
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
			t.Fatal("orchestrator Run did not exit cleanly")
		}
	})

	// 2. Real screenshot service with fake PNG capture.
	fakePNG := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("fake-png-image-payload")...)
	shotSvc := screenshot.NewService(
		screenshotsDir,
		func(ctx context.Context) ([]byte, error) {
			cp := make([]byte, len(fakePNG))
			copy(cp, fakePNG)
			return cp, nil
		},
		func() time.Time {
			return time.Date(2026, 12, 29, 10, 20, 30, 456000000, time.UTC)
		},
	)

	// 3. Real HAController (initially unconfigured, hot-reloaded on PUT /api/v1/remote/config).
	var remoteMu sync.RWMutex
	remoteCtrl, err := remote.NewHAController(remote.HAConfig{
		Enabled:       true,
		BaseURL:       "",
		Actions:       initialCfg.Remote.Actions,
		TokenPath:     tokenPath,
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("NewHAController(unconfigured) error: %v", err)
	}

	// 4. Real API handler + real embedded web handler.
	handler := api.New(api.Deps{
		BasePrefix: "/app/airtv",
		Status: func(ctx context.Context) api.StatusResponse {
			st := orch.Snapshot()
			cfg := orch.CurrentConfig()
			return api.StatusResponse{
				Device: api.DeviceStatus{
					IP:    cfg.Device.IP,
					Port:  cfg.Device.ADBPort,
					State: string(st.DeviceState),
				},
				Capture: api.CaptureStatus{
					Phase:        st.Phase,
					Resolution:   cfg.Capture.Resolution,
					FPS:          cfg.Capture.FPS,
					BitrateMbps:  cfg.Capture.BitrateMbps,
					ActualWidth:  st.ActualWidth,
					ActualHeight: st.ActualHeight,
					Attempt:      st.Attempt,
				},
				Stream: api.StreamStatus{
					Ready: st.Phase == pipeline.PhaseStreaming,
					Path:  "airtv",
				},
				LastError: st.LastError,
				Version:   "integration-test",
				WebRTCURL: "./stream/whep",
				HLSURL:    "./stream/hls/index.m3u8",
			}
		},
		GetConfig: func(ctx context.Context) (config.Config, error) {
			return orch.CurrentConfig(), nil
		},
		UpdateConfig: func(ctx context.Context, next config.Config) error {
			return orch.ApplyConfig(ctx, next)
		},
		Control: func(ctx context.Context, action string) error {
			switch action {
			case "start":
				return orch.Request(ctx, state.DesiredRunning)
			case "stop":
				return orch.Request(ctx, state.DesiredStopped)
			case "restart":
				return orch.Restart(ctx)
			default:
				return api.ErrInvalidInput
			}
		},
		Screenshots: shotSvc,
		Remote: func() remote.Controller {
			remoteMu.RLock()
			defer remoteMu.RUnlock()
			return remoteCtrl
		},
		UpdateRemoteConfig: func(ctx context.Context, patch api.RemoteConfigPatch) error {
			if patch.Token != nil {
				if err := remote.SaveToken(tokenPath, *patch.Token); err != nil {
					return err
				}
			}
			cfg := orch.CurrentConfig()
			cfg.Remote.HAURL = patch.HABaseURL
			nextCtrl, err := remote.NewHAController(remote.HAConfig{
				Enabled:       cfg.Remote.Enabled,
				BaseURL:       cfg.Remote.HAURL,
				Actions:       cfg.Remote.Actions,
				TokenPath:     tokenPath,
				AllowLoopback: true,
			})
			if err != nil {
				return err
			}
			if err := orch.ApplyConfig(ctx, cfg); err != nil {
				return err
			}
			remoteMu.Lock()
			remoteCtrl = nextCtrl
			remoteMu.Unlock()
			return nil
		},
		WebHandler: web.Handler(),
	})

	// Track every JSON API response body so we can assert zero token leakage.
	var jsonResponses []string
	doReq := func(method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		var bodyReader io.Reader
		if body != "" {
			bodyReader = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, bodyReader)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
			jsonResponses = append(jsonResponses, rec.Body.String())
		}
		return rec
	}

	// Sanity check embedded web UI serves through both root and gateway prefix.
	webRec := doReq(http.MethodGet, "/app/airtv/", "")
	if webRec.Code != http.StatusOK {
		t.Fatalf("GET /app/airtv/ status = %d, want 200", webRec.Code)
	}
	if csp := webRec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Fatalf("GET /app/airtv/ CSP = %q, want frame-ancestors 'self'", csp)
	}

	// Step 1: Wait for GET /api/v1/status to report streaming with 1920x1080 and ./stream/whep.
	var statusBodyDirect string
	var statusResp api.StatusResponse
	waitUntil(t, 3*time.Second, "GET /api/v1/status streaming 1920x1080", func() bool {
		rec := doReq(http.MethodGet, "/api/v1/status", "")
		if rec.Code != http.StatusOK {
			return false
		}
		var parsed api.StatusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			return false
		}
		if parsed.Capture.Phase == pipeline.PhaseStreaming &&
			parsed.Capture.ActualWidth == 1920 &&
			parsed.Capture.ActualHeight == 1080 &&
			parsed.WebRTCURL == "./stream/whep" &&
			parsed.Stream.Ready {
			statusBodyDirect = rec.Body.String()
			statusResp = parsed
			return true
		}
		return false
	})

	// Step 2: GET /app/airtv/api/v1/status returns exact same 200 payload.
	prefixedRec := doReq(http.MethodGet, "/app/airtv/api/v1/status", "")
	if prefixedRec.Code != http.StatusOK {
		t.Fatalf("GET /app/airtv/api/v1/status status = %d, want 200", prefixedRec.Code)
	}
	if prefixedRec.Body.String() != statusBodyDirect {
		t.Fatalf("prefixed status payload mismatch:\ngot:  %s\nwant: %s", prefixedRec.Body.String(), statusBodyDirect)
	}
	if statusResp.Capture.ActualWidth != 1920 || statusResp.Capture.ActualHeight != 1080 || statusResp.WebRTCURL != "./stream/whep" {
		t.Fatalf("unexpected status response: %+v", statusResp)
	}

	// Step 3: POST /api/v1/service/stop transitions to stopped and persists state.json.
	stopRec := doReq(http.MethodPost, "/api/v1/service/stop", "")
	if stopRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/service/stop status = %d, body=%s", stopRec.Code, stopRec.Body.String())
	}

	waitUntil(t, 2*time.Second, "GET /api/v1/status stopped", func() bool {
		rec := doReq(http.MethodGet, "/api/v1/status", "")
		if rec.Code != http.StatusOK {
			return false
		}
		var parsed api.StatusResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
			return false
		}
		return parsed.Capture.Phase == pipeline.PhaseStopped && !parsed.Stream.Ready
	})

	reloadedDesired, err := state.NewStore(statePath).Load()
	if err != nil {
		t.Fatalf("reload state.Store error: %v", err)
	}
	if reloadedDesired != state.DesiredStopped {
		t.Fatalf("persisted desired state = %q, want %q", reloadedDesired, state.DesiredStopped)
	}

	// Step 4: Screenshots POST -> GET list -> GET file -> reject traversal.
	shotCreateRec := doReq(http.MethodPost, "/api/v1/screenshots", "")
	if shotCreateRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/screenshots status = %d, body=%s", shotCreateRec.Code, shotCreateRec.Body.String())
	}
	var createdSnap screenshot.Snapshot
	if err := json.Unmarshal(shotCreateRec.Body.Bytes(), &createdSnap); err != nil {
		t.Fatalf("decode created screenshot: %v", err)
	}
	if !strings.HasSuffix(createdSnap.Name, ".png") {
		t.Fatalf("unexpected screenshot name %q", createdSnap.Name)
	}

	shotListRec := doReq(http.MethodGet, "/api/v1/screenshots", "")
	if shotListRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/screenshots status = %d, body=%s", shotListRec.Code, shotListRec.Body.String())
	}
	var listResp struct {
		Screenshots []screenshot.Snapshot `json:"screenshots"`
	}
	if err := json.Unmarshal(shotListRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode screenshot list: %v", err)
	}
	if len(listResp.Screenshots) != 1 || listResp.Screenshots[0].Name != createdSnap.Name {
		t.Fatalf("screenshot list = %+v, want [%s]", listResp.Screenshots, createdSnap.Name)
	}

	shotGetRec := doReq(http.MethodGet, "/api/v1/screenshots/"+createdSnap.Name, "")
	if shotGetRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/screenshots/%s status = %d", createdSnap.Name, shotGetRec.Code)
	}
	if ct := shotGetRec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("screenshot Content-Type = %q, want image/png", ct)
	}
	if !bytes.Equal(shotGetRec.Body.Bytes(), fakePNG) {
		t.Fatalf("screenshot payload mismatch: got %d bytes, want %d", shotGetRec.Body.Len(), len(fakePNG))
	}

	for _, badTarget := range []string{
		"/api/v1/screenshots/..%2fstate.json",
		"/api/v1/screenshots/../state.json",
	} {
		travRec := doReq(http.MethodGet, badTarget, "")
		if travRec.Code != http.StatusBadRequest && travRec.Code != http.StatusNotFound {
			t.Fatalf("traversal request %q status = %d, want 400 or 404", badTarget, travRec.Code)
		}
		if strings.Contains(travRec.Body.String(), "desired_state") {
			t.Fatalf("traversal request %q leaked file contents", badTarget)
		}
	}

	// Step 5: Remote unconfigured -> configured against fake httptest HA -> action "left" sends NAVIGATE_LEFT.
	remBeforeRec := doReq(http.MethodGet, "/api/v1/remote", "")
	if remBeforeRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/remote status = %d, body=%s", remBeforeRec.Code, remBeforeRec.Body.String())
	}
	var remBefore struct {
		Configured bool `json:"configured"`
	}
	if err := json.Unmarshal(remBeforeRec.Body.Bytes(), &remBefore); err != nil {
		t.Fatalf("decode remote status: %v", err)
	}
	if remBefore.Configured {
		t.Fatal("expected GET /api/v1/remote configured=false before HA setup")
	}

	var (
		haMu         sync.Mutex
		haPath       string
		haAuthHeader string
		haBody       map[string]any
		haCalls      int
	)
	fakeHA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(rawBody, &decoded)

		haMu.Lock()
		haCalls++
		haPath = r.URL.Path
		haAuthHeader = r.Header.Get("Authorization")
		haBody = decoded
		haMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(fakeHA.Close)

	patchBytes, err := json.Marshal(map[string]any{
		"haBaseUrl": fakeHA.URL,
		"token":     secretHAToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	remCfgRec := doReq(http.MethodPut, "/api/v1/remote/config", string(patchBytes))
	if remCfgRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/remote/config status = %d, body=%s", remCfgRec.Code, remCfgRec.Body.String())
	}

	remAfterRec := doReq(http.MethodGet, "/api/v1/remote", "")
	if remAfterRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/remote after config status = %d", remAfterRec.Code)
	}
	var remAfter struct {
		Configured bool `json:"configured"`
	}
	if err := json.Unmarshal(remAfterRec.Body.Bytes(), &remAfter); err != nil {
		t.Fatalf("decode remote status after config: %v", err)
	}
	if !remAfter.Configured {
		t.Fatal("expected GET /api/v1/remote configured=true after HA setup")
	}

	actRec := doReq(http.MethodPost, "/api/v1/remote/actions", `{"action":"left"}`)
	if actRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/remote/actions status = %d, body=%s", actRec.Code, actRec.Body.String())
	}

	haMu.Lock()
	gotCalls := haCalls
	gotPath := haPath
	gotAuth := haAuthHeader
	gotBody := haBody
	haMu.Unlock()

	if gotCalls != 1 {
		t.Fatalf("fake HA received %d calls, want 1", gotCalls)
	}
	if gotPath != "/api/services/select/select_option" {
		t.Fatalf("fake HA path = %q, want /api/services/select/select_option", gotPath)
	}
	if gotAuth != "Bearer "+secretHAToken {
		t.Fatalf("fake HA Authorization header mismatch")
	}
	if gotBody["entity_id"] != config.DefaultTVSelectEntity {
		t.Fatalf("fake HA entity_id = %v, want %q", gotBody["entity_id"], config.DefaultTVSelectEntity)
	}
	if gotBody["option"] != "NAVIGATE_LEFT" {
		t.Fatalf("fake HA option = %v, want NAVIGATE_LEFT", gotBody["option"])
	}

	// Also fetch GET /api/v1/config to verify config JSON never leaks the token either.
	cfgRec := doReq(http.MethodGet, "/api/v1/config", "")
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/config status = %d, body=%s", cfgRec.Code, cfgRec.Body.String())
	}

	// Step 6: Assert ZERO API JSON responses contain the HA token string.
	if len(jsonResponses) == 0 {
		t.Fatal("no JSON responses recorded")
	}
	for i, respBody := range jsonResponses {
		if strings.Contains(respBody, secretHAToken) {
			t.Fatalf("API JSON response #%d leaked HA token", i)
		}
	}
}

func TestSoakScriptSyntax(t *testing.T) {
	scriptPath := filepath.Join("..", "..", "scripts", "soak-test.sh")

	syntaxCmd := exec.Command("bash", "-n", scriptPath)
	if out, err := syntaxCmd.CombinedOutput(); err != nil {
		t.Fatalf("bash -n %s failed: %v\n%s", scriptPath, err, string(out))
	}

	helpCmd := exec.Command("bash", scriptPath, "--help")
	out, err := helpCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s --help failed: %v\n%s", scriptPath, err, string(out))
	}
	helpText := string(out)
	if !strings.Contains(helpText, "--unix-socket") {
		t.Fatalf("--help output missing --unix-socket:\n%s", helpText)
	}
	if !strings.Contains(helpText, "--duration") {
		t.Fatalf("--help output missing --duration:\n%s", helpText)
	}
}
