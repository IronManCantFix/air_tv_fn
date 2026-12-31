package pipeline

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
	"github.com/IronManCantFix/air_tv_fn/internal/state"
)

type fakeBackend struct {
	mu sync.Mutex

	calls         []string
	connectCalls  int
	captureCalls  int
	streamCalls   int
	screenOnCalls int
	stopCalls     int
	lastCfg       config.Config

	connectFn  func(ctx context.Context, cfg config.Config) (adb.State, error)
	screenOnFn func(ctx context.Context, cfg config.Config) (bool, error)
	captureFn  func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error)
	streamFn   func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error
	stopFn     func(ctx context.Context) error
}

func newHealthyBackend() *fakeBackend {
	return &fakeBackend{}
}

func (f *fakeBackend) Connect(ctx context.Context, cfg config.Config) (adb.State, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "connect")
	f.connectCalls++
	f.lastCfg = cfg
	fn := f.connectFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, cfg)
	}
	return adb.StateAuthorized, nil
}

func (f *fakeBackend) ScreenOn(ctx context.Context, cfg config.Config) (bool, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "screen_on")
	f.screenOnCalls++
	fn := f.screenOnFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, cfg)
	}
	return true, nil
}

func (f *fakeBackend) StartCapture(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, "start_capture")
	f.captureCalls++
	f.lastCfg = cfg
	fn := f.captureFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, cfg)
	}
	return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
}

func (f *fakeBackend) StartStream(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
	f.mu.Lock()
	f.calls = append(f.calls, "start_stream")
	f.streamCalls++
	f.lastCfg = cfg
	fn := f.streamFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx, cfg, firstChunk, raw, onReady, onMetrics, onResolutionChange)
	}
	if onReady != nil {
		onReady()
	}
	if onMetrics != nil {
		onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080})
	}
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeBackend) Stop(ctx context.Context) error {
	f.mu.Lock()
	f.calls = append(f.calls, "stop")
	f.stopCalls++
	fn := f.stopFn
	f.mu.Unlock()

	if fn != nil {
		return fn(ctx)
	}
	return nil
}

func (f *fakeBackend) getCounts() (connect, capture, stream, screenOn, stop int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connectCalls, f.captureCalls, f.streamCalls, f.screenOnCalls, f.stopCalls
}

func (f *fakeBackend) getCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *fakeBackend) getLastCfg() config.Config {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastCfg
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func testConfig(ip string) config.Config {
	cfg := config.Default()
	cfg.Device.IP = ip
	return cfg
}

func newTestStore(t *testing.T) *state.Store {
	t.Helper()
	return state.NewStore(filepath.Join(t.TempDir(), "state.json"))
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func startOrchestrator(t *testing.T, o *Orchestrator) (context.Context, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- o.Run(ctx)
	}()
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("orchestrator Run did not exit after context cancellation")
			}
		})
	}
	t.Cleanup(cleanup)
	return ctx, cleanup
}

func TestEngineStartOrder(t *testing.T) {
	b := newHealthyBackend()
	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout:  2 * time.Second,
		StableResetAfter: 2 * time.Second,
	})
	_, cleanup := startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "streaming with metrics", func() bool {
		st := o.Snapshot()
		return st.Phase == PhaseStreaming && st.ActualWidth == 1920 && st.ActualHeight == 1080
	})

	calls := b.getCalls()
	if len(calls) < 3 {
		t.Fatalf("expected at least 3 calls, got %v", calls)
	}
	if calls[0] != "connect" || calls[1] != "start_capture" || calls[2] != "start_stream" {
		t.Fatalf("unexpected call order: %v", calls)
	}

	st := o.Snapshot()
	if st.DeviceState != adb.StateAuthorized {
		t.Fatalf("DeviceState = %q, want %q", st.DeviceState, adb.StateAuthorized)
	}
	if st.Desired != state.DesiredRunning {
		t.Fatalf("Desired = %q, want %q", st.Desired, state.DesiredRunning)
	}
	if st.LastError != "" {
		t.Fatalf("LastError = %q, want empty", st.LastError)
	}

	cleanup()
	if _, _, _, _, stops := b.getCounts(); stops == 0 {
		t.Fatal("expected Backend.Stop to be called on Run shutdown")
	}
}

