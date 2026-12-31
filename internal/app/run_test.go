package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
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
	"github.com/IronManCantFix/air_tv_fn/internal/api"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
	"github.com/IronManCantFix/air_tv_fn/internal/pipeline"
	"github.com/IronManCantFix/air_tv_fn/internal/update"
)

type fakeRuntimeBackend struct {
	mu            sync.RWMutex
	failRes       string
	whepHandler   http.Handler
	hlsHandler    http.Handler
	connectCalls  atomic.Int32
	captureCalls  atomic.Int32
	streamCalls   atomic.Int32
	stopCalls     atomic.Int32
	closeCalls    atomic.Int32
	screenshotPNG []byte
}

func newFakeRuntimeBackend() *fakeRuntimeBackend {
	return &fakeRuntimeBackend{
		screenshotPNG: []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0x00, 0x00, 0x00, 0x0d},
	}
}

func (f *fakeRuntimeBackend) Connect(_ context.Context, _ config.Config) (adb.State, error) {
	f.connectCalls.Add(1)
	return adb.StateAuthorized, nil
}

func (f *fakeRuntimeBackend) ScreenOn(_ context.Context, _ config.Config) (bool, error) {
	return true, nil
}

func (f *fakeRuntimeBackend) StartCapture(_ context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
	f.captureCalls.Add(1)
	f.mu.RLock()
	failRes := f.failRes
	f.mu.RUnlock()
	if failRes != "" && cfg.Capture.Resolution == failRes {
		return nil, nil, errors.New("encoder rejected resolution " + failRes)
	}
	return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
}

func (f *fakeRuntimeBackend) StartStream(
	ctx context.Context,
	cfg config.Config,
	_ []byte,
	raw io.ReadCloser,
	onReady func(),
	onMetrics func(pipeline.StreamMetrics),
	_ func(),
) error {
	f.streamCalls.Add(1)
	defer func() {
		if raw != nil {
			_ = raw.Close()
		}
		f.mu.Lock()
		f.whepHandler = nil
		f.hlsHandler = nil
		f.mu.Unlock()
	}()

	f.mu.Lock()
	f.whepHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	f.hlsHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	f.mu.Unlock()

	if onReady != nil {
		onReady()
	}
	if onMetrics != nil {
		w, h := 1920, 1080
		switch cfg.Capture.Resolution {
		case "720P":
			w, h = 1280, 720
		case "4K":
			w, h = 3840, 2160
		}
		onMetrics(pipeline.StreamMetrics{
			ActualWidth:       w,
			ActualHeight:      h,
			SourceBitrateKbps: 6400,
			AudioActive:       cfg.Capture.AudioEnabled,
			LastFrameAt:       time.Now(),
		})
	}

	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeRuntimeBackend) Stop(_ context.Context) error {
	f.stopCalls.Add(1)
	f.mu.Lock()
	f.whepHandler = nil
	f.hlsHandler = nil
	f.mu.Unlock()
	return nil
}

func (f *fakeRuntimeBackend) WHEPProxy() http.Handler {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.whepHandler
}

func (f *fakeRuntimeBackend) StreamReady() bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.whepHandler != nil
}

func (f *fakeRuntimeBackend) HLSProxy() http.Handler {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.hlsHandler
}

func (f *fakeRuntimeBackend) TestDevice(_ context.Context, _ string, _ int) (adb.State, error) {
	return adb.StateAuthorized, nil
}

func (f *fakeRuntimeBackend) TakeScreenshot(_ context.Context, _ config.Config) ([]byte, error) {
	return f.screenshotPNG, nil
}

func (f *fakeRuntimeBackend) Close(_ context.Context) error {
	f.closeCalls.Add(1)
	return nil
}

func makeShortTestPaths(t *testing.T) Paths {
	t.Helper()
	// Keep paths short so Unix domain socket paths stay well under macOS's 104-byte limit.
	root, err := os.MkdirTemp("", "airtv-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(root)
	})

	p := Paths{
		AppDest:        filepath.Join(root, "a"),
		ConfigDir:      filepath.Join(root, "e"),
		VarDir:         filepath.Join(root, "v"),
		TmpDir:         filepath.Join(root, "t"),
		HomeDir:        filepath.Join(root, "h"),
		ScreenshotsDir: filepath.Join(root, "s", "airtv", "screenshots"),
	}
	for _, dir := range []string{p.AppDest, p.ConfigDir, p.VarDir, p.TmpDir, p.HomeDir, filepath.Dir(p.ScreenshotsDir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll %s: %v", dir, err)
		}
	}
	return p
}

func newUnixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func waitForStreaming(t *testing.T, client *http.Client) api.StatusResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://airtv.local/api/v1/status")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var st api.StatusResponse
				if err := json.Unmarshal(body, &st); err == nil && st.Capture.Phase == pipeline.PhaseStreaming {
					return st
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for AIR_TV status to reach streaming")
	return api.StatusResponse{}
}

func TestRunContextCancel(t *testing.T) {
	paths := makeShortTestPaths(t)
	cfg := config.Default()
	cfg.Device.IP = "192.168.1.50"
	if err := config.Save(paths.ConfigPath(), cfg); err != nil {
		t.Fatalf("Save initial config: %v", err)
	}

	fake := newFakeRuntimeBackend()
	origNewBackend := newBackend
	newBackend = func(_ Paths, _ *slog.Logger) (runtimeBackend, error) {
		return fake, nil
	}
	t.Cleanup(func() { newBackend = origNewBackend })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- Run(ctx, paths, RunOptions{
			Version:    "1.2.3",
			Commit:     "deadbeef",
			BasePrefix: "/app/airtv",
		})
	}()

	client := newUnixHTTPClient(paths.SocketPath())
	st := waitForStreaming(t, client)

	if st.Version != "1.2.3" {
		t.Errorf("status.Version = %q, want 1.2.3", st.Version)
	}
	if st.WebRTCURL != "./stream/whep" {
		t.Errorf("status.WebRTCURL = %q, want ./stream/whep", st.WebRTCURL)
	}
	if st.HLSURL != "./stream/hls/index.m3u8" {
		t.Errorf("status.HLSURL = %q, want ./stream/hls/index.m3u8", st.HLSURL)
	}
	if !st.Stream.Ready || st.Stream.Path != MediaMTXStreamPath {
		t.Errorf("status.Stream = %+v, want ready=true path=%s", st.Stream, MediaMTXStreamPath)
	}
	if st.Capture.ActualWidth != 1920 || st.Capture.ActualHeight != 1080 {
		t.Errorf("actual dimensions = %dx%d, want 1920x1080", st.Capture.ActualWidth, st.Capture.ActualHeight)
	}
	if st.Capture.SourceBitrateKbps != 6400 {
		t.Errorf("sourceBitrateKbps = %d, want 6400", st.Capture.SourceBitrateKbps)
	}
	if st.Capture.IFrameInterval != 2 || st.Capture.BitrateMode != config.BitrateModeDefault {
		t.Errorf("capture quality defaults = iframe:%d mode:%q, want 2/default", st.Capture.IFrameInterval, st.Capture.BitrateMode)
	}
	if st.Stream.Audio {
		t.Errorf("expected stream.audio=false when AudioEnabled=false")
	}

	// Verify fnOS gateway prefix route also serves status cleanly.
	prefixedResp, err := client.Get("http://airtv.local/app/airtv/api/v1/status")
	if err != nil {
		t.Fatalf("GET /app/airtv/api/v1/status: %v", err)
	}
	_ = prefixedResp.Body.Close()
	if prefixedResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /app/airtv/api/v1/status status = %d, want 200", prefixedResp.StatusCode)
	}

	cancel()

	select {
	case err := <-runErrCh:
		if err != nil {
			t.Fatalf("Run() after cancel returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Run() to shut down")
	}

	if fake.stopCalls.Load() < 1 {
		t.Errorf("expected backend.Stop to be called on shutdown, got %d", fake.stopCalls.Load())
	}
	if fake.closeCalls.Load() != 1 {
		t.Errorf("expected backend.Close to be called once, got %d", fake.closeCalls.Load())
	}
	if _, err := os.Stat(paths.SocketPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected socket %s to be removed on shutdown, stat err = %v", paths.SocketPath(), err)
	}
}

