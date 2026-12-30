package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
	"github.com/IronManCantFix/air_tv_fn/internal/state"
)

// Pipeline lifecycle phases reported in Status.Phase.
const (
	PhaseStopped               = "stopped"
	PhaseConnecting            = "connecting"
	PhaseAwaitingAuthorization = "awaiting_authorization"
	PhaseStarting              = "starting"
	PhaseStreaming             = "streaming"
	PhaseScreenOff             = "screen_off"
	PhaseBackoff               = "backoff"
	PhaseOffline               = "offline"
	PhaseError                 = "error"
)

const (
	defaultWatchdogTimeout       = 45 * time.Second
	defaultScreenOffPollInterval = 10 * time.Second
	defaultStopTimeout           = 5 * time.Second
	defaultScreenOnTimeout       = 5 * time.Second
	defaultStartupGrace          = 15 * time.Millisecond
)

// StreamMetrics carries live stream health, bitrate, audio, and resolution telemetry.
type StreamMetrics struct {
	ActualWidth       int
	ActualHeight      int
	SourceBitrateKbps int
	AudioActive       bool
	LastFrameAt       time.Time
}

// Backend abstracts the underlying ADB, scrcpy, FFmpeg, and MediaMTX operations
// controlled by the pipeline orchestrator.
type Backend interface {
	Connect(ctx context.Context, cfg config.Config) (adb.State, error)
	ScreenOn(ctx context.Context, cfg config.Config) (bool, error)
	StartCapture(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error)
	StartStream(ctx context.Context, cfg config.Config, firstChunk []byte, raw io.ReadCloser, onMetrics func(StreamMetrics), onResolutionChange func()) error
	Stop(ctx context.Context) error
}

// Status is a point-in-time snapshot of the orchestrator state.
type Status struct {
	Phase             string
	Desired           state.DesiredState
	DeviceState       adb.State
	Attempt           int
	ActualWidth       int
	ActualHeight      int
	SourceBitrateKbps int
	AudioActive       bool
	LastError         string
	UpdatedAt         time.Time
}

// Options tunes orchestrator timings and clock dependencies.
type Options struct {
	WatchdogTimeout       time.Duration
	ScreenOffPollInterval time.Duration
	StableResetAfter      time.Duration
	BackoffFunc           func(int) time.Duration
	Now                   func() time.Time
}

type applyConfigCmd struct {
	nextCfg config.Config
	resCh   chan error
}

type activeStream struct {
	id          uint64
	cfg         config.Config
	startedAt   time.Time
	cancel      context.CancelFunc
	errCh       <-chan error
	resChangeCh <-chan struct{}
	lastFrameMu *sync.Mutex
	lastFrameAt *time.Time
	stopped     *atomic.Bool
}

func (s *activeStream) getLastFrameAt() time.Time {
	s.lastFrameMu.Lock()
	defer s.lastFrameMu.Unlock()
	return *s.lastFrameAt
}

// Orchestrator runs a single serialized reconcile state machine that guarantees
// at most one active capture pipeline at any time.
type Orchestrator struct {
	backend     Backend
	store       *state.Store
	opts        Options
	customClock bool

	// reqMu serializes Request/Restart mutations and desired-state persistence.
	reqMu sync.Mutex
	// applyMu serializes concurrent ApplyConfig calls that affect capture.
	applyMu sync.Mutex

	// mu protects cfg, desired, status, attempt, working config, and attempt IDs.
	mu               sync.RWMutex
	cfg              config.Config
	hasWorkingCfg    bool
	lastWorkingCfg   config.Config
	desired          state.DesiredState
	persistedDesired bool
	restartPending   bool
	status           Status
	attempt          int
	activeAttemptID  uint64
	nextAttemptSeq   uint64

	// cancelMu guards the currently active attempt/wait cancel handle so
	// Stop, Restart, and ApplyConfig never cross-cancel a newer attempt.
	cancelMu      sync.Mutex
	attemptCancel context.CancelFunc

	// Lifecycle & request-acknowledgement synchronization.
	runMu        sync.Mutex
	running      bool
	runDone      chan struct{}
	reqSeq       uint64
	processedSeq uint64
	seqCh        chan struct{}

	// Serialized reconcile control channels.
	wakeupCh chan struct{}
	cmdCh    chan applyConfigCmd
}