func TestEngineConcurrentRequestsStartOnce(t *testing.T) {
	b := newHealthyBackend()
	b.captureFn = func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
		// Small delay so concurrent requests arrive while capture is starting.
		time.Sleep(25 * time.Millisecond)
		return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
	}

	store := newTestStore(t)
	if err := store.Set(state.DesiredStopped); err != nil {
		t.Fatal(err)
	}

	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout: 2 * time.Second,
	})
	ctx, _ := startOrchestrator(t, o)

	// Confirm initially stopped.
	waitForCondition(t, 1*time.Second, "initial stopped phase", func() bool {
		return o.Snapshot().Phase == PhaseStopped
	})

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := o.Request(ctx, state.DesiredRunning); err != nil {
				t.Errorf("Request(DesiredRunning) error: %v", err)
			}
		}()
	}
	wg.Wait()

	waitForCondition(t, 2*time.Second, "streaming after 100 concurrent requests", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})

	// Allow any stray goroutine signals to settle.
	time.Sleep(50 * time.Millisecond)

	_, captures, streams, _, _ := b.getCounts()
	if captures != 1 {
		t.Fatalf("StartCapture called %d times, want 1", captures)
	}
	if streams != 1 {
		t.Fatalf("StartStream called %d times, want 1", streams)
	}
	persisted, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if persisted != state.DesiredRunning {
		t.Fatalf("persisted desired = %q, want %q", persisted, state.DesiredRunning)
	}
}

func TestEngineNoAutoRetryAfterStop(t *testing.T) {
	b := newHealthyBackend()
	b.captureFn = func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
		return nil, nil, errors.New("capture failed")
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		BackoffFunc: func(int) time.Duration { return 30 * time.Millisecond },
	})
	ctx, _ := startOrchestrator(t, o)

	// Wait for at least one failure & backoff.
	waitForCondition(t, 1*time.Second, "backoff after failure", func() bool {
		return o.Snapshot().Phase == PhaseBackoff
	})

	if err := o.Request(ctx, state.DesiredStopped); err != nil {
		t.Fatalf("Request(DesiredStopped) failed: %v", err)
	}

	st := o.Snapshot()
	if st.Phase != PhaseStopped {
		t.Fatalf("Phase after stop = %q, want %q", st.Phase, PhaseStopped)
	}
	if st.Desired != state.DesiredStopped {
		t.Fatalf("Desired after stop = %q, want %q", st.Desired, state.DesiredStopped)
	}

	persisted, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if persisted != state.DesiredStopped {
		t.Fatalf("store persisted = %q, want %q", persisted, state.DesiredStopped)
	}

	_, capturesBefore, _, _, _ := b.getCounts()
	time.Sleep(120 * time.Millisecond)
	_, capturesAfter, _, _, _ := b.getCounts()
	if capturesAfter != capturesBefore {
		t.Fatalf("StartCapture retried after stop: before=%d after=%d", capturesBefore, capturesAfter)
	}
}

