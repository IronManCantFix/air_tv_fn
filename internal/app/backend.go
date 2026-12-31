package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/capture"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
	"github.com/IronManCantFix/air_tv_fn/internal/pipeline"
	"github.com/IronManCantFix/air_tv_fn/internal/proc"
	"github.com/IronManCantFix/air_tv_fn/internal/stream"
)

const (
	// DefaultScrcpyVersion is the pinned standalone scrcpy-server.jar version.
	DefaultScrcpyVersion = "5.2"
	// DefaultADBServerPort is the dedicated loopback port for AIR_TV's isolated ADB server.
	DefaultADBServerPort = 5038
	// DefaultWebRTCICEUDPPort is the LAN UDP port used by MediaMTX for WebRTC ICE media.
	DefaultWebRTCICEUDPPort = 8189
	// MediaMTXStreamPath is the fixed MediaMTX stream path name for AIR_TV (WebRTC / video-only HLS).
	MediaMTXStreamPath = "airtv"
	// MediaMTXHLSStreamPath is the dedicated MediaMTX path carrying AAC audio for HLS when audio sync is active.
	MediaMTXHLSStreamPath = "airtv_hls"
	// minAudioSDKVersion is Android 11 (API 30), the minimum level supported by scrcpy audio capture.
	minAudioSDKVersion = 30

	remoteScrcpyJarPath        = "/data/local/tmp/airtv-scrcpy.jar"
	defaultIFrameInterval      = 2
	defaultRepeatFrameAfterUs  = int64(100_000)
	mediamtxReadyTimeout       = 5 * time.Second
	streamPublishTimeout       = 30 * time.Second
	streamPublishPoll          = 150 * time.Millisecond
	mediamtxReadyPoll          = 25 * time.Millisecond
	cleanupTimeout             = 3 * time.Second
	maxLogLineBytes            = 2048
	audioAttemptTimeout        = 8 * time.Second
	finalCaptureAttemptTimeout = 15 * time.Second
)

// RealBackend implements pipeline.Backend using the real ADB, scrcpy-server,
// FFmpeg copy remuxer, and MediaMTX runtime components.
type RealBackend struct {
	paths                      Paths
	deps                       config.DependencyPaths
	adb                        *adb.Manager
	log                        *slog.Logger
	scrcpyVersion              string
	webrtcICEUDPPort           int
	allocPort                  func() (int, error)
	dialAddr                   func(port int) string
	finalCaptureAttemptTimeout time.Duration
	streamPublishTimeout       time.Duration
	streamPublishPoll          time.Duration

	mu            sync.RWMutex
	serial        string
	localPort     int
	shellProc     adb.Process
	shellCancel   context.CancelFunc
	rawConn       io.ReadCloser
	audioConn     io.ReadCloser
	audioActive   bool
	streamCancel  context.CancelFunc
	ffmpegStdin   io.WriteCloser
	ffmpegAudioIn io.WriteCloser
	ffmpegGroup   *stdinGroup
	mtxGroup      *proc.Group
	mtxConfigPath string
	whepProxy     http.Handler
	hlsProxy      http.Handler
	// streamLive flips to true once MediaMTX actually answers for the stream path.
	// FFmpeg needs a moment to connect and announce, and until then MediaMTX answers
	// 404 to WHEP/HLS; letting the UI connect early is what surfaced "WHEP 信令失败 404".
	streamLive bool
}

var (
	_ pipeline.Backend = (*RealBackend)(nil)
	_ runtimeBackend   = (*RealBackend)(nil)
)

// NewBackend validates that all required external binaries and scrcpy-server.jar
// exist and constructs a RealBackend pinned to AIR_TV's isolated ADB server.
func NewBackend(p Paths, log *slog.Logger) (*RealBackend, error) {
	deps := p.DependencyPaths()
	if err := config.CheckDependencies(deps); err != nil {
		return nil, err
	}
	return newBackendWithRunner(p, log, adb.NewOSRunner(deps.ADB), nil), nil
}

// newBackendWithRunner constructs a RealBackend with an injected adb.Runner and
// optional port allocator for unit testing without executing real binaries.
func newBackendWithRunner(p Paths, log *slog.Logger, runner adb.Runner, allocPort func() (int, error)) *RealBackend {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if allocPort == nil {
		allocPort = allocateLoopbackPort
	}
	deps := p.DependencyPaths()
	return &RealBackend{
		paths:                      p,
		deps:                       deps,
		adb:                        adb.NewManager(DefaultADBServerPort, p.HomeDir, runner),
		log:                        log,
		scrcpyVersion:              DefaultScrcpyVersion,
		webrtcICEUDPPort:           DefaultWebRTCICEUDPPort,
		allocPort:                  allocPort,
		finalCaptureAttemptTimeout: finalCaptureAttemptTimeout,
		streamPublishTimeout:       streamPublishTimeout,
		streamPublishPoll:          streamPublishPoll,
		dialAddr: func(port int) string {
			return fmt.Sprintf("127.0.0.1:%d", port)
		},
	}
}

// ADB returns the dedicated ADB manager for screenshot capture and device diagnostics.
func (b *RealBackend) ADB() *adb.Manager {
	return b.adb
}

// WHEPProxy returns the active same-origin WHEP reverse proxy handler, or nil when not streaming.
func (b *RealBackend) WHEPProxy() http.Handler {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.whepProxy
}