// NewOrchestrator creates an Orchestrator with sensible production defaults
// that can be overridden via opts for deterministic testing.
func NewOrchestrator(b Backend, s *state.Store, initialCfg config.Config, opts ...Options) *Orchestrator {
	resolved := Options{
		WatchdogTimeout:       defaultWatchdogTimeout,
		ScreenOffPollInterval: defaultScreenOffPollInterval,
		StableResetAfter:      StableResetAfter,
		BackoffFunc:           NextBackoff,
		Now:                   time.Now,
	}
	customClock := false
	if len(opts) > 0 {
		o := opts[0]
		if o.WatchdogTimeout > 0 {
			resolved.WatchdogTimeout = o.WatchdogTimeout
		}
		if o.ScreenOffPollInterval > 0 {
			resolved.ScreenOffPollInterval = o.ScreenOffPollInterval
		}
		if o.StableResetAfter > 0 {
			resolved.StableResetAfter = o.StableResetAfter
		}
		if o.BackoffFunc != nil {
			resolved.BackoffFunc = o.BackoffFunc
		}
		if o.Now != nil {
			resolved.Now = o.Now
			customClock = true
		}
	}

	now := resolved.Now()
	return &Orchestrator{
		backend:     b,
		store:       s,
		opts:        resolved,
		customClock: customClock,
		cfg:         initialCfg,
		desired:     state.DesiredStopped,
		status: Status{
			Phase:       PhaseStopped,
			Desired:     state.DesiredStopped,
			DeviceState: adb.StateDisconnected,
			UpdatedAt:   now,
		},
		seqCh:    make(chan struct{}),
		wakeupCh: make(chan struct{}, 1),
		cmdCh:    make(chan applyConfigCmd, 1),
	}
}

func (o *Orchestrator) now() time.Time {
	return o.opts.Now()
}

// CurrentConfig returns the active configuration snapshot.
func (o *Orchestrator) CurrentConfig() config.Config {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.cfg
}

// Snapshot returns a point-in-time copy of the orchestrator status.
func (o *Orchestrator) Snapshot() Status {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.status
}

// Connect asks for an immediate reconnection attempt, used by the UI's "连接电视"
// button. Unlike Request(DesiredRunning), which is idempotent so that duplicate
// requests never disturb a healthy stream, Connect is an explicit retry:
//   - while streaming or starting, it is a no-op (the stream is already being built);
//   - during backoff or a screen-off wait it cancels the remaining delay and retries now.
//
// That matters because the backoff can be up to 30s, and the user has usually just
// switched the TV on with the remote and expects the picture to come back at once.
func (o *Orchestrator) Connect(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	o.mu.RLock()
	phase := o.status.Phase
	o.mu.RUnlock()

	switch phase {
	case PhaseStreaming, PhaseStarting, PhaseConnecting, PhaseAwaitingAuthorization:
		// Already on it, or waiting for the user to accept the TV prompt: a retry here
		// would only interrupt a healthy pipeline or reset the pending authorization.
		return nil
	}

	if err := o.Request(ctx, state.DesiredRunning); err != nil {
		return err
	}

	// Force the pending wait (backoff or screen-off polling) to end immediately.
	o.mu.Lock()
	o.restartPending = true
	o.attempt = 0
	o.status.Attempt = 0
	o.mu.Unlock()
	o.cancelActiveAttempt()
	o.signalWakeup()
	return nil
}

func (o *Orchestrator) signalWakeup() {
	select {
	case o.wakeupCh <- struct{}{}:
	default:
	}
}

func (o *Orchestrator) setAttemptCancel(fn context.CancelFunc, abortIfCmdPending bool) {
	o.cancelMu.Lock()
	o.attemptCancel = fn
	shouldAbort := abortIfCmdPending && fn != nil && len(o.cmdCh) > 0
	o.cancelMu.Unlock()
	if shouldAbort {
		fn()
	}
}

