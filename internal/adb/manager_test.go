package adb

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type recordedCall struct {
	kind string // "run" or "start"
	env  []string
	args []string
}

type fakeProcess struct {
	stdout io.ReadCloser
	stderr io.ReadCloser
}

func (f *fakeProcess) Stdout() io.ReadCloser          { return f.stdout }
func (f *fakeProcess) Stderr() io.ReadCloser          { return f.stderr }
func (f *fakeProcess) Wait() error                    { return nil }
func (f *fakeProcess) Stop(ctx context.Context) error { return nil }

type fakeRunner struct {
	mu      sync.Mutex
	calls   []recordedCall
	runFn   func(ctx context.Context, env []string, args ...string) ([]byte, error)
	startFn func(ctx context.Context, env []string, args ...string) (Process, error)
}

func (f *fakeRunner) Run(ctx context.Context, env []string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{
		kind: "run",
		env:  slices.Clone(env),
		args: slices.Clone(args),
	})
	fn := f.runFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, env, args...)
	}
	return nil, nil
}

func (f *fakeRunner) Start(ctx context.Context, env []string, args ...string) (Process, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{
		kind: "start",
		env:  slices.Clone(env),
		args: slices.Clone(args),
	})
	fn := f.startFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, env, args...)
	}
	return &fakeProcess{
		stdout: io.NopCloser(strings.NewReader("")),
		stderr: io.NopCloser(strings.NewReader("")),
	}, nil
}

func (f *fakeRunner) lastCall(t *testing.T) recordedCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("expected at least one runner call")
	}
	return f.calls[len(f.calls)-1]
}

func TestParseState(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want State
	}{
		{name: "device", out: "device\n", want: StateAuthorized},
		{name: "unauthorized", out: "unauthorized\n", want: StateUnauthorized},
		{name: "unauthorized message", out: "error: device unauthorized.\nPlease confirm", want: StateUnauthorized},
		{name: "offline", out: "offline\n", want: StateOffline},
		{name: "empty", out: "   \n", want: StateOffline},
		{name: "other error", out: "error: device not found", want: StateError},
		{name: "unknown token", out: "recovery", want: StateError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ParseState(tc.out); got != tc.want {
				t.Fatalf("ParseState(%q) = %q, want %q", tc.out, got, tc.want)
			}
		})
	}
}

func TestConnectUsesDedicatedServerPortAndHome(t *testing.T) {
	home := t.TempDir()
	r := &fakeRunner{
		runFn: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
			return []byte("connected to 192.168.5.20:5555\n"), nil
		},
	}

	m := NewManager(5038, home, r)

	// Verify $home/.android directory created with 0700.
	info, err := os.Stat(filepath.Join(home, ".android"))
	if err != nil {
		t.Fatalf("expected .android dir to exist: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("expected .android perm 0700, got %o", perm)
	}

	serial := Serial("192.168.5.20", 5555)
	if serial != "192.168.5.20:5555" {
		t.Fatalf("unexpected Serial: %q", serial)
	}
	if err := m.Connect(context.Background(), serial); err != nil {
		t.Fatalf("Connect failed: %v", err)
	}

	call := r.lastCall(t)
	wantArgs := []string{"-P", "5038", "connect", "192.168.5.20:5555"}
	if !reflect.DeepEqual(call.args, wantArgs) {
		t.Fatalf("args = %v, want %v", call.args, wantArgs)
	}
	if slices.Contains(call.args, "-a") {
		t.Fatalf("args must never include -a: %v", call.args)
	}
	if !slices.Contains(call.env, "HOME="+home) {
		t.Fatalf("env missing HOME=%s: %v", home, call.env)
	}
	if !slices.Contains(call.env, "ANDROID_ADB_SERVER_PORT=5038") {
		t.Fatalf("env missing ANDROID_ADB_SERVER_PORT=5038: %v", call.env)
	}
}

func TestCommandsBindTargetSerial(t *testing.T) {
	r := &fakeRunner{
		runFn: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
			if slices.Contains(args, "get-state") {
				return []byte("device\n"), nil
			}
			return []byte("ok"), nil
		},
	}
	m := NewManager(5039, t.TempDir(), r)
	serial := Serial("192.168.1.50", 5555)
	ctx := context.Background()

	if _, err := m.Probe(ctx, serial); err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if err := m.Push(ctx, serial, "/tmp/scrcpy-server.jar", "/data/local/tmp/airtv-scrcpy.jar"); err != nil {
		t.Fatalf("Push: %v", err)
	}
	if err := m.Forward(ctx, serial, 27183, "localabstract:scrcpy_12345678"); err != nil {
		t.Fatalf("Forward: %v", err)
	}
	if err := m.RemoveForward(ctx, serial, 27183); err != nil {
		t.Fatalf("RemoveForward: %v", err)
	}
	if _, err := m.StartShell(ctx, serial, "CLASSPATH=/data/local/tmp/airtv-scrcpy.jar", "app_process", "/", "com.genymobile.scrcpy.Server"); err != nil {
		t.Fatalf("StartShell: %v", err)
	}
	if _, err := m.ExecOut(ctx, serial, "screencap", "-p"); err != nil {
		t.Fatalf("ExecOut: %v", err)
	}

	r.mu.Lock()
	calls := slices.Clone(r.calls)
	r.mu.Unlock()

	if len(calls) != 6 {
		t.Fatalf("expected 6 calls, got %d", len(calls))
	}
	for i, c := range calls {
		if len(c.args) < 4 || c.args[0] != "-P" || c.args[1] != "5039" || c.args[2] != "-s" || c.args[3] != serial {
			t.Fatalf("call %d missing -P 5039 -s %s prefix: %v", i, serial, c.args)
		}
		if slices.Contains(c.args, "-a") {
			t.Fatalf("call %d must not pass -a: %v", i, c.args)
		}
	}
}

