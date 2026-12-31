package app

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/api"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
	"github.com/IronManCantFix/air_tv_fn/internal/logging"
	"github.com/IronManCantFix/air_tv_fn/internal/pipeline"
	"github.com/IronManCantFix/air_tv_fn/internal/remote"
	"github.com/IronManCantFix/air_tv_fn/internal/screenshot"
	"github.com/IronManCantFix/air_tv_fn/internal/state"
	"github.com/IronManCantFix/air_tv_fn/internal/update"
	"github.com/IronManCantFix/air_tv_fn/web"
)

const (
	defaultBasePrefix   = "/app/airtv"
	backendCloseTimeout = 5 * time.Second
)

// RunOptions configures runtime metadata and transport behavior for Run.
type RunOptions struct {
	Version         string
	Commit          string
	BundleID        string
	BasePrefix      string
	SocketPerm      fs.FileMode
	AllowLoopbackHA bool
}

type runtimeBackend interface {
	pipeline.Backend
	WHEPProxy() http.Handler
	HLSProxy() http.Handler
	StreamReady() bool
	TestDevice(ctx context.Context, ip string, port int) (adb.State, error)
	TakeScreenshot(ctx context.Context, cfg config.Config) ([]byte, error)
	Close(ctx context.Context) error
}

// newBackend is a package-level seam allowing unit tests to inject a fake backend.
var newBackend = func(p Paths, log *slog.Logger) (runtimeBackend, error) {
	return NewBackend(p, log)
}

// applyUpdateBinary is a package seam for coordinating tests around the apply boundary.
var applyUpdateBinary = func(ctx context.Context, svc *update.Service) (update.SelfUpdateResult, error) {
	return svc.ApplyBinary(ctx)
}