// StreamReady reports whether MediaMTX is actually serving the stream path. It is
// false while the pipeline is starting even though WHEPProxy is already installed.
func (b *RealBackend) StreamReady() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.streamLive && b.whepProxy != nil
}

// HLSProxy returns the active same-origin HLS reverse proxy handler, or nil when not streaming.
func (b *RealBackend) HLSProxy() http.Handler {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.hlsProxy
}

// AudioActive reports whether the currently running capture pipeline carries live TV audio.
func (b *RealBackend) AudioActive() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.audioActive
}

// TestDevice connects to ip:port over ADB and probes its authorization state.
func (b *RealBackend) TestDevice(ctx context.Context, ip string, port int) (adb.State, error) {
	if strings.TrimSpace(ip) == "" {
		return adb.StateDisconnected, errors.New("未配置电视 IP")
	}
	if port < 1 || port > 65535 {
		return adb.StateError, fmt.Errorf("invalid adb port %d", port)
	}

	serial := adb.Serial(ip, port)
	connectErr := b.adb.Connect(ctx, serial)
	if connectErr != nil {
		if errors.Is(connectErr, context.Canceled) || errors.Is(connectErr, context.DeadlineExceeded) {
			return adb.StateError, connectErr
		}
		// Some devices report authentication failure during connect while still
		// appearing as unauthorized in `adb get-state`.
		if st, probeErr := b.adb.Probe(ctx, serial); probeErr == nil {
			if st == adb.StateAuthorized || st == adb.StateUnauthorized || st == adb.StateOffline {
				return st, nil
			}
		}
		return adb.StateOffline, connectErr
	}

	return b.adb.Probe(ctx, serial)
}

// Connect implements pipeline.Backend by connecting to and probing the configured TV.
func (b *RealBackend) Connect(ctx context.Context, cfg config.Config) (adb.State, error) {
	return b.TestDevice(ctx, cfg.Device.IP, cfg.Device.ADBPort)
}

// ScreenOn implements pipeline.Backend by querying `dumpsys power` on the target TV.
func (b *RealBackend) ScreenOn(ctx context.Context, cfg config.Config) (bool, error) {
	if strings.TrimSpace(cfg.Device.IP) == "" {
		return false, errors.New("未配置电视 IP")
	}
	serial := adb.Serial(cfg.Device.IP, cfg.Device.ADBPort)
	return b.adb.ScreenOn(ctx, serial)
}

// TakeScreenshot captures a raw PNG screenshot from the target TV via `adb exec-out screencap -p`.
func (b *RealBackend) TakeScreenshot(ctx context.Context, cfg config.Config) ([]byte, error) {
	if strings.TrimSpace(cfg.Device.IP) == "" {
		return nil, errors.New("未配置电视 IP")
	}
	serial := adb.Serial(cfg.Device.IP, cfg.Device.ADBPort)
	return b.adb.ExecOut(ctx, serial, "screencap", "-p")
}

type captureAttemptSpec struct {
	audio       bool
	bitrateMode string
}

func buildCaptureAttempts(wantAudio bool, bitrateMode string) []captureAttemptSpec {
	mode := strings.ToLower(strings.TrimSpace(bitrateMode))
	if mode == "" {
		mode = config.BitrateModeDefault
	}

	candidates := []captureAttemptSpec{
		{audio: wantAudio, bitrateMode: mode},
	}
	if mode != config.BitrateModeDefault {
		candidates = append(candidates, captureAttemptSpec{audio: wantAudio, bitrateMode: config.BitrateModeDefault})
	}
	if wantAudio {
		candidates = append(candidates, captureAttemptSpec{audio: false, bitrateMode: mode})
		if mode != config.BitrateModeDefault {
			candidates = append(candidates, captureAttemptSpec{audio: false, bitrateMode: config.BitrateModeDefault})
		}
	}

	out := make([]captureAttemptSpec, 0, len(candidates))
	for _, c := range candidates {
		dup := false
		for _, prev := range out {
			if prev == c {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, c)
		}
	}
	return out
}