func TestProbeUnauthorized(t *testing.T) {
	cases := []struct {
		name string
		out  []byte
		err  error
	}{
		{name: "stdout unauthorized", out: []byte("unauthorized\n"), err: nil},
		{name: "stderr unauthorized error", out: nil, err: errors.New("exit status 1: error: device unauthorized.\nPlease confirm")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{
				runFn: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
					return tc.out, tc.err
				},
			}
			m := NewManager(5038, t.TempDir(), r)
			state, err := m.Probe(context.Background(), "192.168.1.20:5555")
			if err != nil {
				t.Fatalf("Probe returned unexpected err: %v", err)
			}
			if state != StateUnauthorized {
				t.Fatalf("Probe state = %q, want %q", state, StateUnauthorized)
			}
		})
	}
}

func TestForwardArgs(t *testing.T) {
	r := &fakeRunner{}
	m := NewManager(5040, t.TempDir(), r)
	serial := "192.168.5.20:5555"

	if err := m.Forward(context.Background(), serial, 27190, "localabstract:scrcpy_deadbeef"); err != nil {
		t.Fatalf("Forward failed: %v", err)
	}
	wantForward := []string{"-P", "5040", "-s", serial, "forward", "tcp:27190", "localabstract:scrcpy_deadbeef"}
	if got := r.lastCall(t).args; !reflect.DeepEqual(got, wantForward) {
		t.Fatalf("Forward args = %v, want %v", got, wantForward)
	}

	if err := m.RemoveForward(context.Background(), serial, 27190); err != nil {
		t.Fatalf("RemoveForward failed: %v", err)
	}
	wantRemove := []string{"-P", "5040", "-s", serial, "forward", "--remove", "tcp:27190"}
	if got := r.lastCall(t).args; !reflect.DeepEqual(got, wantRemove) {
		t.Fatalf("RemoveForward args = %v, want %v", got, wantRemove)
	}
}

func TestExecOutReturnsRawBinary(t *testing.T) {
	// Include PNG magic bytes and \r\n / \n sequences to verify binary bytes are returned untouched.
	rawPNG := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x0a, 0x0d, 0xff}
	r := &fakeRunner{
		runFn: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
			return rawPNG, nil
		},
	}
	m := NewManager(5038, t.TempDir(), r)
	got, err := m.ExecOut(context.Background(), "192.168.5.20:5555", "screencap", "-p")
	if err != nil {
		t.Fatalf("ExecOut failed: %v", err)
	}
	if !bytes.Equal(got, rawPNG) {
		t.Fatalf("ExecOut modified binary payload: got %x, want %x", got, rawPNG)
	}
	wantArgs := []string{"-P", "5038", "-s", "192.168.5.20:5555", "exec-out", "screencap", "-p"}
	if args := r.lastCall(t).args; !reflect.DeepEqual(args, wantArgs) {
		t.Fatalf("ExecOut args = %v, want %v", args, wantArgs)
	}
}

func TestPushUsesArgsNoShell(t *testing.T) {
	r := &fakeRunner{}
	m := NewManager(5038, t.TempDir(), r)
	local := "/app/path with spaces/scrcpy-server.jar"
	remote := "/data/local/tmp/airtv-scrcpy.jar"

	if err := m.Push(context.Background(), "192.168.5.20:5555", local, remote); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	args := r.lastCall(t).args
	want := []string{"-P", "5038", "-s", "192.168.5.20:5555", "push", local, remote}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("Push args = %v, want %v", args, want)
	}
	for _, a := range args {
		if a == "sh" || a == "-c" {
			t.Fatalf("Push must not invoke a shell: %v", args)
		}
	}
}

func TestADBCommandTimeout(t *testing.T) {
	started := make(chan struct{})
	returned := make(chan struct{})
	r := &fakeRunner{
		runFn: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
			close(started)
			<-ctx.Done()
			close(returned)
			return nil, ctx.Err()
		},
	}

	m := NewManager(5038, t.TempDir(), r)
	m.SetTimeout(50 * time.Millisecond)

	start := time.Now()
	_, err := m.Probe(context.Background(), "192.168.5.20:5555")
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Probe took too long to time out: %v", elapsed)
	}
	<-started
	<-returned
}

