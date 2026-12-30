package app

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// portOf extracts the TCP port from a "host:port" listener address.
func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split %q: %v", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatalf("port %q: %v", portStr, err)
	}
	return port
}

// fakeRTSP is a minimal RTSP responder: it records the DESCRIBE request and answers
// with a configurable status line, standing in for MediaMTX's stream path state.
type fakeRTSP struct {
	ln       net.Listener
	mu       sync.Mutex
	statuses []string
	requests []string
	seen     int
}

func newFakeRTSP(t *testing.T, statuses ...string) *fakeRTSP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeRTSP{ln: ln, statuses: statuses}
	go f.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

func (f *fakeRTSP) addr() string { return f.ln.Addr().String() }

func (f *fakeRTSP) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			reader := bufio.NewReader(c)
			var request strings.Builder
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					break
				}
				request.WriteString(line)
				if strings.TrimSpace(line) == "" {
					break
				}
			}

			f.mu.Lock()
			f.requests = append(f.requests, request.String())
			idx := f.seen
			if idx >= len(f.statuses) {
				idx = len(f.statuses) - 1
			}
			status := "404 Not Found"
			if idx >= 0 {
				status = f.statuses[idx]
			}
			f.seen++
			f.mu.Unlock()

			fmt.Fprintf(c, "RTSP/1.0 %s\r\nCSeq: 1\r\nServer: fake\r\n\r\n", status)
		}(conn)
	}
}

func (f *fakeRTSP) lastRequest() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return ""
	}
	return f.requests[len(f.requests)-1]
}

func TestRTSPPathLiveDetectsPublishedStream(t *testing.T) {
	live := newFakeRTSP(t, "200 OK")
	if !rtspPathLive(context.Background(), live.addr(), MediaMTXStreamPath, "reader", "secret") {
		t.Fatal("expected 200 OK to be reported live")
	}

	req := live.lastRequest()
	if !strings.HasPrefix(req, "DESCRIBE rtsp://") {
		t.Errorf("request should be a DESCRIBE, got %q", req)
	}
	if !strings.Contains(req, "/airtv ") {
		t.Errorf("request should target the stream path, got %q", req)
	}
	wantAuth := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("reader:secret"))
	if !strings.Contains(req, wantAuth) {
		t.Errorf("request should carry basic auth %q, got %q", wantAuth, req)
	}
}

func TestRTSPPathLiveTreats404AsNotPublished(t *testing.T) {
	// MediaMTX answers 404 for a path with no publisher yet; that must not be ready.
	missing := newFakeRTSP(t, "404 Not Found")
	if rtspPathLive(context.Background(), missing.addr(), MediaMTXStreamPath, "reader", "secret") {
		t.Fatal("404 must be reported as not live")
	}

	unauthorized := newFakeRTSP(t, "401 Unauthorized")
	if rtspPathLive(context.Background(), unauthorized.addr(), MediaMTXStreamPath, "reader", "wrong") {
		t.Fatal("401 must be reported as not live")
	}
}

func TestRTSPPathLiveFailsClosedOnConnectionErrors(t *testing.T) {
	// A closed port is the state during MediaMTX startup: not live, no panic.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	if rtspPathLive(context.Background(), addr, MediaMTXStreamPath, "reader", "secret") {
		t.Fatal("closed port must not report live")
	}

	// A cancelled context must also return promptly without reporting live.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rtspPathLive(ctx, addr, MediaMTXStreamPath, "reader", "secret") {
		t.Fatal("cancelled context must not report live")
	}
}

func TestRTSPPathLiveIgnoresSlowPeer(t *testing.T) {
	// A peer that accepts but never answers must not hang the readiness probe: the
	// read deadline bounds it and the result is "not live".
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		time.Sleep(5 * time.Second)
		_ = conn.Close()
	}()

	start := time.Now()
	if rtspPathLive(context.Background(), ln.Addr().String(), MediaMTXStreamPath, "reader", "secret") {
		t.Fatal("silent peer must not report live")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("probe waited %v, want it bounded by the read deadline", elapsed)
	}
}