func TestEngineFailureBackoff(t *testing.T) {
	var (
		mu             sync.Mutex
		attemptTimes   []time.Time
		backoffInputs  []int
		captureErrOnce atomic.Int32
	)

	b := newHealthyBackend()
	b.captureFn = func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
		mu.Lock()
		attemptTimes = append(attemptTimes, time.Now())
		mu.Unlock()
		if captureErrOnce.Add(1) <= 3 {
			return nil, nil, errors.New("scrcpy start failed")
		}
		return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout: 2 * time.Second,
		BackoffFunc: func(attempt int) time.Duration {
			mu.Lock()
			backoffInputs = append(backoffInputs, attempt)
			mu.Unlock()
			// Scale NextBackoff (1s, 2s, 4s...) by 1/25 -> 40ms, 80ms, 160ms.
			return NextBackoff(attempt) / 25
		},
	})
	startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "PhaseBackoff observed", func() bool {
		st := o.Snapshot()
		return st.Phase == PhaseBackoff && st.Attempt >= 1 && strings.Contains(st.LastError, "scrcpy start failed")
	})

	waitForCondition(t, 3*time.Second, "eventual streaming recovery", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})

	mu.Lock()
	defer mu.Unlock()
	if len(backoffInputs) != 3 || backoffInputs[0] != 0 || backoffInputs[1] != 1 || backoffInputs[2] != 2 {
		t.Fatalf("unexpected backoff attempts: %v, want [0 1 2]", backoffInputs)
	}
	if len(attemptTimes) < 4 {
		t.Fatalf("expected 4 capture attempts, got %d", len(attemptTimes))
	}
	d1 := attemptTimes[1].Sub(attemptTimes[0])
	d2 := attemptTimes[2].Sub(attemptTimes[1])
	d3 := attemptTimes[3].Sub(attemptTimes[2])
	if d1 < 30*time.Millisecond || d2 < 65*time.Millisecond || d3 < 130*time.Millisecond {
		t.Fatalf("backoff delays did not grow exponentially: d1=%v d2=%v d3=%v", d1, d2, d3)
	}
}

func TestEngineStable60sResetsAttempt(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	heartbeat := make(chan struct{}, 10)

	var fails atomic.Int32
	b := newHealthyBackend()
	b.captureFn = func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
		if fails.Add(1) == 1 {
			return nil, nil, errors.New("transient adb error")
		}
		return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
	}
	b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
		onReady()
		onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080, LastFrameAt: clk.Now()})
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-heartbeat:
				onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080, LastFrameAt: clk.Now()})
			}
		}
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout:  45 * time.Second,
		StableResetAfter: StableResetAfter, // exact 60s default tested via fake clock
		BackoffFunc:      func(int) time.Duration { return 10 * time.Millisecond },
		Now:              clk.Now,
	})
	startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "streaming with attempt == 1", func() bool {
		st := o.Snapshot()
		return st.Phase == PhaseStreaming && st.Attempt == 1
	})

	// Advance 59s in steps below WatchdogTimeout while frames continue arriving.
	for _, step := range []time.Duration{20 * time.Second, 20 * time.Second, 19 * time.Second} {
		clk.Advance(step)
		heartbeat <- struct{}{}
		time.Sleep(15 * time.Millisecond)
	}
	if st := o.Snapshot(); st.Phase != PhaseStreaming || st.Attempt != 1 {
		t.Fatalf("after 59s status = %+v, want streaming with Attempt=1", st)
	}

	// Advance past 60s: attempt resets to 0.
	clk.Advance(2 * time.Second)
	heartbeat <- struct{}{}
	waitForCondition(t, 1*time.Second, "attempt reset to 0 after 60s stable", func() bool {
		st := o.Snapshot()
		return st.Phase == PhaseStreaming && st.Attempt == 0
	})
}