// StartCapture pushes scrcpy-server.jar, establishes an isolated loopback adb forward
// keyed by a fresh random scid, launches app_process via adb shell (logging its text
// output asynchronously), and dials the forwarded loopback TCP port for raw H.264
// (and optional raw PCM audio on Android 11+). Lower Android versions or incompatible
// hardware encoder flags degrade silently to video-only/default settings without errors.
func (b *RealBackend) StartCapture(ctx context.Context, cfg config.Config) (io.ReadCloser, []byte, error) {
	if strings.TrimSpace(cfg.Device.IP) == "" {
		return nil, nil, errors.New("未配置电视 IP")
	}

	serial := adb.Serial(cfg.Device.IP, cfg.Device.ADBPort)
	if err := b.adb.Push(ctx, serial, b.deps.ScrcpyServer, remoteScrcpyJarPath); err != nil {
		return nil, nil, fmt.Errorf("push scrcpy-server.jar: %w", err)
	}

	wantAudio := cfg.Capture.AudioEnabled
	if wantAudio {
		if sdk, err := b.adb.SDKVersion(ctx, serial); err == nil && sdk < minAudioSDKVersion {
			b.log.Info("device android version below Android 11; skipping audio capture silently",
				"component", "capture", "sdk", sdk, "min_sdk", minAudioSDKVersion)
			wantAudio = false
		}
	}

	attempts := buildCaptureAttempts(wantAudio, cfg.Capture.EffectiveBitrateMode())
	var lastErr error

	for idx, spec := range attempts {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}

		attemptTimeout := b.finalCaptureAttemptTimeout
		if attemptTimeout <= 0 {
			attemptTimeout = finalCaptureAttemptTimeout
		}
		// Bound speculative audio/bitrate-mode attempts when a fallback remains so an
		// unsupported TV ROM degrades promptly instead of stalling startup.
		if idx < len(attempts)-1 && (spec.audio || spec.bitrateMode != config.BitrateModeDefault) {
			attemptTimeout = audioAttemptTimeout
		}
		attemptCtx, attemptCancel := context.WithTimeout(ctx, attemptTimeout)

		raw, firstChunk, audioConn, err := b.startCaptureOnce(attemptCtx, serial, cfg, spec)
		attemptCancel()
		if err == nil {
			if idx > 0 {
				b.log.Info("capture started after compatibility fallback",
					"component", "capture", "audio", spec.audio, "bitrate_mode", spec.bitrateMode)
			}
			return raw, firstChunk, nil
		}
		_ = audioConn
		lastErr = err
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if idx < len(attempts)-1 {
			b.log.Info("capture attempt with optional capability failed, degrading silently",
				"component", "capture", "audio", spec.audio, "bitrate_mode", spec.bitrateMode, "error", err)
		}
	}

	return nil, nil, lastErr
}

func (b *RealBackend) startCaptureOnce(
	ctx context.Context,
	serial string,
	cfg config.Config,
	spec captureAttemptSpec,
) (io.ReadCloser, []byte, io.ReadCloser, error) {
	scid, err := capture.GenerateSCID()
	if err != nil {
		return nil, nil, nil, err
	}

	serverArgs, err := capture.ServerArgs(capture.Options{
		ServerVersion:      b.scrcpyVersion,
		SCID:               scid,
		MaxSize:            cfg.Capture.MaxSize(),
		MaxFPS:             cfg.Capture.FPS,
		Bitrate:            cfg.Capture.BitrateMbps * 1_000_000,
		IFrameInterval:     cfg.Capture.EffectiveIFrameInterval(),
		RepeatFrameAfterUs: defaultRepeatFrameAfterUs,
		BitrateMode:        spec.bitrateMode,
		AudioEnabled:       spec.audio,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build scrcpy server args: %w", err)
	}

	localPort, err := b.allocPort()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("allocate local forward port: %w", err)
	}

	remoteSocket := "localabstract:scrcpy_" + scid
	cleanupForward := func() {
		rmCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		_ = b.adb.RemoveForward(rmCtx, serial, localPort)
	}
	if err := b.adb.Forward(ctx, serial, localPort, remoteSocket); err != nil {
		cleanupForward()
		return nil, nil, nil, fmt.Errorf("setup adb forward: %w", err)
	}

	shellCtx, shellCancel := context.WithCancel(context.Background())
	shellArgs := make([]string, 0, 4+len(serverArgs))
	shellArgs = append(shellArgs,
		"CLASSPATH="+remoteScrcpyJarPath,
		"app_process",
		"/",
		"com.genymobile.scrcpy.Server",
	)
	shellArgs = append(shellArgs, serverArgs...)

	shellProc, err := b.adb.StartShell(shellCtx, serial, shellArgs...)
	if err != nil {
		shellCancel()
		cleanupForward()
		return nil, nil, nil, fmt.Errorf("start scrcpy server: %w", err)
	}

	// Drain adb shell stdout/stderr into structured logs and retain the latest line
	// for actionable error diagnostics; never treat shell stdout as video.
	var scrcpyTail tailLineCapture
	go drainReaderToLog(shellProc.Stdout(), b.log, "scrcpy", slog.LevelDebug, &scrcpyTail)
	go drainReaderToLog(shellProc.Stderr(), b.log, "scrcpy", slog.LevelWarn, &scrcpyTail)

	shellExited := make(chan error, 1)
	go func() {
		shellExited <- shellProc.Wait()
		close(shellExited)
	}()

	addr := b.dialAddr(localPort)
	var (
		raw        io.ReadCloser
		firstChunk []byte
		audioConn  io.ReadCloser
	)
	if spec.audio {
		raw, firstChunk, audioConn, err = capture.DialAVStreams(ctx, addr, shellExited)
	} else {
		raw, firstChunk, err = capture.DialStream(ctx, addr, shellExited)
	}
	if err != nil {
		shellCancel()
		stopCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		_ = shellProc.Stop(stopCtx)
		cancel()
		cleanupForward()
		if detail := scrcpyTail.Last(); detail != "" {
			return nil, nil, nil, fmt.Errorf("dial scrcpy stream: %w (%s)", err, detail)
		}
		return nil, nil, nil, fmt.Errorf("dial scrcpy stream: %w", err)
	}

	b.mu.Lock()
	b.serial = serial
	b.localPort = localPort
	b.shellProc = shellProc
	b.shellCancel = shellCancel
	b.rawConn = raw
	b.audioConn = audioConn
	b.audioActive = audioConn != nil
	b.mu.Unlock()

	return raw, firstChunk, audioConn, nil
}