func TestWaitStreamPublishedMarksLiveWhenPublisherAppears(t *testing.T) {
	// 404 twice, then 200: mirrors FFmpeg connecting shortly after MediaMTX starts.
	rtsp := newFakeRTSP(t, "404 Not Found", "404 Not Found", "200 OK")
	backend := &RealBackend{log: discardLogger(), whepProxy: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	if backend.StreamReady() {
		t.Fatal("backend must not report ready before the probe runs")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	backend.waitStreamPublished(ctx, portOf(t, rtsp.addr()), "reader", "secret")

	if !backend.StreamReady() {
		t.Fatal("expected StreamReady once the path answered 200")
	}
}

func TestWaitStreamPublishedStopsOnContextCancel(t *testing.T) {
	// Never becomes live; the probe must return when the stream context ends.
	rtsp := newFakeRTSP(t, "404 Not Found")
	backend := &RealBackend{log: discardLogger()}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		backend.waitStreamPublished(ctx, portOf(t, rtsp.addr()), "reader", "secret")
		close(done)
	}()

	time.Sleep(200 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("waitStreamPublished did not return after context cancellation")
	}
	if backend.StreamReady() {
		t.Fatal("cancelled probe must leave the backend not ready")
	}
}

func TestStreamReadyRequiresProxyInstalled(t *testing.T) {
	// Even if a stale live flag were set, readiness needs an installed proxy so the
	// status endpoint never advertises a stream the UI cannot reach.
	backend := &RealBackend{log: discardLogger()}
	backend.streamLive = true
	if backend.StreamReady() {
		t.Fatal("StreamReady must be false without a WHEP proxy")
	}
}

func TestBuildCaptureAttemptsOrder(t *testing.T) {
	got := buildCaptureAttempts(true, config.BitrateModeVBR)
	want := []captureAttemptSpec{
		{audio: true, bitrateMode: "vbr"},
		{audio: true, bitrateMode: "default"},
		{audio: false, bitrateMode: "vbr"},
		{audio: false, bitrateMode: "default"},
	}
	if len(got) != len(want) {
		t.Fatalf("len(attempts) = %d, want %d (%+v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("attempt[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}

	plain := buildCaptureAttempts(false, config.BitrateModeDefault)
	if len(plain) != 1 || plain[0] != (captureAttemptSpec{audio: false, bitrateMode: "default"}) {
		t.Fatalf("unexpected plain attempts: %+v", plain)
	}
}

func TestBitrateMeterMeasuresKbps(t *testing.T) {
	var m bitrateMeter
	t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	if got := m.Add(100_000, t0); got != 0 {
		t.Fatalf("initial sample kbps = %d, want 0", got)
	}
	// 500,000 bytes over 1 second = 4,000 kbps (4 Mbps).
	got := m.Add(400_000, t0.Add(time.Second))
	if got != 4000 {
		t.Fatalf("1s window kbps = %d, want 4000", got)
	}
	if m.CurrentKbps() != 4000 {
		t.Fatalf("CurrentKbps = %d, want 4000", m.CurrentKbps())
	}
}

type fakeShellProc struct {
	waitCh chan error
	closed atomic.Bool
}

func newFakeShellProc() *fakeShellProc {
	return &fakeShellProc{waitCh: make(chan error, 1)}
}

func (p *fakeShellProc) Stdout() io.ReadCloser { return io.NopCloser(strings.NewReader("")) }
func (p *fakeShellProc) Stderr() io.ReadCloser { return io.NopCloser(strings.NewReader("")) }
func (p *fakeShellProc) Wait() error           { return <-p.waitCh }
func (p *fakeShellProc) Stop(context.Context) error {
	if p.closed.CompareAndSwap(false, true) {
		p.waitCh <- nil
	}
	return nil
}

type captureFakeADBRunner struct {
	mu         sync.Mutex
	sdkVersion string
	startCalls [][]string
	onStart    func(args []string) (adb.Process, error)
}

func (r *captureFakeADBRunner) Run(_ context.Context, _ []string, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "getprop ro.build.version.sdk") {
		return []byte(r.sdkVersion + "\n"), nil
	}
	return []byte("ok\n"), nil
}

func (r *captureFakeADBRunner) Start(_ context.Context, _ []string, args ...string) (adb.Process, error) {
	r.mu.Lock()
	cp := append([]string(nil), args...)
	r.startCalls = append(r.startCalls, cp)
	fn := r.onStart
	r.mu.Unlock()
	if fn != nil {
		return fn(cp)
	}
	return newFakeShellProc(), nil
}

func TestStartCaptureSilentlySkipsAudioOnLowAndroidVersion(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	port := portOf(t, ln.Addr().String())

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x64})
		time.Sleep(500 * time.Millisecond)
	}()

	runner := &captureFakeADBRunner{sdkVersion: "28"} // Android 9 (< 11)
	p := Paths{AppDest: t.TempDir(), HomeDir: t.TempDir(), TmpDir: t.TempDir()}
	b := newBackendWithRunner(p, discardLogger(), runner, func() (int, error) { return port, nil })

	cfg := config.Default()
	cfg.Device.IP = "192.168.5.20"
	cfg.Capture.AudioEnabled = true

	raw, first, err := b.StartCapture(context.Background(), cfg)
	if err != nil {
		t.Fatalf("expected silent video-only fallback on Android 9, got err: %v", err)
	}
	defer b.Stop(context.Background())
	if raw == nil || len(first) == 0 {
		t.Fatal("expected valid video reader and first chunk")
	}
	if b.AudioActive() {
		t.Fatal("expected AudioActive=false on Android 9")
	}

	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.startCalls) != 1 {
		t.Fatalf("expected 1 start call (direct video-only), got %d", len(runner.startCalls))
	}
	joined := strings.Join(runner.startCalls[0], " ")
	if !strings.Contains(joined, "audio=false") {
		t.Errorf("expected audio=false on Android 9, got args: %s", joined)
	}
}