func (o *Orchestrator) cancelActiveAttempt() {
	o.cancelMu.Lock()
	fn := o.attemptCancel
	o.cancelMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (o *Orchestrator) getDesired() state.DesiredState {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.desired
}

func (o *Orchestrator) currentReqSeq() uint64 {
	o.runMu.Lock()
	defer o.runMu.Unlock()
	return o.reqSeq
}

func (o *Orchestrator) advanceProcessedSeq(seq uint64) {
	o.runMu.Lock()
	if seq > o.processedSeq {
		o.processedSeq = seq
		close(o.seqCh)
		o.seqCh = make(chan struct{})
	}
	o.runMu.Unlock()
}

func (o *Orchestrator) waitForSeq(ctx context.Context, target uint64, runDone <-chan struct{}) error {
	for {
		o.runMu.Lock()
		if o.processedSeq >= target || !o.running {
			o.runMu.Unlock()
			return nil
		}
		ch := o.seqCh
		o.runMu.Unlock()

		select {
		case <-ch:
		case <-runDone:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (o *Orchestrator) consumeRestart() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.restartPending {
		return false
	}
	o.restartPending = false
	o.attempt = 0
	o.status.Attempt = 0
	return true
}

func (o *Orchestrator) hasRestartPending() bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.restartPending
}

// Request persists the user's desired pipeline state and notifies the reconcile
// loop. Concurrent requests are serialized and deduplicated so at most one
// pipeline starts and the final state matches the latest request.
func (o *Orchestrator) Request(ctx context.Context, desired state.DesiredState) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if desired != state.DesiredRunning && desired != state.DesiredStopped {
		return fmt.Errorf("pipeline: invalid desired state %q", desired)
	}

	o.reqMu.Lock()
	needPersist := true
	o.mu.RLock()
	if o.persistedDesired && o.desired == desired {
		needPersist = false
	}
	o.mu.RUnlock()

	if needPersist && o.store != nil {
		if err := o.store.Set(desired); err != nil {
			o.reqMu.Unlock()
			return err
		}
	}

	o.mu.Lock()
	o.desired = desired
	o.persistedDesired = true
	o.status.Desired = desired
	o.status.UpdatedAt = o.now()
	if desired == state.DesiredStopped {
		o.restartPending = false
	}
	o.mu.Unlock()

	o.runMu.Lock()
	o.reqSeq++
	targetSeq := o.reqSeq
	running := o.running
	runDone := o.runDone
	o.runMu.Unlock()

	if desired == state.DesiredStopped {
		o.cancelActiveAttempt()
		if !running {
			o.setPhaseStopped()
		}
	}

	o.signalWakeup()
	o.reqMu.Unlock()

	// For stop requests while Run is active, wait until the reconcile loop has
	// observed the request (and stopped any active pipeline unless superseded).
	if desired == state.DesiredStopped && running {
		return o.waitForSeq(ctx, targetSeq, runDone)
	}
	return nil
}

// Restart sets desired state to running, immediately cancels any active
// pipeline or backoff wait, and triggers a fresh start with reset backoff.
func (o *Orchestrator) Restart(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	o.reqMu.Lock()
	if o.store != nil {
		if err := o.store.Set(state.DesiredRunning); err != nil {
			o.reqMu.Unlock()
			return err
		}
	}

	o.mu.Lock()
	o.desired = state.DesiredRunning
	o.persistedDesired = true
	o.restartPending = true
	o.attempt = 0
	o.status.Desired = state.DesiredRunning
	o.status.Attempt = 0
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()

	o.cancelActiveAttempt()
	o.signalWakeup()
	o.reqMu.Unlock()
	return nil
}

// ApplyConfig applies nextCfg to the orchestrator. Changes that do not affect
// device/capture settings take effect immediately without restarting the stream.
// Changes that affect capture trigger a controlled restart when desired is
// running, rolling back to the previous working config if the new config fails.
func (o *Orchestrator) ApplyConfig(ctx context.Context, nextCfg config.Config) error {
	if ctx == nil {
		ctx = context.Background()
	}

	o.mu.Lock()
	if !config.AffectsCapture(o.cfg, nextCfg) {
		o.cfg = nextCfg
		// Keep lastWorkingCfg's non-capture fields aligned if present.
		if o.hasWorkingCfg && !config.AffectsCapture(o.lastWorkingCfg, nextCfg) {
			o.lastWorkingCfg = nextCfg
		}
		o.mu.Unlock()
		return nil
	}
	o.mu.Unlock()

	o.applyMu.Lock()
	defer o.applyMu.Unlock()

	// Re-check under applyMu in case a preceding ApplyConfig changed o.cfg.
	o.mu.Lock()
	if !config.AffectsCapture(o.cfg, nextCfg) {
		o.cfg = nextCfg
		if o.hasWorkingCfg && !config.AffectsCapture(o.lastWorkingCfg, nextCfg) {
			o.lastWorkingCfg = nextCfg
		}
		o.mu.Unlock()
		return nil
	}
	o.mu.Unlock()

	o.runMu.Lock()
	running := o.running
	runDone := o.runDone
	o.runMu.Unlock()

	if !running {
		o.mu.Lock()
		o.cfg = nextCfg
		o.mu.Unlock()
		return nil
	}

	cmd := applyConfigCmd{
		nextCfg: nextCfg,
		resCh:   make(chan error, 1),
	}

	// Capture the current attempt's cancel handle before enqueuing cmd so we
	// wake any active attempt/wait without risking cancelling the new attempt
	// started by handleApplyConfig.
	o.cancelMu.Lock()
	oldCancel := o.attemptCancel
	enqueued := false
	select {
	case o.cmdCh <- cmd:
		enqueued = true
	default:
	}
	o.cancelMu.Unlock()

	if !enqueued {
		select {
		case o.cmdCh <- cmd:
		case <-runDone:
			o.mu.Lock()
			o.cfg = nextCfg
			o.mu.Unlock()
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if oldCancel != nil {
		oldCancel()
	}

	select {
	case err := <-cmd.resCh:
		return err
	case <-runDone:
		return context.Canceled
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run loads the persisted desired state and executes the single serialized
// reconcile loop until ctx is cancelled, stopping the active backend cleanly.
func (o *Orchestrator) Run(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	// Load initial desired state if Request/Restart has not already set one.
	o.reqMu.Lock()
	o.mu.RLock()
	alreadySet := o.persistedDesired
	o.mu.RUnlock()

	if !alreadySet {
		desired := state.DesiredRunning
		var loadErr error
		if o.store != nil {
			loaded, err := o.store.Load()
			if err != nil {
				loadErr = err
			} else {
				desired = loaded
			}
		}
		o.mu.Lock()
		o.desired = desired
		o.status.Desired = desired
		if loadErr != nil {
			o.status.LastError = loadErr.Error()
		}
		o.status.UpdatedAt = o.now()
		o.mu.Unlock()
	}

	o.runMu.Lock()
	o.running = true
	o.runDone = make(chan struct{})
	runDone := o.runDone
	o.runMu.Unlock()
	o.reqMu.Unlock()

	defer func() {
		o.cancelActiveAttempt()
		o.stopBackendSafe()
		// Preserve persisted Desired state across process shutdown.
		o.setPhaseOnShutdown()

		o.runMu.Lock()
		o.running = false
		close(runDone)
		close(o.seqCh)
		o.seqCh = make(chan struct{})
		o.runMu.Unlock()
	}()

	var currentStream *activeStream

	for {
		if ctx.Err() != nil {
			if currentStream != nil {
				o.teardownActiveStream(currentStream)
				currentStream = nil
			}
			return ctx.Err()
		}

		// If a stream is currently active, monitor it until it exits or is
		// superseded by Stop, Restart, ApplyConfig, resolution change, or watchdog.
		if currentStream != nil {
			currentStream = o.monitorStream(ctx, currentStream)
			continue
		}

		// Prioritize pending ApplyConfig commands before starting a new attempt.
		select {
		case cmd := <-o.cmdCh:
			currentStream = o.handleApplyConfig(ctx, cmd)
			continue
		default:
		}

		seq := o.currentReqSeq()
		desired := o.getDesired()

		if desired == state.DesiredStopped {
			o.setPhaseStopped()
			o.advanceProcessedSeq(seq)

			select {
			case <-ctx.Done():
				return ctx.Err()
			case cmd := <-o.cmdCh:
				currentStream = o.handleApplyConfig(ctx, cmd)
			case <-o.wakeupCh:
			}
			continue
		}

		// desired == DesiredRunning
		o.consumeRestart()
		o.advanceProcessedSeq(seq)

		cfg := o.CurrentConfig()
		if cfg.Device.IP == "" {
			o.setUnconfigured()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case cmd := <-o.cmdCh:
				currentStream = o.handleApplyConfig(ctx, cmd)
			case <-o.wakeupCh:
			}
			continue
		}

		stream, failPhase, failErr := o.startAttempt(ctx, cfg, true)
		if failErr == nil && stream != nil {
			currentStream = stream
			continue
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		// Check if interrupted by ApplyConfig, DesiredStopped, or Restart.
		select {
		case cmd := <-o.cmdCh:
			currentStream = o.handleApplyConfig(ctx, cmd)
			continue
		default:
		}

		if o.getDesired() == state.DesiredStopped {
			o.setPhaseStopped()
			o.advanceProcessedSeq(o.currentReqSeq())
			continue
		}
		if o.consumeRestart() {
			continue
		}

		// Record failure and wait backoff before next reconnect attempt.
		delay := o.recordFailureAndBackoff(failPhase, failErr)
		if cmd := o.waitInterruptible(ctx, delay); cmd != nil {
			currentStream = o.handleApplyConfig(ctx, *cmd)
		}
	}
}

func (o *Orchestrator) handleApplyConfig(ctx context.Context, cmd applyConfigCmd) *activeStream {
	for {
		prevCfg := o.CurrentConfig()
		if !config.AffectsCapture(prevCfg, cmd.nextCfg) {
			o.mu.Lock()
			o.cfg = cmd.nextCfg
			if o.hasWorkingCfg && !config.AffectsCapture(o.lastWorkingCfg, cmd.nextCfg) {
				o.lastWorkingCfg = cmd.nextCfg
			}
			o.mu.Unlock()
			cmd.resCh <- nil
			return nil
		}

		if o.getDesired() == state.DesiredStopped {
			o.mu.Lock()
			o.cfg = cmd.nextCfg
			o.mu.Unlock()
			cmd.resCh <- nil
			return nil
		}

		// Clearing TV IP stops capture cleanly without rolling back.
		if cmd.nextCfg.Device.IP == "" {
			o.mu.Lock()
			o.cfg = cmd.nextCfg
			o.hasWorkingCfg = false
			o.lastWorkingCfg = config.Config{}
			o.attempt = 0
			o.mu.Unlock()
			o.setUnconfigured()
			cmd.resCh <- nil
			return nil
		}

		o.mu.Lock()
		hasRollback := o.hasWorkingCfg
		rollbackCfg := o.lastWorkingCfg
		if hasRollback && !config.AffectsCapture(rollbackCfg, prevCfg) {
			rollbackCfg = prevCfg
		}
		o.cfg = cmd.nextCfg
		o.attempt = 0
		o.status.Attempt = 0
		o.mu.Unlock()

		stream, failPhase, applyErr := o.startAttempt(ctx, cmd.nextCfg, false)
		if applyErr == nil && stream != nil {
			cmd.resCh <- nil
			return stream
		}

		if ctx.Err() != nil {
			cmd.resCh <- ctx.Err()
			return nil
		}

		if hasRollback {
			o.mu.Lock()
			o.cfg = rollbackCfg
			o.attempt = 0
			o.status.Attempt = 0
			o.mu.Unlock()

			restored, restorePhase, restoreErr := o.startAttempt(ctx, rollbackCfg, false)
			if restoreErr == nil && restored != nil {
				cmd.resCh <- fmt.Errorf("apply config failed (%w); rolled back to previous working config", applyErr)
				return restored
			}
			delay := o.recordFailureAndBackoff(restorePhase, restoreErr)
			cmd.resCh <- fmt.Errorf("apply config failed (%w); rollback to previous config also failed (%v)", applyErr, restoreErr)
			nextCmd := o.waitInterruptible(ctx, delay)
			if nextCmd == nil {
				return nil
			}
			cmd = *nextCmd
			continue
		}

		delay := o.recordFailureAndBackoff(failPhase, applyErr)
		cmd.resCh <- fmt.Errorf("apply config failed: %w", applyErr)
		nextCmd := o.waitInterruptible(ctx, delay)
		if nextCmd == nil {
			return nil
		}
		cmd = *nextCmd
	}
}

func (o *Orchestrator) startAttempt(ctx context.Context, cfg config.Config, abortIfCmdPending bool) (*activeStream, string, error) {
	attemptCtx, attemptCancel := context.WithCancel(ctx)
	o.setAttemptCancel(attemptCancel, abortIfCmdPending)
	if attemptCtx.Err() != nil {
		o.setAttemptCancel(nil, false)
		return nil, "", attemptCtx.Err()
	}

	o.mu.Lock()
	o.nextAttemptSeq++
	attemptID := o.nextAttemptSeq
	o.activeAttemptID = attemptID
	o.status.Phase = PhaseConnecting
	o.status.DeviceState = adb.StateConnecting
	o.status.ActualWidth = 0
	o.status.ActualHeight = 0
	o.status.SourceBitrateKbps = 0
	o.status.AudioActive = false
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()

	devState, err := o.backend.Connect(attemptCtx, cfg)
	if attemptCtx.Err() != nil {
		o.clearActiveAttempt(attemptID, attemptCancel)
		return nil, "", attemptCtx.Err()
	}

	o.mu.Lock()
	o.status.DeviceState = devState
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()

	if devState == adb.StateUnauthorized {
		o.clearActiveAttempt(attemptID, attemptCancel)
		msg := "请在电视上确认允许 USB 调试授权"
		if err != nil {
			msg = fmt.Sprintf("%s: %v", msg, err)
		}
		return nil, PhaseAwaitingAuthorization, errors.New(msg)
	}
	if devState == adb.StateOffline {
		o.clearActiveAttempt(attemptID, attemptCancel)
		if err == nil {
			err = errors.New("电视离线，无法连接 ADB")
		}
		return nil, PhaseOffline, err
	}
	if err != nil {
		o.clearActiveAttempt(attemptID, attemptCancel)
		return nil, PhaseBackoff, err
	}
	if devState != adb.StateAuthorized {
		o.clearActiveAttempt(attemptID, attemptCancel)
		return nil, PhaseBackoff, fmt.Errorf("unexpected adb state: %s", devState)
	}

	// Authorized -> start capture.
	o.mu.Lock()
	o.status.Phase = PhaseStarting
	o.status.DeviceState = adb.StateAuthorized
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()

	raw, firstChunk, err := o.backend.StartCapture(attemptCtx, cfg)
	if err != nil {
		wasCanceled := attemptCtx.Err() != nil
		o.clearActiveAttempt(attemptID, attemptCancel)
		o.stopBackendSafe()
		if wasCanceled {
			return nil, "", attemptCtx.Err()
		}
		return nil, PhaseBackoff, err
	}
	if attemptCtx.Err() != nil {
		if raw != nil {
			_ = raw.Close()
		}
		o.clearActiveAttempt(attemptID, attemptCancel)
		o.stopBackendSafe()
		return nil, "", attemptCtx.Err()
	}

	var stopped atomic.Bool
	var lastFrameMu sync.Mutex
	startedAt := o.now()
	lastFrameAt := startedAt

	metricsReady := make(chan struct{}, 1)
	resChangeCh := make(chan struct{}, 1)
	streamErrCh := make(chan error, 1)

	onMetrics := func(m StreamMetrics) {
		if stopped.Load() {
			return
		}
		ts := m.LastFrameAt
		if ts.IsZero() {
			ts = o.now()
		}
		lastFrameMu.Lock()
		if ts.After(lastFrameAt) {
			lastFrameAt = ts
		}
		lastFrameMu.Unlock()

		o.updateMetrics(attemptID, m)
		select {
		case metricsReady <- struct{}{}:
		default:
		}
	}

	onResolutionChange := func() {
		if stopped.Load() {
			return
		}
		select {
		case resChangeCh <- struct{}{}:
		default:
		}
	}

	streamEntered := make(chan struct{})
	go func() {
		close(streamEntered)
		streamErrCh <- o.backend.StartStream(attemptCtx, cfg, firstChunk, raw, onMetrics, onResolutionChange)
	}()

	<-streamEntered

	// Confirm StartStream is alive (either via first metrics or surviving a short
	// startup grace without immediate failure) before claiming PhaseStreaming.
	graceTimer := time.NewTimer(defaultStartupGrace)
	defer graceTimer.Stop()

	select {
	case streamErr := <-streamErrCh:
		wasCanceled := attemptCtx.Err() != nil
		stopped.Store(true)
		o.clearActiveAttempt(attemptID, attemptCancel)
		o.stopBackendSafe()
		if wasCanceled {
			return nil, "", attemptCtx.Err()
		}
		if streamErr == nil {
			streamErr = errors.New("stream exited before becoming ready")
		}
		return nil, PhaseBackoff, streamErr
	case <-attemptCtx.Done():
		stopped.Store(true)
		o.teardownRawStream(attemptID, attemptCancel, streamErrCh)
		return nil, "", attemptCtx.Err()
	case <-metricsReady:
	case <-graceTimer.C:
		select {
		case streamErr := <-streamErrCh:
			wasCanceled := attemptCtx.Err() != nil
			stopped.Store(true)
			o.clearActiveAttempt(attemptID, attemptCancel)
			o.stopBackendSafe()
			if wasCanceled {
				return nil, "", attemptCtx.Err()
			}
			if streamErr == nil {
				streamErr = errors.New("stream exited before becoming ready")
			}
			return nil, PhaseBackoff, streamErr
		default:
		}
	}

	o.mu.Lock()
	o.status.Phase = PhaseStreaming
	o.status.DeviceState = adb.StateAuthorized
	o.status.LastError = ""
	o.status.UpdatedAt = o.now()
	o.hasWorkingCfg = true
	o.lastWorkingCfg = cfg
	o.mu.Unlock()

	return &activeStream{
		id:          attemptID,
		cfg:         cfg,
		startedAt:   startedAt,
		cancel:      attemptCancel,
		errCh:       streamErrCh,
		resChangeCh: resChangeCh,
		lastFrameMu: &lastFrameMu,
		lastFrameAt: &lastFrameAt,
		stopped:     &stopped,
	}, "", nil
}

func (o *Orchestrator) monitorStream(ctx context.Context, stream *activeStream) *activeStream {
	tickInterval := o.monitorTickInterval()
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			o.teardownActiveStream(stream)
			return nil

		case cmd := <-o.cmdCh:
			o.teardownActiveStream(stream)
			return o.handleApplyConfig(ctx, cmd)

		case <-o.wakeupCh:
			seq := o.currentReqSeq()
			if o.getDesired() == state.DesiredStopped {
				o.teardownActiveStream(stream)
				o.setPhaseStopped()
				o.advanceProcessedSeq(seq)
				return nil
			}
			if o.consumeRestart() {
				o.teardownActiveStream(stream)
				o.advanceProcessedSeq(seq)
				return nil
			}
			// Duplicate DesiredRunning while already streaming: ignore without restarting.
			o.advanceProcessedSeq(seq)

		case <-stream.resChangeCh:
			o.teardownActiveStream(stream)
			o.mu.Lock()
			o.status.Phase = PhaseStarting
			o.status.ActualWidth = 0
			o.status.ActualHeight = 0
			o.status.SourceBitrateKbps = 0
			o.status.AudioActive = false
			o.status.UpdatedAt = o.now()
			o.mu.Unlock()
			return nil

		case err := <-stream.errCh:
			stream.stopped.Store(true)
			o.clearActiveAttempt(stream.id, stream.cancel)
			o.stopBackendSafe()

			if ctx.Err() != nil {
				return nil
			}
			select {
			case cmd := <-o.cmdCh:
				return o.handleApplyConfig(ctx, cmd)
			default:
			}
			if o.getDesired() == state.DesiredStopped {
				o.setPhaseStopped()
				o.advanceProcessedSeq(o.currentReqSeq())
				return nil
			}
			if o.consumeRestart() {
				return nil
			}

			if err == nil {
				err = errors.New("视频流已中断")
			}
			delay := o.recordFailureAndBackoff(PhaseBackoff, err)
			if cmd := o.waitInterruptible(ctx, delay); cmd != nil {
				return o.handleApplyConfig(ctx, *cmd)
			}
			return nil

		case <-ticker.C:
			now := o.now()

			// Reset backoff attempt counter once streaming has been stable long enough.
			o.mu.Lock()
			if o.attempt > 0 && now.Sub(stream.startedAt) >= o.opts.StableResetAfter {
				o.attempt = 0
				o.status.Attempt = 0
				o.status.UpdatedAt = now
			}
			o.mu.Unlock()

			// Watchdog check for stalled stream vs TV screen off.
			if now.Sub(stream.getLastFrameAt()) > o.opts.WatchdogTimeout {
				screenCtx, screenCancel := context.WithTimeout(ctx, defaultScreenOnTimeout)
				screenOn, err := o.backend.ScreenOn(screenCtx, stream.cfg)
				screenCancel()

				if ctx.Err() != nil {
					o.teardownActiveStream(stream)
					return nil
				}
				select {
				case cmd := <-o.cmdCh:
					o.teardownActiveStream(stream)
					return o.handleApplyConfig(ctx, cmd)
				default:
				}
				if o.getDesired() == state.DesiredStopped {
					o.teardownActiveStream(stream)
					o.setPhaseStopped()
					o.advanceProcessedSeq(o.currentReqSeq())
					return nil
				}

				if err == nil && !screenOn {
					// TV screen is off: stop capture cleanly and poll without error-looping.
					o.teardownActiveStream(stream)
					o.setPhaseScreenOff()
					return o.waitScreenOn(ctx, stream.cfg)
				}

				// Screen is still on (or ScreenOn check failed): stalled stream, trigger backoff reconnect.
				o.teardownActiveStream(stream)
				stallErr := errors.New("视频流长时间无新帧，正在重连")
				if err != nil {
					stallErr = fmt.Errorf("视频流长时间无新帧且屏幕状态检查失败: %w", err)
				}
				delay := o.recordFailureAndBackoff(PhaseBackoff, stallErr)
				if cmd := o.waitInterruptible(ctx, delay); cmd != nil {
					return o.handleApplyConfig(ctx, *cmd)
				}
				return nil
			}
		}
	}
}

func (o *Orchestrator) waitScreenOn(ctx context.Context, cfg config.Config) *activeStream {
	for {
		if cmd := o.waitInterruptible(ctx, o.opts.ScreenOffPollInterval); cmd != nil {
			return o.handleApplyConfig(ctx, *cmd)
		}
		if ctx.Err() != nil {
			return nil
		}
		if o.getDesired() == state.DesiredStopped {
			o.setPhaseStopped()
			o.advanceProcessedSeq(o.currentReqSeq())
			return nil
		}
		if o.consumeRestart() {
			return nil
		}

		pollCtx, pollCancel := context.WithTimeout(ctx, defaultScreenOnTimeout)
		o.setAttemptCancel(pollCancel, true)
		screenOn, err := o.backend.ScreenOn(pollCtx, cfg)
		pollCancel()
		o.setAttemptCancel(nil, false)

		if ctx.Err() != nil {
			return nil
		}
		select {
		case cmd := <-o.cmdCh:
			return o.handleApplyConfig(ctx, cmd)
		default:
		}
		if o.getDesired() == state.DesiredStopped {
			o.setPhaseStopped()
			o.advanceProcessedSeq(o.currentReqSeq())
			return nil
		}
		if o.consumeRestart() {
			return nil
		}
		if err == nil && !screenOn {
			continue
		}
		if err == nil && screenOn {
			// Screen came back on: resume immediately without backoff.
			o.mu.Lock()
			o.attempt = 0
			o.status.Attempt = 0
			o.status.UpdatedAt = o.now()
			o.mu.Unlock()
			return nil
		}

		// Lost ADB contact while checking screen state: fall back to backoff reconnect.
		delay := o.recordFailureAndBackoff(PhaseOffline, err)
		if cmd := o.waitInterruptible(ctx, delay); cmd != nil {
			return o.handleApplyConfig(ctx, *cmd)
		}
		return nil
	}
}

func (o *Orchestrator) waitInterruptible(ctx context.Context, d time.Duration) *applyConfigCmd {
	if d <= 0 {
		select {
		case cmd := <-o.cmdCh:
			return &cmd
		default:
			return nil
		}
	}

	waitCtx, waitCancel := context.WithCancel(ctx)
	o.setAttemptCancel(waitCancel, true)
	defer func() {
		waitCancel()
		o.setAttemptCancel(nil, false)
	}()

	timer := time.NewTimer(d)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case cmd := <-o.cmdCh:
			return &cmd
		case <-o.wakeupCh:
			if o.getDesired() == state.DesiredStopped || o.hasRestartPending() {
				return nil
			}
			// Duplicate DesiredRunning during backoff/screen-off wait does not
			// shorten the wait; acknowledge seq and continue waiting.
			o.advanceProcessedSeq(o.currentReqSeq())
		case <-waitCtx.Done():
			// Woken by cancelActiveAttempt (stop, restart, or ApplyConfig).
			select {
			case cmd := <-o.cmdCh:
				return &cmd
			default:
				return nil
			}
		case <-timer.C:
			return nil
		}
	}
}

func (o *Orchestrator) monitorTickInterval() time.Duration {
	if o.customClock {
		return 5 * time.Millisecond
	}
	base := o.opts.WatchdogTimeout
	if o.opts.StableResetAfter < base {
		base = o.opts.StableResetAfter
	}
	interval := base / 4
	if interval < 5*time.Millisecond {
		interval = 5 * time.Millisecond
	}
	if interval > time.Second {
		interval = time.Second
	}
	return interval
}

func (o *Orchestrator) recordFailureAndBackoff(phase string, err error) time.Duration {
	if phase == "" {
		phase = PhaseBackoff
	}
	o.mu.Lock()
	delay := o.opts.BackoffFunc(o.attempt)
	o.attempt++
	o.status.Phase = phase
	o.status.Attempt = o.attempt
	o.status.ActualWidth = 0
	o.status.ActualHeight = 0
	o.status.SourceBitrateKbps = 0
	o.status.AudioActive = false
	if err != nil {
		o.status.LastError = err.Error()
	}
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()
	return delay
}

func (o *Orchestrator) updateMetrics(attemptID uint64, m StreamMetrics) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.activeAttemptID != attemptID {
		return
	}
	if m.ActualWidth > 0 && m.ActualHeight > 0 {
		o.status.ActualWidth = m.ActualWidth
		o.status.ActualHeight = m.ActualHeight
	}
	if m.SourceBitrateKbps >= 0 {
		o.status.SourceBitrateKbps = m.SourceBitrateKbps
	}
	o.status.AudioActive = m.AudioActive
	o.status.UpdatedAt = o.now()
}