// StartStream starts an isolated MediaMTX instance with fresh random credentials,
// launches copy-only FFmpeg piping raw Annex B H.264 into MediaMTX over 127.0.0.1,
// installs same-origin WHEP/HLS proxies, and forwards the stream via capture.Proxy.
func (b *RealBackend) StartStream(
	ctx context.Context,
	cfg config.Config,
	firstChunk []byte,
	raw io.ReadCloser,
	onReady func(),
	onMetrics func(pipeline.StreamMetrics),
	onResolutionChange func(),
) error {
	if raw == nil {
		return errors.New("stream requires non-nil raw reader")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	readUser, err := randomPrefixedHex("r_", 8)
	if err != nil {
		return err
	}
	readPass, err := randomHex(24)
	if err != nil {
		return err
	}
	pubUser, err := randomPrefixedHex("p_", 8)
	if err != nil {
		return err
	}
	pubPass, err := randomHex(24)
	if err != nil {
		return err
	}
	cfgSuffix, err := randomHex(8)
	if err != nil {
		return err
	}

	ports, err := allocateDistinctLoopbackPorts(4)
	if err != nil {
		return fmt.Errorf("allocate mediamtx ports: %w", err)
	}
	rtmpPort, rtspPort, hlsPort, webrtcHTTPPort := ports[0], ports[1], ports[2], ports[3]

	b.mu.RLock()
	audioConn := b.audioConn
	b.mu.RUnlock()
	hasAudio := audioConn != nil

	hlsPath := MediaMTXStreamPath
	mtxHLSPath := ""
	if hasAudio {
		hlsPath = MediaMTXHLSStreamPath
		mtxHLSPath = MediaMTXHLSStreamPath
	}

	mtxOpts := stream.MediaMTXOptions{
		RTMPPort:         rtmpPort,
		RTSPPort:         rtspPort,
		HLSPort:          hlsPort,
		WebRTCHTTPPort:   webrtcHTTPPort,
		WebRTCICEUDPPort: b.webrtcICEUDPPort,
		Path:             MediaMTXStreamPath,
		HLSPath:          mtxHLSPath,
		ReadUser:         readUser,
		ReadPass:         readPass,
		PublishUser:      pubUser,
		PublishPass:      pubPass,
	}
	mtxYAML, err := stream.RenderMediaMTXConfig(mtxOpts)
	if err != nil {
		return fmt.Errorf("render mediamtx config: %w", err)
	}

	if err := os.MkdirAll(b.paths.TmpDir, 0o700); err != nil {
		return fmt.Errorf("prepare tmp dir: %w", err)
	}
	mtxConfigPath := filepath.Join(b.paths.TmpDir, "mediamtx-"+cfgSuffix+".yml")
	if err := writeSecretFile(mtxConfigPath, mtxYAML); err != nil {
		return fmt.Errorf("write mediamtx config: %w", err)
	}

	// MediaMTX answers 404 for a path that is not live yet; surfacing upstream status
	// codes in the in-app log makes "black picture" reports diagnosable without SSH.
	reportUpstream := func(method, path string, status int) {
		b.log.Warn("upstream stream request failed",
			"component", "stream", "method", method, "path", path, "status", status)
	}

	whepProxy, err := stream.NewWHEPProxy(
		fmt.Sprintf("http://127.0.0.1:%d", webrtcHTTPPort),
		MediaMTXStreamPath,
		readUser,
		readPass,
		reportUpstream,
	)
	if err != nil {
		_ = os.Remove(mtxConfigPath)
		return fmt.Errorf("create whep proxy: %w", err)
	}
	hlsProxy, err := stream.NewHLSProxy(
		fmt.Sprintf("http://127.0.0.1:%d", hlsPort),
		hlsPath,
		readUser,
		readPass,
		reportUpstream,
	)
	if err != nil {
		_ = os.Remove(mtxConfigPath)
		return fmt.Errorf("create hls proxy: %w", err)
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	var publishDone chan struct{}
	secrets := []string{readPass, pubPass, url.QueryEscape(readPass), url.QueryEscape(pubPass)}
	mtxLogW := newLogLineWriter(b.log, "mediamtx", slog.LevelWarn, secrets)
	ffLogW := newLogLineWriter(b.log, "ffmpeg", slog.LevelWarn, secrets)

	mtxGroup, err := proc.StartGroup(streamCtx, b.deps.MediaMTX, []string{mtxConfigPath}, nil, mtxLogW, mtxLogW)
	if err != nil {
		streamCancel()
		_ = os.Remove(mtxConfigPath)
		return fmt.Errorf("start mediamtx: %w", err)
	}

	b.mu.Lock()
	b.streamCancel = streamCancel
	b.mtxGroup = mtxGroup
	b.mtxConfigPath = mtxConfigPath
	b.rawConn = raw
	b.mu.Unlock()

	defer func() {
		streamCancel()
		if publishDone != nil {
			timer := time.NewTimer(cleanupTimeout)
			select {
			case <-publishDone:
			case <-timer.C:
				b.log.Warn("timed out waiting for stream publish probe to stop", "component", "stream")
			}
			timer.Stop()
		}
		b.stopStreamResources()
		mtxLogW.Flush()
		ffLogW.Flush()
	}()

	rtspAddr := fmt.Sprintf("127.0.0.1:%d", rtspPort)
	if err := waitTCPReady(streamCtx, rtspAddr, mtxGroup.Done(), mediamtxReadyTimeout); err != nil {
		return fmt.Errorf("mediamtx not ready: %w", err)
	}

	// Publish raw Annex B H.264 to local MediaMTX over RTSP/TCP (-c:v copy, no video transcoding).
	// When TV audio sync is active, publish dual RTSP outputs: Opus on /airtv (WebRTC)
	// and AAC on /airtv_hls (broad fMP4 HLS compatibility).
	publishURL := (&url.URL{
		Scheme: "rtsp",
		User:   url.UserPassword(pubUser, pubPass),
		Host:   rtspAddr,
		Path:   "/" + MediaMTXStreamPath,
	}).String()

	var (
		ffmpegArgs []string
		ffGroup    *stdinGroup
		ffStdin    io.WriteCloser
		ffAudioIn  io.WriteCloser
	)
	if hasAudio {
		hlsPublishURL := (&url.URL{
			Scheme: "rtsp",
			User:   url.UserPassword(pubUser, pubPass),
			Host:   rtspAddr,
			Path:   "/" + MediaMTXHLSStreamPath,
		}).String()
		ffmpegArgs, err = stream.FFmpegAVArgs(publishURL, hlsPublishURL)
		if err != nil {
			return fmt.Errorf("build ffmpeg av args: %w", err)
		}
		ffGroup, ffStdin, ffAudioIn, err = startGroupWithPipes(streamCtx, b.deps.FFmpeg, ffmpegArgs, nil, ffLogW, ffLogW)
		if err != nil {
			return fmt.Errorf("start ffmpeg av: %w", err)
		}
	} else {
		ffmpegArgs, err = stream.FFmpegArgs(publishURL, "rtsp")
		if err != nil {
			return fmt.Errorf("build ffmpeg args: %w", err)
		}
		ffGroup, ffStdin, err = startGroupWithStdin(streamCtx, b.deps.FFmpeg, ffmpegArgs, nil, ffLogW, ffLogW)
		if err != nil {
			return fmt.Errorf("start ffmpeg: %w", err)
		}
	}

	b.mu.Lock()
	if streamCtx.Err() != nil {
		b.mu.Unlock()
		_ = ffStdin.Close()
		if ffAudioIn != nil {
			_ = ffAudioIn.Close()
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		_ = ffGroup.Stop(stopCtx)
		cancel()
		return streamCtx.Err()
	}
	b.ffmpegGroup = ffGroup
	b.ffmpegStdin = ffStdin
	b.ffmpegAudioIn = ffAudioIn
	b.whepProxy = whepProxy
	b.hlsProxy = hlsProxy
	b.streamLive = false
	b.mu.Unlock()

	if hasAudio && ffAudioIn != nil {
		go func() {
			defer func() {
				_ = ffAudioIn.Close()
				_ = audioConn.Close()
			}()
			if _, copyErr := io.Copy(ffAudioIn, audioConn); copyErr != nil && streamCtx.Err() == nil {
				b.log.Info("audio pipe ended", "component", "capture", "error", copyErr)
			}
		}()
	}

	publishErrCh := make(chan error, 1)
	publishDone = make(chan struct{})
	go func() {
		defer close(publishDone)
		publishErrCh <- b.waitStreamPublished(streamCtx, rtspPort, readUser, readPass)
	}()

	var (
		curW  int
		curH  int
		meter bitrateMeter
	)

	onBytes := func(n int) {
		now := time.Now()
		kbps := meter.Add(n, now)
		if onMetrics != nil {
			onMetrics(pipeline.StreamMetrics{
				ActualWidth:       curW,
				ActualHeight:      curH,
				SourceBitrateKbps: kbps,
				AudioActive:       hasAudio,
				LastFrameAt:       now,
			})
		}
	}

	onSPS := func(w, h int) {
		if curW == 0 && curH == 0 {
			curW = w
			curH = h
			if onMetrics != nil {
				onMetrics(pipeline.StreamMetrics{
					ActualWidth:       w,
					ActualHeight:      h,
					SourceBitrateKbps: meter.CurrentKbps(),
					AudioActive:       hasAudio,
					LastFrameAt:       time.Now(),
				})
			}
			return
		}
		if w != curW || h != curH {
			curW = w
			curH = h
			if onResolutionChange != nil {
				onResolutionChange()
			}
		}
	}

	proxy := capture.NewProxy(firstChunk, raw, ffStdin, onBytes, onSPS)
	proxyErrCh := make(chan error, 1)
	go func() {
		proxyErrCh <- proxy.Run(streamCtx)
	}()

	var retErr error
	for retErr == nil {
		select {
		case publishErr := <-publishErrCh:
			if publishErr == nil && ctx.Err() == nil {
				if onReady != nil {
					onReady()
				}
				publishErrCh = nil
				continue
			}
			streamCancel()
			_ = ffStdin.Close()
			<-proxyErrCh
			if ctx.Err() != nil {
				retErr = ctx.Err()
			} else {
				retErr = fmt.Errorf("stream publish failed: %w", publishErr)
			}
		case err := <-proxyErrCh:
			if ctx.Err() != nil {
				retErr = ctx.Err()
			} else if err != nil {
				retErr = fmt.Errorf("capture proxy stopped: %w", err)
			} else {
				retErr = errors.New("capture stream ended")
			}
		case <-ffGroup.Done():
			streamCancel()
			_ = ffStdin.Close()
			<-proxyErrCh
			ffLogW.Flush()
			if ctx.Err() != nil {
				retErr = ctx.Err()
			} else if err := ffGroup.Err(); err != nil {
				if detail := ffLogW.LastLine(); detail != "" {
					retErr = fmt.Errorf("ffmpeg exited: %w (%s)", err, detail)
				} else {
					retErr = fmt.Errorf("ffmpeg exited: %w", err)
				}
			} else {
				retErr = errors.New("ffmpeg exited unexpectedly")
			}
		case <-mtxGroup.Done():
			streamCancel()
			_ = ffStdin.Close()
			<-proxyErrCh
			mtxLogW.Flush()
			if ctx.Err() != nil {
				retErr = ctx.Err()
			} else if err := mtxGroup.Err(); err != nil {
				if detail := mtxLogW.LastLine(); detail != "" {
					retErr = fmt.Errorf("mediamtx exited: %w (%s)", err, detail)
				} else {
					retErr = fmt.Errorf("mediamtx exited: %w", err)
				}
			} else {
				retErr = errors.New("mediamtx exited unexpectedly")
			}
		case <-ctx.Done():
			streamCancel()
			_ = ffStdin.Close()
			<-proxyErrCh
			retErr = ctx.Err()
		}
	}

	return retErr
}

// Stop terminates any running proxy, FFmpeg, MediaMTX, and adb shell process groups,
// removes the active adb forward, deletes the temporary MediaMTX config, and clears
// the HTTP reverse proxy handlers. Stop is safe to call repeatedly.
func (b *RealBackend) Stop(ctx context.Context) error {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
	}

	b.mu.Lock()
	streamCancel := b.streamCancel
	rawConn := b.rawConn
	audioConn := b.audioConn
	ffStdin := b.ffmpegStdin
	ffAudioIn := b.ffmpegAudioIn
	ffGroup := b.ffmpegGroup
	mtxGroup := b.mtxGroup
	mtxConfigPath := b.mtxConfigPath
	shellCancel := b.shellCancel
	shellProc := b.shellProc
	serial := b.serial
	localPort := b.localPort

	b.streamCancel = nil
	b.rawConn = nil
	b.audioConn = nil
	b.audioActive = false
	b.ffmpegStdin = nil
	b.ffmpegAudioIn = nil
	b.ffmpegGroup = nil
	b.mtxGroup = nil
	b.mtxConfigPath = ""
	b.shellCancel = nil
	b.shellProc = nil
	b.serial = ""
	b.localPort = 0
	b.whepProxy = nil
	b.hlsProxy = nil
	b.streamLive = false
	b.mu.Unlock()

	if streamCancel != nil {
		streamCancel()
	}
	if rawConn != nil {
		_ = rawConn.Close()
	}
	if audioConn != nil {
		_ = audioConn.Close()
	}
	if ffStdin != nil {
		_ = ffStdin.Close()
	}
	if ffAudioIn != nil {
		_ = ffAudioIn.Close()
	}

	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if ffGroup != nil {
		recordErr(ffGroup.Stop(ctx))
	}
	if mtxGroup != nil {
		recordErr(mtxGroup.Stop(ctx))
	}
	if mtxConfigPath != "" {
		if err := os.Remove(mtxConfigPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			recordErr(err)
		}
	}
	if shellCancel != nil {
		shellCancel()
	}
	if shellProc != nil {
		recordErr(shellProc.Stop(ctx))
	}
	if serial != "" && localPort > 0 {
		_ = b.adb.RemoveForward(ctx, serial, localPort)
	}

	return firstErr
}

// Close stops any active capture pipeline and shuts down AIR_TV's dedicated ADB server.
func (b *RealBackend) Close(ctx context.Context) error {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
	}
	stopErr := b.Stop(ctx)
	adbErr := b.adb.Close(ctx)
	if stopErr != nil {
		return stopErr
	}
	return adbErr
}

func (b *RealBackend) stopStreamResources() {
	b.mu.Lock()
	ffStdin := b.ffmpegStdin
	ffAudioIn := b.ffmpegAudioIn
	audioConn := b.audioConn
	ffGroup := b.ffmpegGroup
	mtxGroup := b.mtxGroup
	mtxConfigPath := b.mtxConfigPath
	b.streamCancel = nil
	b.ffmpegStdin = nil
	b.ffmpegAudioIn = nil
	b.audioConn = nil
	b.audioActive = false
	b.ffmpegGroup = nil
	b.mtxGroup = nil
	b.mtxConfigPath = ""
	b.whepProxy = nil
	b.hlsProxy = nil
	b.streamLive = false
	b.mu.Unlock()

	if ffStdin != nil {
		_ = ffStdin.Close()
	}
	if ffAudioIn != nil {
		_ = ffAudioIn.Close()
	}
	if audioConn != nil {
		_ = audioConn.Close()
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()

	if ffGroup != nil {
		_ = ffGroup.Stop(stopCtx)
	}
	if mtxGroup != nil {
		_ = mtxGroup.Stop(stopCtx)
	}
	if mtxConfigPath != "" {
		_ = os.Remove(mtxConfigPath)
	}
}

// waitStreamPublished polls MediaMTX until the stream path is live, then marks the
// backend ready. It gives up after streamPublishTimeout or when the stream context
// ends; a stale-ready flag would only hide a genuine failure from the watchdog.
func (b *RealBackend) waitStreamPublished(ctx context.Context, rtspPort int, user, pass string) error {
	addr := fmt.Sprintf("127.0.0.1:%d", rtspPort)
	timeout := b.streamPublishTimeout
	if timeout <= 0 {
		timeout = streamPublishTimeout
	}
	poll := b.streamPublishPoll
	if poll <= 0 {
		poll = streamPublishPoll
	}
	deadline := time.Now().Add(timeout)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if rtspPathLive(ctx, addr, MediaMTXStreamPath, user, pass) {
			if err := ctx.Err(); err != nil {
				return err
			}
			b.mu.Lock()
			if err := ctx.Err(); err != nil {
				b.mu.Unlock()
				return err
			}
			b.streamLive = true
			b.mu.Unlock()
			return nil
		}
		if time.Now().After(deadline) {
			b.log.Warn("stream path did not become live in time", "component", "stream", "timeout", timeout.String())
			return fmt.Errorf("stream path did not become live within %s: %w", timeout, context.DeadlineExceeded)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// rtspPathLive sends one RTSP DESCRIBE and reports whether MediaMTX answers 200,
// which it only does once a publisher exists for that path (404 until then).
func rtspPathLive(ctx context.Context, addr, path, user, pass string) bool {
	dialer := net.Dialer{Timeout: 800 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false
	}
	defer conn.Close()
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.Close()
	})
	defer stopCancel()

	_ = conn.SetDeadline(time.Now().Add(800 * time.Millisecond))
	auth := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
	request := fmt.Sprintf(
		"DESCRIBE rtsp://%s/%s RTSP/1.0\r\nCSeq: 1\r\nAccept: application/sdp\r\nAuthorization: Basic %s\r\n\r\n",
		addr, path, auth,
	)
	if _, err := conn.Write([]byte(request)); err != nil {
		return false
	}

	buf := make([]byte, 128)
	n, _ := conn.Read(buf)
	return strings.HasPrefix(string(buf[:n]), "RTSP/1.0 200")
}

func allocateLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func allocateDistinctLoopbackPorts(count int) ([]int, error) {
	listeners := make([]net.Listener, 0, count)
	ports := make([]int, 0, count)
	defer func() {
		for _, ln := range listeners {
			_ = ln.Close()
		}
	}()

	for i := 0; i < count; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		listeners = append(listeners, ln)
		ports = append(ports, ln.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

func randomHex(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random bytes: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func randomPrefixedHex(prefix string, numBytes int) (string, error) {
	h, err := randomHex(numBytes)
	if err != nil {
		return "", err
	}
	return prefix + h, nil
}

func writeSecretFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = f.Close()
			_ = os.Remove(path)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func waitTCPReady(ctx context.Context, addr string, procDone <-chan struct{}, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(mediamtxReadyPoll)
	defer ticker.Stop()

	dialer := &net.Dialer{Timeout: 200 * time.Millisecond}
	for {
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			_ = conn.Close()
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-procDone:
			return errors.New("process exited before listening")
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for %s", addr)
		case <-ticker.C:
		}
	}
}

type tailLineCapture struct {
	mu   sync.Mutex
	last string
}

func (t *tailLineCapture) Set(line string) {
	if t == nil || line == "" {
		return
	}
	if len(line) > 200 {
		line = line[:200] + "..."
	}
	t.mu.Lock()
	t.last = line
	t.mu.Unlock()
}

func (t *tailLineCapture) Last() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.last
}

func drainReaderToLog(rc io.ReadCloser, log *slog.Logger, component string, level slog.Level, tail *tailLineCapture) {
	if rc == nil {
		return
	}
	defer rc.Close()

	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, maxLogLineBytes), maxLogLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		tail.Set(line)
		log.Log(context.Background(), level, line, "component", component)
	}
}

type logLineWriter struct {
	mu        sync.Mutex
	log       *slog.Logger
	component string
	level     slog.Level
	secrets   []string
	buf       bytes.Buffer
	lastLine  string
}

func newLogLineWriter(log *slog.Logger, component string, level slog.Level, secrets []string) *logLineWriter {
	return &logLineWriter{
		log:       log,
		component: component,
		level:     level,
		secrets:   secrets,
	}
}

func (w *logLineWriter) LastLine() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastLine
}