func TestDisconnectOnlyOwnDevice(t *testing.T) {
	r := &fakeRunner{}
	m := NewManager(5038, t.TempDir(), r)
	serial := "192.168.5.20:5555"

	if err := m.Disconnect(context.Background(), serial); err != nil {
		t.Fatalf("Disconnect failed: %v", err)
	}
	want := []string{"-P", "5038", "disconnect", serial}
	if got := r.lastCall(t).args; !reflect.DeepEqual(got, want) {
		t.Fatalf("Disconnect args = %v, want %v", got, want)
	}

	// Empty serial must be rejected so we never run bare `adb disconnect`.
	if err := m.Disconnect(context.Background(), ""); err == nil {
		t.Fatal("expected error for empty serial in Disconnect")
	}

	// Close stops only our dedicated ADB server.
	if err := m.Close(context.Background()); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	wantClose := []string{"-P", "5038", "kill-server"}
	if got := r.lastCall(t).args; !reflect.DeepEqual(got, wantClose) {
		t.Fatalf("Close args = %v, want %v", got, wantClose)
	}
}

func TestScreenOnParsing(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    bool
		wantErr bool
	}{
		{
			name:   "wakefulness awake",
			output: "POWER MANAGER (dumpsys power)\n  mWakefulness=Awake\n  Display Power: state=ON\n",
			want:   true,
		},
		{
			name:   "wakefulness asleep",
			output: "POWER MANAGER (dumpsys power)\n  mWakefulness=Asleep\n  Display Power: state=OFF\n",
			want:   false,
		},
		{
			name:   "wakefulness dozing",
			output: "POWER MANAGER (dumpsys power)\n  mWakefulness=Dozing\n",
			want:   false,
		},
		{
			name:   "display power on only",
			output: "Display Power: state=ON\n",
			want:   true,
		},
		{
			name:   "display power off overrides awake",
			output: "  mWakefulness=Awake\n  Display Power: state=OFF\n",
			want:   false,
		},
		{
			name:   "legacy mScreenOn true",
			output: "  mScreenOn=true\n",
			want:   true,
		},
		{
			name:   "legacy mScreenOn false",
			output: "  mScreenOn=false\n",
			want:   false,
		},
		{
			name:    "unparseable",
			output:  "something unexpected\n",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{
				runFn: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
					return []byte(tc.output), nil
				},
			}
			m := NewManager(5038, t.TempDir(), r)
			got, err := m.ScreenOn(context.Background(), "192.168.5.20:5555")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got screenOn=%v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ScreenOn() = %v, want %v", got, tc.want)
			}
			wantArgs := []string{"-P", "5038", "-s", "192.168.5.20:5555", "shell", "dumpsys", "power"}
			if args := r.lastCall(t).args; !reflect.DeepEqual(args, wantArgs) {
				t.Fatalf("ScreenOn args = %v, want %v", args, wantArgs)
			}
		})
	}
}

func TestSDKVersion(t *testing.T) {
	t.Run("android 11", func(t *testing.T) {
		r := &fakeRunner{
			runFn: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
				return []byte("30\r\n"), nil
			},
		}
		m := NewManager(5038, t.TempDir(), r)
		sdk, err := m.SDKVersion(context.Background(), "192.168.5.20:5555")
		if err != nil {
			t.Fatalf("SDKVersion failed: %v", err)
		}
		if sdk != 30 {
			t.Fatalf("SDKVersion = %d, want 30", sdk)
		}
		wantArgs := []string{"-P", "5038", "-s", "192.168.5.20:5555", "shell", "getprop", "ro.build.version.sdk"}
		if args := r.lastCall(t).args; !reflect.DeepEqual(args, wantArgs) {
			t.Fatalf("SDKVersion args = %v, want %v", args, wantArgs)
		}
	})

	t.Run("invalid output", func(t *testing.T) {
		r := &fakeRunner{
			runFn: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
				return []byte("unknown\n"), nil
			},
		}
		m := NewManager(5038, t.TempDir(), r)
		if _, err := m.SDKVersion(context.Background(), "192.168.5.20:5555"); err == nil {
			t.Fatal("expected error for non-numeric sdk version")
		}
	})
}

func TestOSRunnerRunAndStartStop(t *testing.T) {
	r := NewOSRunner("/bin/sh")

	out, err := r.Run(context.Background(), nil, "-c", "printf 'hello'")
	if err != nil {
		t.Fatalf("OSRunner.Run failed: %v", err)
	}
	if string(out) != "hello" {
		t.Fatalf("OSRunner.Run output = %q, want %q", string(out), "hello")
	}

	p, err := r.Start(context.Background(), nil, "-c", "echo ready; echo errline >&2; sleep 60")
	if err != nil {
		t.Fatalf("OSRunner.Start failed: %v", err)
	}
	defer func() {
		_ = p.Stop(context.Background())
		_ = p.Stdout().Close()
		_ = p.Stderr().Close()
	}()

	buf := make([]byte, 64)
	n, err := p.Stdout().Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), "ready") {
		t.Fatalf("unexpected stdout read: n=%d out=%q err=%v", n, string(buf[:n]), err)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Stop(stopCtx); err != nil {
		t.Fatalf("OSRunner Process.Stop failed: %v", err)
	}
	_ = p.Wait()
}