func (o *Orchestrator) clearActiveAttempt(attemptID uint64, cancel context.CancelFunc) {
	cancel()
	o.setAttemptCancel(nil, false)
	o.mu.Lock()
	if o.activeAttemptID == attemptID {
		o.activeAttemptID = 0
	}
	o.mu.Unlock()
}

func (o *Orchestrator) teardownActiveStream(stream *activeStream) {
	stream.stopped.Store(true)
	o.teardownRawStream(stream.id, stream.cancel, stream.errCh)
}

func (o *Orchestrator) teardownRawStream(attemptID uint64, cancel context.CancelFunc, errCh <-chan error) {
	cancel()
	o.setAttemptCancel(nil, false)

	// Give StartStream a brief moment to unwind cleanly from context cancellation
	// before invoking Stop concurrently; always invoke Stop once to release resources.
	stopCalled := false
	timer := time.NewTimer(50 * time.Millisecond)
	select {
	case <-errCh:
		timer.Stop()
	case <-timer.C:
		o.stopBackendSafe()
		stopCalled = true
		<-errCh
	}
	if !stopCalled {
		o.stopBackendSafe()
	}

	o.mu.Lock()
	if o.activeAttemptID == attemptID {
		o.activeAttemptID = 0
	}
	o.mu.Unlock()
}