func (w *logLineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	for _, b := range p {
		if b == '\n' {
			w.emitLocked()
			continue
		}
		if w.buf.Len() < maxLogLineBytes {
			w.buf.WriteByte(b)
		}
	}
	return len(p), nil
}

func (w *logLineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.emitLocked()
}

func (w *logLineWriter) emitLocked() {
	line := strings.TrimSpace(w.buf.String())
	w.buf.Reset()
	if line == "" {
		return
	}
	for _, s := range w.secrets {
		if s != "" {
			line = strings.ReplaceAll(line, s, "[REDACTED]")
		}
	}
	if len(line) > 200 {
		w.lastLine = line[:200] + "..."
	} else {
		w.lastLine = line
	}
	w.log.Log(context.Background(), w.level, line, "component", w.component)
}

// stdinGroup runs a child process in its own Unix process group with a writable stdin pipe.
type stdinGroup struct {
	pgid int
	done chan struct{}

	stopMu  sync.Mutex
	mu      sync.Mutex
	err     error
	cleaned bool
}

func startGroupWithStdin(ctx context.Context, name string, args []string, env []string, out, errW io.Writer) (*stdinGroup, io.WriteCloser, error) {
	g, stdinW, _, err := startGroupWithPipesInternal(ctx, name, args, env, out, errW, false)
	return g, stdinW, err
}