func TestEngineWatchdogDistinguishesScreenOff(t *testing.T) {
	t.Run("screen_off_polls_without_restart_loop_and_resumes", func(t *testing.T) {
		var screenOn atomic.Bool
		screenOn.Store(false)

		b := newHealthyBackend()
		b.screenOnFn = func(ctx context.Context, cfg config.Config) (bool, error) {
			return screenOn.Load(), nil
		}
		b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
			// Emit one frame at start, then go silent to trigger watchdog.
			onReady()
			onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080})
			<-ctx.Done()
			return ctx.Err()
		}

		store := newTestStore(t)
		o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
			WatchdogTimeout:       40 * time.Millisecond,
			ScreenOffPollInterval: 20 * time.Millisecond,
			BackoffFunc:           func(int) time.Duration { return 20 * time.Millisecond },
		})
		startOrchestrator(t, o)

		waitForCondition(t, 2*time.Second, "transition to screen_off", func() bool {
			return o.Snapshot().Phase == PhaseScreenOff
		})

		// Wait across multiple poll intervals while screen stays off.
		waitForCondition(t, 2*time.Second, "multiple ScreenOn polls while screen off", func() bool {
			_, _, _, polls, _ := b.getCounts()
			return polls >= 3
		})

		_, capturesWhileOff, _, _, _ := b.getCounts()
		if capturesWhileOff != 1 {
			t.Fatalf("StartCapture called %d times while screen off, want 1 (no restart loop)", capturesWhileOff)
		}
		if st := o.Snapshot(); st.Phase != PhaseScreenOff || st.Attempt != 0 {
			t.Fatalf("unexpected status during screen off: %+v", st)
		}

		// Turn screen back on -> pipeline resumes streaming!
		screenOn.Store(true)
		waitForCondition(t, 2*time.Second, "resume streaming when screen wakes", func() bool {
			_, captures, _, _, _ := b.getCounts()
			return o.Snapshot().Phase == PhaseStreaming && captures >= 2
		})
	})

	t.Run("screen_on_stall_triggers_backoff_reconnect", func(t *testing.T) {
		b := newHealthyBackend()
		b.screenOnFn = func(ctx context.Context, cfg config.Config) (bool, error) {
			return true, nil
		}
		b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
			onReady()
			onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080})
			<-ctx.Done()
			return ctx.Err()
		}

		store := newTestStore(t)
		o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
			WatchdogTimeout: 40 * time.Millisecond,
			BackoffFunc:     func(int) time.Duration { return 25 * time.Millisecond },
		})
		startOrchestrator(t, o)

		waitForCondition(t, 2*time.Second, "backoff reconnect when screen is on but stream stalled", func() bool {
			_, captures, _, _, _ := b.getCounts()
			return captures >= 2
		})
	})
}

func TestEngineApplyConfigRollsBackOnFailure(t *testing.T) {
	b := newHealthyBackend()
	b.captureFn = func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
		if cfg.Capture.Resolution == "4K" {
			return nil, nil, errors.New("encoder rejects 4K")
		}
		return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
	}

	store := newTestStore(t)
	initial := testConfig("192.168.1.20")
	initial.Capture.Resolution = "1080P"

	o := NewOrchestrator(b, store, initial, Options{
		WatchdogTimeout: 2 * time.Second,
	})
	ctx, _ := startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "initial 1080P streaming", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})

	badCfg := initial
	badCfg.Capture.Resolution = "4K"
	err := o.ApplyConfig(ctx, badCfg)
	if err == nil {
		t.Fatal("expected ApplyConfig(4K) to fail and roll back, got nil")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "rolled back") {
		t.Fatalf("error %q should explain rollback", err.Error())
	}

	if got := o.CurrentConfig().Capture.Resolution; got != "1080P" {
		t.Fatalf("CurrentConfig resolution = %q, want rolled-back 1080P", got)
	}
	if st := o.Snapshot(); st.Phase != PhaseStreaming {
		t.Fatalf("Phase after rollback = %q, want %q", st.Phase, PhaseStreaming)
	}
	if got := b.getLastCfg().Capture.Resolution; got != "1080P" {
		t.Fatalf("backend last active resolution = %q, want 1080P", got)
	}
}

func TestEngineApplyConfigRemoteOnlyNoRestart(t *testing.T) {
	b := newHealthyBackend()
	store := newTestStore(t)
	initial := testConfig("192.168.1.20")

	o := NewOrchestrator(b, store, initial, Options{
		WatchdogTimeout: 2 * time.Second,
	})
	ctx, _ := startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "streaming before remote config update", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})

	_, capturesBefore, streamsBefore, _, stopsBefore := b.getCounts()

	next := o.CurrentConfig()
	next.Remote.HAURL = "http://192.168.1.50:8123"
	if err := o.ApplyConfig(ctx, next); err != nil {
		t.Fatalf("ApplyConfig(remote-only) failed: %v", err)
	}

	time.Sleep(40 * time.Millisecond)

	if got := o.CurrentConfig().Remote.HAURL; got != "http://192.168.1.50:8123" {
		t.Fatalf("HAURL = %q, want updated URL", got)
	}
	_, capturesAfter, streamsAfter, _, stopsAfter := b.getCounts()
	if capturesAfter != capturesBefore || streamsAfter != streamsBefore || stopsAfter != stopsBefore {
		t.Fatalf("remote-only ApplyConfig restarted pipeline: captures %d->%d streams %d->%d stops %d->%d",
			capturesBefore, capturesAfter, streamsBefore, streamsAfter, stopsBefore, stopsAfter)
	}
	if st := o.Snapshot(); st.Phase != PhaseStreaming {
		t.Fatalf("Phase = %q, want %q", st.Phase, PhaseStreaming)
	}
}

