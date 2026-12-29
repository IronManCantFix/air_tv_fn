package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/adb"
	"github.com/IronManCantFix/air_tv_fn/internal/config"
)

func TestPathsFromEnvRequiresAll(t *testing.T) {
	baseEnv := map[string]string{
		envAppDest:        "/opt/airtv/app",
		envPkgEtc:         "/opt/airtv/etc",
		envPkgVar:         "/opt/airtv/var",
		envPkgTmp:         "/opt/airtv/tmp",
		envPkgHome:        "/opt/airtv/home",
		envDataSharePaths: "/srv/shares/other:/srv/shares/airtv/screenshots/:/srv/shares/third",
	}

	setAll := func(t *testing.T, omit string) {
		t.Helper()
		for k, v := range baseEnv {
			if k == omit {
				t.Setenv(k, "")
				continue
			}
			t.Setenv(k, v)
		}
	}

	t.Run("all present with colon-separated share paths", func(t *testing.T) {
		setAll(t, "")
		p, err := PathsFromEnv()
		if err != nil {
			t.Fatalf("PathsFromEnv() error = %v", err)
		}

		if p.AppDest != "/opt/airtv/app" {
			t.Errorf("AppDest = %q, want /opt/airtv/app", p.AppDest)
		}
		if p.ConfigDir != "/opt/airtv/etc" {
			t.Errorf("ConfigDir = %q, want /opt/airtv/etc", p.ConfigDir)
		}
		if p.VarDir != "/opt/airtv/var" {
			t.Errorf("VarDir = %q, want /opt/airtv/var", p.VarDir)
		}
		if p.TmpDir != "/opt/airtv/tmp" {
			t.Errorf("TmpDir = %q, want /opt/airtv/tmp", p.TmpDir)
		}
		if p.HomeDir != "/opt/airtv/home" {
			t.Errorf("HomeDir = %q, want /opt/airtv/home", p.HomeDir)
		}
		if p.ScreenshotsDir != "/srv/shares/airtv/screenshots" {
			t.Errorf("ScreenshotsDir = %q, want /srv/shares/airtv/screenshots", p.ScreenshotsDir)
		}

		deps := p.DependencyPaths()
		if deps.ADB != "/opt/airtv/app/bin/adb" {
			t.Errorf("deps.ADB = %q", deps.ADB)
		}
		if deps.FFmpeg != "/opt/airtv/app/bin/ffmpeg" {
			t.Errorf("deps.FFmpeg = %q", deps.FFmpeg)
		}
		if deps.MediaMTX != "/opt/airtv/app/bin/mediamtx" {
			t.Errorf("deps.MediaMTX = %q", deps.MediaMTX)
		}
		if deps.ScrcpyServer != "/opt/airtv/app/share/scrcpy-server.jar" {
			t.Errorf("deps.ScrcpyServer = %q", deps.ScrcpyServer)
		}

		if p.ConfigPath() != "/opt/airtv/etc/config.json" {
			t.Errorf("ConfigPath() = %q", p.ConfigPath())
		}
		if p.HATokenPath() != "/opt/airtv/etc/ha-token" {
			t.Errorf("HATokenPath() = %q", p.HATokenPath())
		}
		if p.StatePath() != "/opt/airtv/var/state.json" {
			t.Errorf("StatePath() = %q", p.StatePath())
		}
		if p.LogDir() != "/opt/airtv/var/logs" {
			t.Errorf("LogDir() = %q", p.LogDir())
		}
		if p.SocketPath() != "/opt/airtv/app/airtv.sock" {
			t.Errorf("SocketPath() = %q", p.SocketPath())
		}

		for _, s := range []string{
			p.AppDest, p.ConfigDir, p.VarDir, p.TmpDir, p.HomeDir, p.ScreenshotsDir,
			p.ConfigPath(), p.HATokenPath(), p.StatePath(), p.LogDir(), p.SocketPath(),
		} {
			if strings.Contains(s, "/vol") {
				t.Errorf("path %q must not contain hardcoded /vol prefix", s)
			}
		}
	})

	t.Run("share paths fallback joins first share path", func(t *testing.T) {
		setAll(t, "")
		t.Setenv(envDataSharePaths, "/srv/share-a:/srv/share-b")
		p, err := PathsFromEnv()
		if err != nil {
			t.Fatalf("PathsFromEnv() error = %v", err)
		}
		if p.ScreenshotsDir != "/srv/share-a/airtv/screenshots" {
			t.Errorf("ScreenshotsDir = %q, want /srv/share-a/airtv/screenshots", p.ScreenshotsDir)
		}
		if strings.Contains(p.ScreenshotsDir, "/vol") {
			t.Errorf("ScreenshotsDir %q must not contain /vol", p.ScreenshotsDir)
		}
	})

	for _, envKey := range []string{
		envAppDest,
		envPkgEtc,
		envPkgVar,
		envPkgTmp,
		envPkgHome,
		envDataSharePaths,
	} {
		t.Run("missing "+envKey, func(t *testing.T) {
			setAll(t, envKey)
			_, err := PathsFromEnv()
			if err == nil {
				t.Fatalf("expected error when %s is missing", envKey)
			}
			if !strings.Contains(err.Error(), envKey) {
				t.Errorf("error %q does not name missing variable %s", err.Error(), envKey)
			}
		})
	}
}