// startGroupWithPipes starts a child process group with a writable stdin pipe (pipe:0)
// and an extra writable pipe passed on file descriptor 3 (pipe:3) for raw PCM audio.
func startGroupWithPipes(ctx context.Context, name string, args []string, env []string, out, errW io.Writer) (*stdinGroup, io.WriteCloser, io.WriteCloser, error) {
	return startGroupWithPipesInternal(ctx, name, args, env, out, errW, true)
}

func startGroupWithPipesInternal(ctx context.Context, name string, args []string, env []string, out, errW io.Writer, extraAudioPipe bool) (*stdinGroup, io.WriteCloser, io.WriteCloser, error) {
	if name == "" {
		return nil, nil, nil, errors.New("command name is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create stdin pipe: %w", err)
	}

	var audioR, audioW *os.File
	if extraAudioPipe {
		audioR, audioW, err = os.Pipe()
		if err != nil {
			_ = stdinR.Close()
			_ = stdinW.Close()
			return nil, nil, nil, fmt.Errorf("create audio pipe: %w", err)
		}
	}

	cmd := exec.Command(name, args...)
	if env != nil {
		cmd.Env = env
	}
	cmd.Stdin = stdinR
	if audioR != nil {
		cmd.ExtraFiles = []*os.File{audioR}
	}
	cmd.Stdout = out
	cmd.Stderr = errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		if audioR != nil {
			_ = audioR.Close()
			_ = audioW.Close()
		}
		return nil, nil, nil, fmt.Errorf("start %s: %w", name, err)
	}
	// Close parent copies of read ends so child observes EOF when parent closes write ends.
	_ = stdinR.Close()
	if audioR != nil {
		_ = audioR.Close()
	}

	g := &stdinGroup{
		pgid: cmd.Process.Pid,
		done: make(chan struct{}),
	}

	go func() {
		waitErr := cmd.Wait()
		g.mu.Lock()
		g.err = waitErr
		g.mu.Unlock()
		close(g.done)
	}()

	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = g.Stop(context.Background())
			case <-g.done:
			}
		}()
	}

	return g, stdinW, audioW, nil
}