func TestEngineAwaitingAuthorizationState(t *testing.T) {
	var authorized atomic.Bool
	b := newHealthyBackend()
	b.connectFn = func(ctx context.Context, cfg config.Config) (adb.State, error) {
		if !authorized.Load() {
			return adb.StateUnauthorized, nil
		}
		return adb.StateAuthorized, nil
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout: 2 * time.Second,
		BackoffFunc:     func(int) time.Duration { return 30 * time.Millisecond },
	})
	startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "awaiting_authorization phase", func() bool {
		st := o.Snapshot()
		return st.Phase == PhaseAwaitingAuthorization && st.DeviceState == adb.StateUnauthorized
	})

	if _, captures, _, _, _ := b.getCounts(); captures != 0 {
		t.Fatalf("StartCapture should not be called while unauthorized, got %d", captures)
	}
	if st := o.Snapshot(); st.LastError == "" {
		t.Fatal("expected actionable LastError while awaiting authorization")
	}

	// Simulate user accepting prompt on TV.
	authorized.Store(true)
	waitForCondition(t, 2*time.Second, "streaming after TV authorization", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})
}

func TestEngineSnapshotNeverClaimsStreamingWithoutBackend(t *testing.T) {
	connectGate := make(chan struct{})
	captureGate := make(chan struct{})

	b := newHealthyBackend()
	b.connectFn = func(ctx context.Context, cfg config.Config) (adb.State, error) {
		select {
		case <-connectGate:
			return adb.StateAuthorized, nil
		case <-ctx.Done():
			return adb.StateDisconnected, ctx.Err()
		}
	}
	b.captureFn = func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
		select {
		case <-captureGate:
			return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}
	b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
		// Fail immediately before streaming can ever be claimed.
		return errors.New("ffmpeg immediate exit")
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		BackoffFunc: func(int) time.Duration { return 500 * time.Millisecond },
	})

	// Before Run starts, must not be streaming.
	if st := o.Snapshot(); st.Phase == PhaseStreaming {
		t.Fatalf("unexpected streaming before Run: %+v", st)
	}

	startOrchestrator(t, o)

	// While blocked in Connect, must be PhaseConnecting (not streaming).
	waitForCondition(t, 1*time.Second, "connecting phase", func() bool {
		return o.Snapshot().Phase == PhaseConnecting
	})
	close(connectGate)

	// While blocked in StartCapture, must be PhaseStarting (not streaming).
	waitForCondition(t, 1*time.Second, "starting phase", func() bool {
		return o.Snapshot().Phase == PhaseStarting
	})
	close(captureGate)

	// Because StartStream fails immediately, must go directly to PhaseBackoff and never PhaseStreaming.
	waitForCondition(t, 1*time.Second, "backoff after immediate stream exit", func() bool {
		st := o.Snapshot()
		return st.Phase == PhaseBackoff && strings.Contains(st.LastError, "ffmpeg immediate exit")
	})
	if st := o.Snapshot(); st.Phase == PhaseStreaming {
		t.Fatalf("claimed streaming despite failed StartStream: %+v", st)
	}
}

func TestEngineRestartCancelsBackoffAndResumesImmediately(t *testing.T) {
	var failFirst atomic.Bool
	failFirst.Store(true)

	b := newHealthyBackend()
	b.captureFn = func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
		if failFirst.Swap(false) {
			return nil, nil, errors.New("temporary failure")
		}
		return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout: 2 * time.Second,
		BackoffFunc:     func(int) time.Duration { return 10 * time.Second },
	})
	ctx, _ := startOrchestrator(t, o)

	waitForCondition(t, 1*time.Second, "entering long backoff", func() bool {
		return o.Snapshot().Phase == PhaseBackoff
	})

	// Restart must cancel the 10s backoff immediately.
	start := time.Now()
	if err := o.Restart(ctx); err != nil {
		t.Fatalf("Restart failed: %v", err)
	}

	waitForCondition(t, 1*time.Second, "streaming immediately after Restart", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Fatalf("Restart took too long (%v), did not cancel backoff", elapsed)
	}
}