func TestNewBackend(t *testing.T) {
	createDeps := func(t *testing.T, skip string) Paths {
		t.Helper()
		root := t.TempDir()
		p := Paths{
			AppDest:        filepath.Join(root, "app"),
			ConfigDir:      filepath.Join(root, "etc"),
			VarDir:         filepath.Join(root, "var"),
			TmpDir:         filepath.Join(root, "tmp"),
			HomeDir:        filepath.Join(root, "home"),
			ScreenshotsDir: filepath.Join(root, "shares", "airtv", "screenshots"),
		}
		if err := os.MkdirAll(filepath.Join(p.AppDest, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(p.AppDest, "share"), 0o755); err != nil {
			t.Fatal(err)
		}

		deps := p.DependencyPaths()
		files := []struct {
			name string
			path string
			perm os.FileMode
		}{
			{"adb", deps.ADB, 0o755},
			{"ffmpeg", deps.FFmpeg, 0o755},
			{"mediamtx", deps.MediaMTX, 0o755},
			{"scrcpy-server.jar", deps.ScrcpyServer, 0o644},
		}
		for _, f := range files {
			if f.name == skip {
				continue
			}
			if err := os.WriteFile(f.path, []byte("stub"), f.perm); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	for _, missing := range []string{"adb", "ffmpeg", "mediamtx", "scrcpy-server.jar"} {
		t.Run("missing "+missing, func(t *testing.T) {
			p := createDeps(t, missing)
			b, err := NewBackend(p, nil)
			if err == nil {
				t.Fatalf("expected error when %s is missing", missing)
			}
			if b != nil {
				t.Fatalf("expected nil backend on error")
			}
			if !strings.Contains(err.Error(), missing) {
				t.Errorf("error %q does not mention missing component %q", err.Error(), missing)
			}
		})
	}

	t.Run("all dependencies present", func(t *testing.T) {
		p := createDeps(t, "")
		b, err := NewBackend(p, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatalf("NewBackend() error = %v", err)
		}
		if b == nil || b.ADB() == nil {
			t.Fatalf("expected non-nil RealBackend and ADB manager")
		}
	})
}

type recordedCall struct {
	kind string
	args []string
}

type fakeADBProcess struct {
	stdout io.ReadCloser
	stderr io.ReadCloser
	done   chan struct{}

	stopOnce sync.Once
	stopped  bool
	mu       sync.Mutex
}

func newFakeADBProcess(stdoutText, stderrText string) *fakeADBProcess {
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	done := make(chan struct{})

	go func() {
		_, _ = io.WriteString(outW, stdoutText)
		<-done
		_ = outW.Close()
	}()
	go func() {
		_, _ = io.WriteString(errW, stderrText)
		<-done
		_ = errW.Close()
	}()

	return &fakeADBProcess{
		stdout: outR,
		stderr: errR,
		done:   done,
	}
}

func (p *fakeADBProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *fakeADBProcess) Stderr() io.ReadCloser { return p.stderr }
func (p *fakeADBProcess) Wait() error {
	<-p.done
	return nil
}
func (p *fakeADBProcess) Stop(context.Context) error {
	p.stopOnce.Do(func() {
		p.mu.Lock()
		p.stopped = true
		p.mu.Unlock()
		close(p.done)
	})
	return nil
}
func (p *fakeADBProcess) isStopped() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped
}

type fakeADBRunner struct {
	mu      sync.Mutex
	calls   []recordedCall
	proc    *fakeADBProcess
	onStart func(args []string)
}

func (r *fakeADBRunner) Run(_ context.Context, _ []string, args ...string) ([]byte, error) {
	cp := append([]string(nil), args...)
	r.mu.Lock()
	r.calls = append(r.calls, recordedCall{kind: "run", args: cp})
	r.mu.Unlock()
	return []byte("ok\n"), nil
}

func (r *fakeADBRunner) Start(_ context.Context, _ []string, args ...string) (adb.Process, error) {
	cp := append([]string(nil), args...)
	r.mu.Lock()
	r.calls = append(r.calls, recordedCall{kind: "start", args: cp})
	proc := r.proc
	onStart := r.onStart
	r.mu.Unlock()
	if onStart != nil {
		onStart(cp)
	}
	if proc == nil {
		return nil, errors.New("no fake process configured")
	}
	return proc, nil
}

func (r *fakeADBRunner) recorded() []recordedCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]recordedCall, len(r.calls))
	copy(out, r.calls)
	return out
}