// bitrateMeter computes a lightweight rolling 1-second source bitrate in kbps.
type bitrateMeter struct {
	mu          sync.Mutex
	windowStart time.Time
	windowBytes int64
	lastKbps    int
}

func (m *bitrateMeter) Add(n int, now time.Time) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.windowStart.IsZero() {
		m.windowStart = now
	}
	m.windowBytes += int64(n)
	elapsed := now.Sub(m.windowStart)
	if elapsed >= time.Second {
		m.lastKbps = int(float64(m.windowBytes*8) / elapsed.Seconds() / 1000.0)
		m.windowStart = now
		m.windowBytes = 0
	} else if m.lastKbps == 0 && elapsed >= 250*time.Millisecond {
		m.lastKbps = int(float64(m.windowBytes*8) / elapsed.Seconds() / 1000.0)
	}
	return m.lastKbps
}

func (m *bitrateMeter) CurrentKbps() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastKbps
}

func (g *stdinGroup) Done() <-chan struct{} {
	return g.done
}

func (g *stdinGroup) Err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

func (g *stdinGroup) Stop(ctx context.Context) error {
	if g == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	g.stopMu.Lock()
	defer g.stopMu.Unlock()

	g.mu.Lock()
	if g.cleaned {
		g.mu.Unlock()
		return nil
	}
	g.mu.Unlock()

	if ctx.Err() == nil {
		if err := syscall.Kill(-g.pgid, syscall.SIGTERM); err != nil && errors.Is(err, syscall.ESRCH) {
			<-g.done
			g.markCleaned()
			return nil
		}

		grace := cleanupTimeout
		if deadline, ok := ctx.Deadline(); ok {
			if rem := time.Until(deadline); rem < grace {
				grace = rem
			}
		}
		if grace < 0 {
			grace = 0
		}

		timer := time.NewTimer(grace)
		select {
		case <-g.done:
			timer.Stop()
			g.markCleaned()
			return nil
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}

	_ = syscall.Kill(-g.pgid, syscall.SIGKILL)
	killTimer := time.NewTimer(2 * time.Second)
	defer killTimer.Stop()
	select {
	case <-g.done:
		g.markCleaned()
		return nil
	case <-killTimer.C:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("process group %d did not exit after SIGKILL", g.pgid)
	}
}

func (g *stdinGroup) markCleaned() {
	g.mu.Lock()
	g.cleaned = true
	g.mu.Unlock()
}