func TestEngineResolutionChangeRestartsCleanly(t *testing.T) {
	resChangeCh := make(chan func(), 1)
	b := newHealthyBackend()
	b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
		onReady()
		onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080})
		select {
		case resChangeCh <- onResolutionChange:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout: 2 * time.Second,
		BackoffFunc:     func(int) time.Duration { return 5 * time.Second },
	})
	startOrchestrator(t, o)

	waitForCondition(t, 1*time.Second, "initial streaming", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})

	trigger := <-resChangeCh
	trigger()

	waitForCondition(t, 1*time.Second, "restarted stream after resolution change", func() bool {
		_, captures, _, _, _ := b.getCounts()
		return o.Snapshot().Phase == PhaseStreaming && captures == 2
	})
	if st := o.Snapshot(); st.Attempt != 0 {
		t.Fatalf("Attempt = %d after resolution change restart, want 0", st.Attempt)
	}
}

func TestEngineUnconfiguredIPDoesNotErrorLoop(t *testing.T) {
	b := newHealthyBackend()
	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig(""), Options{
		BackoffFunc: func(int) time.Duration { return 10 * time.Millisecond },
	})
	ctx, _ := startOrchestrator(t, o)

	waitForCondition(t, 1*time.Second, "unconfigured offline state", func() bool {
		st := o.Snapshot()
		return st.Phase == PhaseOffline && st.LastError == "未配置电视 IP"
	})

	time.Sleep(60 * time.Millisecond)
	connects, captures, _, _, _ := b.getCounts()
	if connects != 0 || captures != 0 {
		t.Fatalf("expected 0 backend calls when IP is empty, got connects=%d captures=%d", connects, captures)
	}

	// Updating IP via ApplyConfig should bring pipeline online cleanly.
	cfg := testConfig("192.168.1.20")
	if err := o.ApplyConfig(ctx, cfg); err != nil {
		t.Fatalf("ApplyConfig with TV IP failed: %v", err)
	}
	if st := o.Snapshot(); st.Phase != PhaseStreaming {
		t.Fatalf("Phase = %q, want %q", st.Phase, PhaseStreaming)
	}
}

func TestEngineConnectRetriesImmediatelyDuringBackoff(t *testing.T) {
	var failFirst atomic.Bool
	failFirst.Store(true)

	b := newHealthyBackend()
	b.captureFn = func(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
		if failFirst.Swap(false) {
			return nil, nil, errors.New("TV still off")
		}
		return io.NopCloser(bytes.NewReader(nil)), []byte{0x00, 0x00, 0x00, 0x01, 0x67}, nil
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout: 2 * time.Second,
		// Long backoff: the user has just switched the TV on and expects the picture
		// back immediately rather than waiting out the delay.
		BackoffFunc: func(int) time.Duration { return 30 * time.Second },
	})
	ctx, _ := startOrchestrator(t, o)

	waitForCondition(t, 1*time.Second, "entering long backoff", func() bool {
		return o.Snapshot().Phase == PhaseBackoff
	})

	start := time.Now()
	if err := o.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	waitForCondition(t, 2*time.Second, "streaming right after Connect", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Connect took %v, did not cut the backoff short", elapsed)
	}
}

func TestEngineConnectDoesNotDisturbHealthyStream(t *testing.T) {
	b := newHealthyBackend()
	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout: 2 * time.Second,
	})
	ctx, _ := startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "streaming", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})
	_, capturesBefore, streamsBefore, _, _ := b.getCounts()

	// Pressing "connect" while already streaming must be a no-op, not a restart.
	if err := o.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)

	_, capturesAfter, streamsAfter, _, _ := b.getCounts()
	if capturesAfter != capturesBefore || streamsAfter != streamsBefore {
		t.Fatalf("Connect restarted a healthy stream: captures %d->%d streams %d->%d",
			capturesBefore, capturesAfter, streamsBefore, streamsAfter)
	}
	if phase := o.Snapshot().Phase; phase != PhaseStreaming {
		t.Fatalf("phase = %q after Connect on a healthy stream, want streaming", phase)
	}
}