// Run boots the full AIR_TV service: configuration, state persistence, structured
// logging, backend orchestrator, screenshot service, hot-reloadable Home Assistant
// remote controller, and the fnOS gateway Unix-socket HTTP server.
func Run(ctx context.Context, p Paths, opts RunOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.BasePrefix == "" {
		opts.BasePrefix = defaultBasePrefix
	}

	for _, dir := range []string{p.ConfigDir, p.VarDir, p.TmpDir, p.HomeDir, p.LogDir()} {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("prepare directory %s: %w", dir, err)
		}
	}

	logBuffer := logging.NewRingBuffer(500)
	log, logCloser, err := logging.NewLogger(logging.Options{
		Dir:    p.LogDir(),
		Buffer: logBuffer,
	})
	if err != nil {
		return fmt.Errorf("init logger: %w", err)
	}
	defer func() {
		_ = logCloser.Close()
	}()

	log.Info("starting AIR_TV", "version", opts.Version, "commit", opts.Commit)

	valOpts := config.ValidateOptions{AllowLoopbackHA: opts.AllowLoopbackHA}
	cfg, cfgErr := config.LoadWithOptions(p.ConfigPath(), valOpts)
	if cfgErr != nil {
		log.Warn("invalid config on startup, falling back to defaults", "error", cfgErr)
	}

	store := state.NewStore(p.StatePath())

	backend, err := newBackend(p, log)
	if err != nil {
		log.Error("failed to initialize backend", "error", err)
		return fmt.Errorf("init backend: %w", err)
	}

	orch := pipeline.NewOrchestrator(backend, store, cfg)

	screenshots := screenshot.NewService(p.ScreenshotsDir, func(shotCtx context.Context) ([]byte, error) {
		return backend.TakeScreenshot(shotCtx, orch.CurrentConfig())
	}, nil)

	buildRemote := func(rCfg config.RemoteConfig) (remote.Controller, error) {
		return remote.NewHAController(remote.HAConfig{
			Enabled:       rCfg.Enabled,
			BaseURL:       rCfg.HAURL,
			Actions:       rCfg.Actions,
			TokenPath:     p.HATokenPath(),
			AllowLoopback: opts.AllowLoopbackHA,
		})
	}

	var (
		remoteMu   sync.RWMutex
		remoteCtrl remote.Controller
	)
	initialRemote, err := buildRemote(cfg.Remote)
	if err != nil {
		log.Warn("failed to initialize remote controller, falling back to defaults", "error", err)
		initialRemote, _ = buildRemote(config.Default().Remote)
	}
	remoteCtrl = initialRemote

	getRemote := func() remote.Controller {
		remoteMu.RLock()
		defer remoteMu.RUnlock()
		return remoteCtrl
	}

	var cfgMu sync.Mutex

	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()

	updaterSvc := update.NewService(update.Options{
		CurrentVersion: opts.Version,
		BundleID:       opts.BundleID,
		CacheDir:       filepath.Join(p.TmpDir, "updates"),
		ExecutablePath: p.BinaryPath(),
	})

	// A one-click update swaps the binary on disk first, then asks this process to
	// restart. The restart is deferred until the HTTP response is written and the
	// pipeline is torn down, otherwise adb/ffmpeg/MediaMTX would survive the exec
	// and keep the loopback ports the new image needs.
	var (
		execMu        sync.Mutex
		applyInFlight bool
		execPending   string
	)
	applySelfUpdate := func(reqCtx context.Context) (update.SelfUpdateResult, error) {
		execMu.Lock()
		if applyInFlight || execPending != "" {
			execMu.Unlock()
			return update.SelfUpdateResult{}, api.ErrUpdateInProgress
		}
		applyInFlight = true
		execMu.Unlock()

		res, applyErr := applyUpdateBinary(reqCtx, updaterSvc)
		if applyErr != nil {
			execMu.Lock()
			applyInFlight = false
			execMu.Unlock()
			return update.SelfUpdateResult{}, applyErr
		}
		log.Info("self update prepared", "version", res.Version, "path", res.ExePath)

		execMu.Lock()
		execPending = res.ExePath
		applyInFlight = false
		execMu.Unlock()

		go func() {
			// Let the handler flush its JSON before the socket shuts down.
			time.Sleep(600 * time.Millisecond)
			log.Info("stopping pipeline before self restart")
			cancelRun()
		}()
		return res, nil
	}

	handler := api.New(api.Deps{
		BasePrefix: opts.BasePrefix,
		Status: func(context.Context) api.StatusResponse {
			snap := orch.Snapshot()
			cur := orch.CurrentConfig()
			return api.StatusResponse{
				Device: api.DeviceStatus{
					IP:    cur.Device.IP,
					Port:  cur.Device.ADBPort,
					State: string(snap.DeviceState),
				},
				Capture: api.CaptureStatus{
					Phase:             snap.Phase,
					Resolution:        cur.Capture.Resolution,
					FPS:               cur.Capture.FPS,
					BitrateMbps:       cur.Capture.BitrateMbps,
					IFrameInterval:    cur.Capture.EffectiveIFrameInterval(),
					BitrateMode:       cur.Capture.EffectiveBitrateMode(),
					AudioEnabled:      cur.Capture.AudioEnabled,
					ActualWidth:       snap.ActualWidth,
					ActualHeight:      snap.ActualHeight,
					SourceBitrateKbps: snap.SourceBitrateKbps,
					Attempt:           snap.Attempt,
				},
				Stream: api.StreamStatus{
					// Ready means MediaMTX really serves the path, not merely that the
					// process started; until then WHEP/HLS would answer 404.
					Ready: snap.Phase == pipeline.PhaseStreaming && backend.StreamReady(),
					Path:  MediaMTXStreamPath,
					Audio: snap.AudioActive,
				},
				LastError: snap.LastError,
				Version:   opts.Version,
				WebRTCURL: "./stream/whep",
				HLSURL:    "./stream/hls/index.m3u8",
				Desired:   string(snap.Desired),
			}
		},
		GetConfig: func(context.Context) (config.Config, error) {
			return orch.CurrentConfig(), nil
		},
		UpdateConfig: func(reqCtx context.Context, nextCfg config.Config) error {
			cfgMu.Lock()
			defer cfgMu.Unlock()

			if err := nextCfg.ValidateWithOptions(valOpts); err != nil {
				return fmt.Errorf("%w: %v", api.ErrInvalidInput, err)
			}

			nextRemote, err := buildRemote(nextCfg.Remote)
			if err != nil {
				return fmt.Errorf("%w: %v", api.ErrInvalidInput, err)
			}

			prevCfg := orch.CurrentConfig()
			if err := config.SaveWithOptions(p.ConfigPath(), nextCfg, valOpts); err != nil {
				return fmt.Errorf("save config: %w", err)
			}

			if !config.AffectsCapture(prevCfg, nextCfg) {
				if err := orch.ApplyConfig(reqCtx, nextCfg); err != nil {
					_ = config.SaveWithOptions(p.ConfigPath(), prevCfg, valOpts)
					return err
				}
				remoteMu.Lock()
				remoteCtrl = nextRemote
				remoteMu.Unlock()
				log.Info("updated non-capture config without restarting pipeline")
				return nil
			}

			if err := orch.ApplyConfig(reqCtx, nextCfg); err != nil {
				restored := orch.CurrentConfig()
				if saveErr := config.SaveWithOptions(p.ConfigPath(), restored, valOpts); saveErr != nil {
					log.Error("failed to roll back config file on disk", "error", saveErr)
				}
				log.Warn("capture config update failed; kept active config on disk", "error", err)
				return err
			}

			remoteMu.Lock()
			remoteCtrl = nextRemote
			remoteMu.Unlock()
			log.Info("updated capture config")
			return nil
		},
		UpdateRemoteConfig: func(reqCtx context.Context, patch api.RemoteConfigPatch) error {
			cfgMu.Lock()
			defer cfgMu.Unlock()

			curCfg := orch.CurrentConfig()
			nextCfg := curCfg
			nextCfg.Remote.HAURL = strings.TrimSpace(patch.HABaseURL)
			if nextCfg.Remote.Provider == "" {
				nextCfg.Remote.Provider = "home_assistant"
			}
			if nextCfg.Remote.Actions == nil {
				nextCfg.Remote.Actions = config.DefaultRemoteActions()
			}

			if err := nextCfg.ValidateWithOptions(valOpts); err != nil {
				return fmt.Errorf("%w: %v", api.ErrInvalidInput, err)
			}

			nextRemote, err := buildRemote(nextCfg.Remote)
			if err != nil {
				return fmt.Errorf("%w: %v", api.ErrInvalidInput, err)
			}

			if patch.Token != nil {
				if err := remote.SaveToken(p.HATokenPath(), *patch.Token); err != nil {
					return fmt.Errorf("save ha token: %w", err)
				}
			}

			if err := config.SaveWithOptions(p.ConfigPath(), nextCfg, valOpts); err != nil {
				return fmt.Errorf("save remote config: %w", err)
			}

			if err := orch.ApplyConfig(reqCtx, nextCfg); err != nil {
				_ = config.SaveWithOptions(p.ConfigPath(), curCfg, valOpts)
				return err
			}

			remoteMu.Lock()
			remoteCtrl = nextRemote
			remoteMu.Unlock()
			log.Info("hot-reloaded home assistant remote controller")
			return nil
		},
		Control: func(reqCtx context.Context, action string) error {
			switch action {
			case "start":
				return orch.Request(reqCtx, state.DesiredRunning)
			case "connect":
				return orch.Connect(reqCtx)
			case "stop":
				return orch.Request(reqCtx, state.DesiredStopped)
			case "restart":
				return orch.Restart(reqCtx)
			default:
				return fmt.Errorf("unsupported control action %q", action)
			}
		},
		TestDevice: func(reqCtx context.Context, ip string, port int) (adb.State, error) {
			return backend.TestDevice(reqCtx, ip, port)
		},
		Screenshots:     screenshots,
		Remote:          getRemote,
		Updater:         updaterSvc,
		ApplySelfUpdate: applySelfUpdate,
		LogBuffer:       logBuffer,
		WHEPProxy:       backend.WHEPProxy,
		HLSProxy:        backend.HLSProxy,
		WebHandler:      web.Handler(),
	})

	orchDone := make(chan error, 1)
	go func() {
		orchDone <- orch.Run(runCtx)
	}()

	serveErr := api.ServeUnix(runCtx, p.SocketPath(), opts.SocketPerm, handler)

	cancelRun()
	<-orchDone

	closeCtx, cancelClose := context.WithTimeout(context.Background(), backendCloseTimeout)
	defer cancelClose()
	if err := backend.Close(closeCtx); err != nil {
		log.Warn("backend close returned error", "error", err)
	}

	execMu.Lock()
	nextBinary := execPending
	execMu.Unlock()
	if nextBinary != "" {
		log.Info("handing over to updated binary", "path", nextBinary)
		logCloser.Close()
		return execSelf(nextBinary, log)
	}

	log.Info("stopped AIR_TV")

	if serveErr != nil && ctx.Err() == nil {
		return serveErr
	}
	return nil
}