func (o *Orchestrator) stopBackendSafe() {
	if o.backend == nil {
		return
	}
	stopCtx, cancel := context.WithTimeout(context.Background(), defaultStopTimeout)
	defer cancel()
	_ = o.backend.Stop(stopCtx)
}

func (o *Orchestrator) setPhaseStopped() {
	o.mu.Lock()
	o.attempt = 0
	o.activeAttemptID = 0
	o.status.Phase = PhaseStopped
	o.status.Desired = o.desired
	o.status.DeviceState = adb.StateDisconnected
	o.status.Attempt = 0
	o.status.ActualWidth = 0
	o.status.ActualHeight = 0
	o.status.SourceBitrateKbps = 0
	o.status.AudioActive = false
	o.status.LastError = ""
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()
}

func (o *Orchestrator) setPhaseOnShutdown() {
	o.mu.Lock()
	o.activeAttemptID = 0
	o.status.Phase = PhaseStopped
	o.status.ActualWidth = 0
	o.status.ActualHeight = 0
	o.status.SourceBitrateKbps = 0
	o.status.AudioActive = false
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()
}

func (o *Orchestrator) setPhaseScreenOff() {
	o.mu.Lock()
	o.activeAttemptID = 0
	o.status.Phase = PhaseScreenOff
	o.status.ActualWidth = 0
	o.status.ActualHeight = 0
	o.status.SourceBitrateKbps = 0
	o.status.AudioActive = false
	o.status.LastError = ""
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()
}

func (o *Orchestrator) setUnconfigured() {
	o.mu.Lock()
	o.attempt = 0
	o.activeAttemptID = 0
	o.status.Phase = PhaseOffline
	o.status.DeviceState = adb.StateDisconnected
	o.status.Attempt = 0
	o.status.ActualWidth = 0
	o.status.ActualHeight = 0
	o.status.SourceBitrateKbps = 0
	o.status.AudioActive = false
	o.status.LastError = "未配置电视 IP"
	o.status.UpdatedAt = o.now()
	o.mu.Unlock()
}