func TestEngineConnectResumesAfterScreenOffWait(t *testing.T) {
	b := newHealthyBackend()
	var screenOn atomic.Bool
	screenOn.Store(true)
	b.screenOnFn = func(ctx context.Context, cfg config.Config) (bool, error) {
		return screenOn.Load(), nil
	}

	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout:       150 * time.Millisecond,
		ScreenOffPollInterval: 30 * time.Second,
	})
	ctx, _ := startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "streaming", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})

	// TV goes to sleep: the pipeline parks in screen_off and polls slowly.
	screenOn.Store(false)
	waitForCondition(t, 2*time.Second, "screen_off phase", func() bool {
		return o.Snapshot().Phase == PhaseScreenOff
	})

	// The user wakes the TV and presses "connect": no need to wait for the slow poll.
	screenOn.Store(true)
	start := time.Now()
	if err := o.Connect(ctx); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	waitForCondition(t, 2*time.Second, "streaming after Connect from screen_off", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Connect from screen_off took %v, did not skip the poll interval", elapsed)
	}
}

func TestEngineConnectResumesAfterDisconnect(t *testing.T) {
	b := newHealthyBackend()
	store := newTestStore(t)
	o := NewOrchestrator(b, store, testConfig("192.168.1.20"), Options{
		WatchdogTimeout: 2 * time.Second,
	})
	ctx, _ := startOrchestrator(t, o)

	waitForCondition(t, 2*time.Second, "streaming", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})

	// User presses "断开": desired becomes stopped and retries stop.
	if err := o.Request(ctx, state.DesiredStopped); err != nil {
		t.Fatalf("disconnect failed: %v", err)
	}
	waitForCondition(t, 2*time.Second, "stopped after disconnect", func() bool {
		return o.Snapshot().Phase == PhaseStopped
	})

	// No auto-retry while disconnected, even after several backoff intervals.
	time.Sleep(300 * time.Millisecond)
	if phase := o.Snapshot().Phase; phase != PhaseStopped {
		t.Fatalf("phase = %q while disconnected, want stopped", phase)
	}

	// Pressing "连接电视" resumes from stopped.
	if err := o.Connect(ctx); err != nil {
		t.Fatalf("Connect from stopped failed: %v", err)
	}
	waitForCondition(t, 2*time.Second, "streaming after Connect from stopped", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})
	persisted, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if persisted != state.DesiredRunning {
		t.Fatalf("persisted desired = %q, want running after Connect", persisted)
	}
}

func TestEngineDoesNotClaimStreamingWithoutBackendReady(t *testing.T) {
	streamStarted := make(chan struct{})
	b := newHealthyBackend()
	b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
		// Bytes and metrics alone do not prove MediaMTX accepted the publisher.
		onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080, LastFrameAt: time.Now()})
		close(streamStarted)
		<-ctx.Done()
		return ctx.Err()
	}
	o := NewOrchestrator(b, newTestStore(t), testConfig("192.168.1.20"))
	startOrchestrator(t, o)

	select {
	case <-streamStarted:
	case <-time.After(time.Second):
		t.Fatal("StartStream was not called")
	}
	time.Sleep(50 * time.Millisecond)
	if st := o.Snapshot(); st.Phase != PhaseStarting {
		t.Fatalf("Phase = %q without backend ready, want %q", st.Phase, PhaseStarting)
	}
}