func TestStartCaptureUsesTCPDialNotShellStdout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer ln.Close()
	tcpPort := ln.Addr().(*net.TCPAddr).Port

	// Distinct raw Annex B H.264 payload sent only over the TCP socket.
	wantH264 := []byte{
		0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0x00, 0x1e,
		0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80,
		0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84, 0x21,
	}
	shellStdoutText := "THIS_IS_ADB_SHELL_STDOUT_NOT_VIDEO\n"

	serverReady := make(chan struct{})
	go func() {
		// Simulate adb forward accepting before scrcpy-server listens (immediate EOF).
		if c1, err := ln.Accept(); err == nil {
			_ = c1.Close()
		}
		<-serverReady
		if c2, err := ln.Accept(); err == nil {
			_, _ = c2.Write(wantH264)
			_ = c2.Close()
		}
	}()

	proc := newFakeADBProcess(shellStdoutText, "scrcpy stderr diagnostic\n")
	runner := &fakeADBRunner{
		proc: proc,
		onStart: func(_ []string) {
			close(serverReady)
		},
	}

	root := t.TempDir()
	p := Paths{
		AppDest:        filepath.Join(root, "app"),
		ConfigDir:      filepath.Join(root, "etc"),
		VarDir:         filepath.Join(root, "var"),
		TmpDir:         filepath.Join(root, "tmp"),
		HomeDir:        filepath.Join(root, "home"),
		ScreenshotsDir: filepath.Join(root, "shares", "airtv", "screenshots"),
	}

	b := newBackendWithRunner(p, slog.New(slog.NewTextHandler(io.Discard, nil)), runner, func() (int, error) {
		return tcpPort, nil
	})

	cfg := config.Default()
	cfg.Device.IP = "192.168.1.50"
	cfg.Device.ADBPort = 5555

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	raw, firstChunk, err := b.StartCapture(ctx, cfg)
	if err != nil {
		t.Fatalf("StartCapture() error = %v", err)
	}
	defer func() {
		_ = b.Stop(context.Background())
	}()

	rest, err := io.ReadAll(raw)
	if err != nil {
		t.Fatalf("ReadAll(raw) error = %v", err)
	}
	_ = raw.Close()

	gotStream := append(append([]byte(nil), firstChunk...), rest...)
	if !bytes.Equal(gotStream, wantH264) {
		t.Fatalf("stream bytes = %x (%q), want TCP H.264 bytes %x", gotStream, string(gotStream), wantH264)
	}
	if bytes.Contains(gotStream, []byte("ADB_SHELL_STDOUT")) {
		t.Fatalf("StartCapture leaked adb shell stdout into video stream")
	}

	calls := runner.recorded()
	var (
		sawPush     bool
		sawForward  bool
		forwardSCID string
		shellArgs   []string
	)
	for _, c := range calls {
		joined := strings.Join(c.args, " ")
		if c.kind == "run" && strings.Contains(joined, " push ") {
			sawPush = true
			if !strings.Contains(joined, "scrcpy-server.jar") || !strings.Contains(joined, remoteScrcpyJarPath) {
				t.Errorf("unexpected push args: %v", c.args)
			}
		}
		if c.kind == "run" && strings.Contains(joined, " forward tcp:") {
			sawForward = true
			for _, a := range c.args {
				if strings.HasPrefix(a, "localabstract:scrcpy_") {
					forwardSCID = strings.TrimPrefix(a, "localabstract:scrcpy_")
				}
			}
		}
		if c.kind == "start" {
			shellArgs = c.args
		}
	}

	if !sawPush {
		t.Fatalf("expected adb push for scrcpy-server.jar; calls = %v", calls)
	}
	if !sawForward || forwardSCID == "" {
		t.Fatalf("expected adb forward to localabstract:scrcpy_<scid>; calls = %v", calls)
	}
	if len(shellArgs) == 0 {
		t.Fatalf("expected StartShell call; calls = %v", calls)
	}

	shellJoined := strings.Join(shellArgs, " ")
	for _, want := range []string{
		"CLASSPATH=" + remoteScrcpyJarPath,
		"app_process",
		"com.genymobile.scrcpy.Server",
		"scid=" + forwardSCID,
		"tunnel_forward=true",
		"raw_stream=true",
		"audio=false",
		"control=false",
		"cleanup=false",
	} {
		if !strings.Contains(shellJoined, want) {
			t.Errorf("StartShell args %q missing %q", shellJoined, want)
		}
	}

	if err := b.Stop(ctx); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}
	if !proc.isStopped() {
		t.Errorf("expected adb shell process to be stopped on Stop()")
	}

	var sawRemoveForward bool
	for _, c := range runner.recorded() {
		if c.kind == "run" && strings.Contains(strings.Join(c.args, " "), "forward --remove tcp:") {
			sawRemoveForward = true
		}
	}
	if !sawRemoveForward {
		t.Errorf("expected Stop() to remove adb forward")
	}
}