func TestStartCaptureSilentlyDegradesWhenAudioCaptureFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	port := portOf(t, ln.Addr().String())

	var audioAttemptDone atomic.Bool
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if !audioAttemptDone.Load() {
					// First (audio=true) attempt failed on the device; close immediately if dialed.
					return
				}
				_, _ = c.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x64})
				time.Sleep(500 * time.Millisecond)
			}(conn)
		}
	}()

	runner := &captureFakeADBRunner{
		sdkVersion: "30", // Android 11
		onStart: func(args []string) (adb.Process, error) {
			proc := newFakeShellProc()
			if strings.Contains(strings.Join(args, " "), "audio=true") {
				// Simulate TV ROM rejecting audio capture immediately.
				proc.waitCh <- fmt.Errorf("audio capture unsupported")
			} else {
				audioAttemptDone.Store(true)
			}
			return proc, nil
		},
	}
	p := Paths{AppDest: t.TempDir(), HomeDir: t.TempDir(), TmpDir: t.TempDir()}
	b := newBackendWithRunner(p, discardLogger(), runner, func() (int, error) { return port, nil })

	cfg := config.Default()
	cfg.Device.IP = "192.168.5.20"
	cfg.Capture.AudioEnabled = true

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	raw, first, err := b.StartCapture(ctx, cfg)
	if err != nil {
		t.Fatalf("expected silent fallback when audio fails, got err: %v", err)
	}
	defer b.Stop(context.Background())
	if raw == nil || len(first) == 0 {
		t.Fatal("expected valid fallback video stream")
	}
	if b.AudioActive() {
		t.Fatal("expected AudioActive=false after fallback")
	}
	runner.mu.Lock()
	defer runner.mu.Unlock()
	if len(runner.startCalls) != 2 {
		t.Fatalf("expected 2 start calls (audio then fallback video-only), got %d", len(runner.startCalls))
	}
}

func TestStartCaptureEnablesAudioOnAndroid11(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	port := portOf(t, ln.Addr().String())

	go func() {
		vConn, err := ln.Accept()
		if err != nil {
			return
		}
		defer vConn.Close()
		_, _ = vConn.Write([]byte{0x00}) // dummy byte
		aConn, err := ln.Accept()
		if err != nil {
			return
		}
		defer aConn.Close()
		_, _ = vConn.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x64})
		_, _ = aConn.Write([]byte{0x01, 0x02, 0x03, 0x04})
		time.Sleep(500 * time.Millisecond)
	}()

	runner := &captureFakeADBRunner{sdkVersion: "30"}
	p := Paths{AppDest: t.TempDir(), HomeDir: t.TempDir(), TmpDir: t.TempDir()}
	b := newBackendWithRunner(p, discardLogger(), runner, func() (int, error) { return port, nil })

	cfg := config.Default()
	cfg.Device.IP = "192.168.5.20"
	cfg.Capture.AudioEnabled = true
	cfg.Capture.IFrameInterval = 4
	cfg.Capture.BitrateMode = config.BitrateModeVBR

	raw, first, err := b.StartCapture(context.Background(), cfg)
	if err != nil {
		t.Fatalf("StartCapture with audio on Android 11 failed: %v", err)
	}
	defer b.Stop(context.Background())
	if raw == nil || len(first) == 0 {
		t.Fatal("expected valid video stream")
	}
	if !b.AudioActive() {
		t.Fatal("expected AudioActive=true on Android 11")
	}
}