func TestEngineApplyConfigRollsBackStreamPublishTimeout(t *testing.T) {
	b := newHealthyBackend()
	b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
		if cfg.Capture.Resolution == "4K" {
			onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080, LastFrameAt: time.Now()})
			select {
			case <-time.After(75 * time.Millisecond):
				return errors.New("stream publish timeout")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		onReady()
		onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080, LastFrameAt: time.Now()})
		<-ctx.Done()
		return ctx.Err()
	}

	initial := testConfig("192.168.1.20")
	initial.Capture.Resolution = "1080P"
	o := NewOrchestrator(b, newTestStore(t), initial, Options{
		BackoffFunc: func(int) time.Duration { return time.Second },
	})
	ctx, _ := startOrchestrator(t, o)
	waitForCondition(t, 2*time.Second, "initial streaming", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})

	bad := initial
	bad.Capture.Resolution = "4K"
	err := o.ApplyConfig(ctx, bad)
	if err == nil || !strings.Contains(err.Error(), "stream publish timeout") {
		t.Fatalf("ApplyConfig error = %v, want propagated stream publish timeout", err)
	}
	if got := o.CurrentConfig().Capture.Resolution; got != "1080P" {
		t.Fatalf("resolution after failed publish = %q, want rolled-back 1080P", got)
	}
	waitForCondition(t, 2*time.Second, "rollback stream ready", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})
}

func TestEngineMetricsThenDelayedReadyStartsStreaming(t *testing.T) {
	ready := make(chan func(), 1)
	b := newHealthyBackend()
	b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
		onMetrics(StreamMetrics{ActualWidth: 1920, ActualHeight: 1080, LastFrameAt: time.Now()})
		ready <- onReady
		<-ctx.Done()
		return ctx.Err()
	}
	o := NewOrchestrator(b, newTestStore(t), testConfig("192.168.1.20"))
	startOrchestrator(t, o)

	var markReady func()
	select {
	case markReady = <-ready:
	case <-time.After(time.Second):
		t.Fatal("StartStream was not called")
	}
	time.Sleep(30 * time.Millisecond)
	if st := o.Snapshot(); st.Phase != PhaseStarting {
		t.Fatalf("Phase before delayed ready = %q, want starting", st.Phase)
	}
	markReady()
	waitForCondition(t, time.Second, "streaming after delayed ready", func() bool {
		st := o.Snapshot()
		return st.Phase == PhaseStreaming && st.ActualWidth == 1920 && st.ActualHeight == 1080
	})
}

func TestEngineReadyWithoutMetricsStartsStreaming(t *testing.T) {
	b := newHealthyBackend()
	b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
		onReady()
		<-ctx.Done()
		return ctx.Err()
	}
	o := NewOrchestrator(b, newTestStore(t), testConfig("192.168.1.20"))
	startOrchestrator(t, o)

	waitForCondition(t, time.Second, "streaming without metrics", func() bool {
		return o.Snapshot().Phase == PhaseStreaming
	})
	if st := o.Snapshot(); st.ActualWidth != 0 || st.ActualHeight != 0 {
		t.Fatalf("ready-only stream invented dimensions: %+v", st)
	}
}

func TestEngineReadyAfterCancelDoesNotEnterStreaming(t *testing.T) {
	// Repeat the simultaneous ready/error/cancel selection to cover every scheduler
	// interleaving; the explicit post-ready context check must make all of them safe.
	previousProcs := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previousProcs)
	for i := 0; i < 32; i++ {
		b := newHealthyBackend()
		streamStarted := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		b.streamFn = func(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onReady func(), onMetrics func(StreamMetrics), onResolutionChange func()) error {
			onReady()
			cancel()
			close(streamStarted)
			return ctx.Err()
		}
		o := NewOrchestrator(b, nil, testConfig("192.168.1.20"))
		type attemptResult struct {
			stream *activeStream
			err    error
		}
		done := make(chan attemptResult, 1)
		go func() {
			stream, _, err := o.startAttempt(ctx, o.CurrentConfig(), true)
			done <- attemptResult{stream: stream, err: err}
		}()
		select {
		case <-streamStarted:
		case <-time.After(time.Second):
			cancel()
			t.Fatal("StartStream was not called")
		}
		result := <-done
		if result.stream != nil {
			o.teardownActiveStream(result.stream)
			t.Fatalf("iteration %d returned an active stream after cancellation", i)
		}
		if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("iteration %d error = %v, want context.Canceled", i, result.err)
		}
	}
}