func TestRunSerializesApplyUntilRestartPending(t *testing.T) {
	paths := makeShortTestPaths(t)
	cfg := config.Default()
	cfg.Device.IP = "192.168.1.50"
	if err := config.Save(paths.ConfigPath(), cfg); err != nil {
		t.Fatalf("Save initial config: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.BinaryPath()), 0o755); err != nil {
		t.Fatalf("mkdir binary dir: %v", err)
	}
	original := []byte("original-binary")
	if err := os.WriteFile(paths.BinaryPath(), original, 0o755); err != nil {
		t.Fatalf("write current binary: %v", err)
	}
	if err := os.WriteFile(paths.BinaryPath()+".bak", []byte("sentinel-backup"), 0o755); err != nil {
		t.Fatalf("write initial backup: %v", err)
	}

	fake := newFakeRuntimeBackend()
	origNewBackend := newBackend
	newBackend = func(_ Paths, _ *slog.Logger) (runtimeBackend, error) { return fake, nil }
	t.Cleanup(func() { newBackend = origNewBackend })

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	defer release()
	var applyCalls atomic.Int32
	origApply := applyUpdateBinary
	applyUpdateBinary = func(_ context.Context, _ *update.Service) (update.SelfUpdateResult, error) {
		call := applyCalls.Add(1)
		if call == 1 {
			close(firstStarted)
			<-releaseFirst
		}
		current, err := os.ReadFile(paths.BinaryPath())
		if err != nil {
			return update.SelfUpdateResult{}, err
		}
		if err := os.WriteFile(paths.BinaryPath()+".bak", current, 0o755); err != nil {
			return update.SelfUpdateResult{}, err
		}
		replacement := []byte("first-replacement")
		if call > 1 {
			replacement = []byte("unexpected-second-replacement")
		}
		if err := os.WriteFile(paths.BinaryPath(), replacement, 0o755); err != nil {
			return update.SelfUpdateResult{}, err
		}
		return update.SelfUpdateResult{
			Version:    "1.0.1",
			ExePath:    filepath.Join(paths.AppDest, "missing", "airtv"),
			Restarting: true,
		}, nil
	}
	t.Cleanup(func() { applyUpdateBinary = origApply })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runErrCh := make(chan error, 1)
	go func() { runErrCh <- Run(ctx, paths, RunOptions{Version: "1.0.0", BundleID: "BUNDLE_A"}) }()
	client := newUnixHTTPClient(paths.SocketPath())
	waitForStreaming(t, client)

	type applyResponse struct {
		status int
		body   string
		err    error
	}
	postApply := func() applyResponse {
		req, _ := http.NewRequest(http.MethodPost, "http://airtv.local/api/v1/update/apply", nil)
		resp, err := client.Do(req)
		if err != nil {
			return applyResponse{err: err}
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return applyResponse{status: resp.StatusCode, body: string(body)}
	}
	assertBusy := func(resp applyResponse) {
		t.Helper()
		if resp.err != nil {
			t.Errorf("apply request: %v", resp.err)
			return
		}
		if resp.status != http.StatusConflict || !strings.Contains(resp.body, `"code":"update_busy"`) {
			t.Errorf("apply status/body = %d %s, want 409 update_busy", resp.status, resp.body)
		}
	}

	firstDone := make(chan applyResponse, 1)
	go func() { firstDone <- postApply() }()
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first apply did not enter the update operation")
	}
	assertBusy(postApply())
	if got := applyCalls.Load(); got != 1 {
		t.Errorf("apply calls during first operation = %d, want 1", got)
	}
	if got, err := os.ReadFile(paths.BinaryPath()); err != nil || !bytes.Equal(got, original) {
		t.Errorf("binary changed during blocked first apply: %q, %v", got, err)
	}

	release()
	var firstResp applyResponse
	select {
	case firstResp = <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("first apply did not return")
	}
	if firstResp.err != nil || firstResp.status != http.StatusOK {
		t.Fatalf("first apply = %+v, want HTTP 200", firstResp)
	}
	assertBusy(postApply())
	if got := applyCalls.Load(); got != 1 {
		t.Errorf("apply calls after restart became pending = %d, want 1", got)
	}
	backup, err := os.ReadFile(paths.BinaryPath() + ".bak")
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if !bytes.Equal(backup, original) {
		t.Errorf("backup = %q, want original binary %q", backup, original)
	}

	select {
	case <-runErrCh:
		// The fake result deliberately names a missing executable so Run cannot exec the test process.
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not shut down after the fake update")
	}
}

func TestRunRemoteConfigHotReloadDoesNotRestartPipeline(t *testing.T) {
	const secretToken = "ha-super-secret-token-xyz"

	var (
		mu             sync.Mutex
		sawTestCall    bool
		sawOptionValue string
	)
	haSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secretToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/":
			mu.Lock()
			sawTestCall = true
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"message":"API running."}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/services/select/select_option":
			var body struct {
				EntityID string `json:"entity_id"`
				Option   string `json:"option"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sawOptionValue = body.Option
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer haSrv.Close()

	paths := makeShortTestPaths(t)
	cfg := config.Default()
	cfg.Device.IP = "192.168.1.50"
	if err := config.Save(paths.ConfigPath(), cfg); err != nil {
		t.Fatalf("Save initial config: %v", err)
	}

	fake := newFakeRuntimeBackend()
	origNewBackend := newBackend
	newBackend = func(_ Paths, _ *slog.Logger) (runtimeBackend, error) {
		return fake, nil
	}
	t.Cleanup(func() { newBackend = origNewBackend })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- Run(ctx, paths, RunOptions{
			Version:         "1.0.0",
			AllowLoopbackHA: true,
		})
	}()

	client := newUnixHTTPClient(paths.SocketPath())
	waitForStreaming(t, client)

	capturesBefore := fake.captureCalls.Load()
	streamsBefore := fake.streamCalls.Load()

	// Hot-reload HA base URL and write-only token via PUT /api/v1/remote/config.
	patchBody := map[string]any{
		"haBaseUrl": haSrv.URL,
		"token":     secretToken,
	}
	rawPatch, _ := json.Marshal(patchBody)
	req, _ := http.NewRequest(http.MethodPut, "http://airtv.local/api/v1/remote/config", bytes.NewReader(rawPatch))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://airtv.local")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT /api/v1/remote/config: %v", err)
	}
	respBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/remote/config status = %d, body = %s", resp.StatusCode, string(respBytes))
	}
	if strings.Contains(string(respBytes), secretToken) {
		t.Fatalf("remote config response leaked HA token")
	}

	info, err := os.Stat(paths.HATokenPath())
	if err != nil {
		t.Fatalf("stat ha-token: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("ha-token perm = %o, want 0600", info.Mode().Perm())
	}

	// Verify hot-reloaded controller talks to fake HA immediately.
	testReq, _ := http.NewRequest(http.MethodPost, "http://airtv.local/api/v1/remote/test", nil)
	testReq.Header.Set("Origin", "http://airtv.local")
	testResp, err := client.Do(testReq)
	if err != nil {
		t.Fatalf("POST /api/v1/remote/test: %v", err)
	}
	testBody, _ := io.ReadAll(testResp.Body)
	_ = testResp.Body.Close()
	if testResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/remote/test status = %d, body = %s", testResp.StatusCode, string(testBody))
	}

	actReq, _ := http.NewRequest(http.MethodPost, "http://airtv.local/api/v1/remote/actions", strings.NewReader(`{"action":"left"}`))
	actReq.Header.Set("Content-Type", "application/json")
	actReq.Header.Set("Origin", "http://airtv.local")
	actResp, err := client.Do(actReq)
	if err != nil {
		t.Fatalf("POST /api/v1/remote/actions: %v", err)
	}
	actBody, _ := io.ReadAll(actResp.Body)
	_ = actResp.Body.Close()
	if actResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/v1/remote/actions status = %d, body = %s", actResp.StatusCode, string(actBody))
	}

	mu.Lock()
	gotTest := sawTestCall
	gotOption := sawOptionValue
	mu.Unlock()
	if !gotTest {
		t.Errorf("expected fake HA /api/ test endpoint to be called")
	}
	if gotOption != "NAVIGATE_LEFT" {
		t.Errorf("fake HA received option %q, want NAVIGATE_LEFT", gotOption)
	}

	if fake.captureCalls.Load() != capturesBefore || fake.streamCalls.Load() != streamsBefore {
		t.Errorf("remote config hot reload restarted video pipeline: captures %d->%d, streams %d->%d",
			capturesBefore, fake.captureCalls.Load(), streamsBefore, fake.streamCalls.Load())
	}

	// Also verify PUT /api/v1/config changing only remote settings does not restart video pipeline.
	remoteOnlyCfg := cfg
	remoteOnlyCfg.Remote.HAURL = "http://192.168.1.99:8123"
	rawCfg, _ := json.Marshal(remoteOnlyCfg)
	cfgReq, _ := http.NewRequest(http.MethodPut, "http://airtv.local/api/v1/config", bytes.NewReader(rawCfg))
	cfgReq.Header.Set("Content-Type", "application/json")
	cfgReq.Header.Set("Origin", "http://airtv.local")
	cfgResp, err := client.Do(cfgReq)
	if err != nil {
		t.Fatalf("PUT /api/v1/config (remote-only): %v", err)
	}
	cfgRespBody, _ := io.ReadAll(cfgResp.Body)
	_ = cfgResp.Body.Close()
	if cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/config (remote-only) status = %d, body = %s", cfgResp.StatusCode, string(cfgRespBody))
	}
	if fake.captureCalls.Load() != capturesBefore || fake.streamCalls.Load() != streamsBefore {
		t.Errorf("remote-only PUT /api/v1/config restarted video pipeline: captures %d->%d, streams %d->%d",
			capturesBefore, fake.captureCalls.Load(), streamsBefore, fake.streamCalls.Load())
	}

	cancel()
	if err := <-runErrCh; err != nil {
		t.Fatalf("Run() shutdown error: %v", err)
	}
}

func TestRunConfigFailureRollsBackDiskConfig(t *testing.T) {
	paths := makeShortTestPaths(t)
	initialCfg := config.Default()
	initialCfg.Device.IP = "192.168.1.50"
	initialCfg.Capture.Resolution = "1080P"
	initialCfg.Capture.FPS = 30
	initialCfg.Capture.BitrateMbps = 4
	if err := config.Save(paths.ConfigPath(), initialCfg); err != nil {
		t.Fatalf("Save initial config: %v", err)
	}

	fake := newFakeRuntimeBackend()
	fake.failRes = "4K"

	origNewBackend := newBackend
	newBackend = func(_ Paths, _ *slog.Logger) (runtimeBackend, error) {
		return fake, nil
	}
	t.Cleanup(func() { newBackend = origNewBackend })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- Run(ctx, paths, RunOptions{Version: "1.0.0"})
	}()

	client := newUnixHTTPClient(paths.SocketPath())
	st := waitForStreaming(t, client)
	if st.Capture.Resolution != "1080P" {
		t.Fatalf("initial resolution = %q, want 1080P", st.Capture.Resolution)
	}

	// Attempt to switch to unsupported 4K resolution; backend fails and orchestrator rolls back.
	badCfg := initialCfg
	badCfg.Capture.Resolution = "4K"
	rawBody, _ := json.Marshal(badCfg)
	req, _ := http.NewRequest(http.MethodPut, "http://airtv.local/api/v1/config", bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://airtv.local")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT /api/v1/config: %v", err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected PUT /api/v1/config with failing 4K to fail, got 200: %s", string(respBody))
	}

	// Disk config must be rolled back to the previous working 1080P config.
	diskCfg, err := config.Load(paths.ConfigPath())
	if err != nil {
		t.Fatalf("config.Load after rollback: %v", err)
	}
	if diskCfg.Capture.Resolution != "1080P" {
		t.Errorf("disk config resolution = %q, want rolled-back 1080P", diskCfg.Capture.Resolution)
	}

	// Active runtime status must be restored to streaming at 1080P.
	after := waitForStreaming(t, client)
	if after.Capture.Resolution != "1080P" {
		t.Errorf("active status resolution = %q, want 1080P", after.Capture.Resolution)
	}

	cancel()
	if err := <-runErrCh; err != nil {
		t.Fatalf("Run() shutdown error: %v", err)
	}
}
