package adb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	defaultServerPort     = 5038
	defaultCommandTimeout = 8 * time.Second
	defaultStopGrace      = 3 * time.Second
)

// State represents the observed ADB connection/authorization state of a device.
type State string

const (
	StateDisconnected State = "disconnected"
	StateConnecting   State = "connecting"
	StateAuthorized   State = "authorized"
	StateUnauthorized State = "unauthorized"
	StateOffline      State = "offline"
	StateError        State = "error"
)

// ParseState parses the output of `adb get-state` into a State.
func ParseState(out string) State {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return StateOffline
	}
	lower := strings.ToLower(trimmed)
	switch {
	case lower == "device":
		return StateAuthorized
	case lower == "unauthorized" || strings.Contains(lower, "unauthorized"):
		return StateUnauthorized
	case lower == "offline" || strings.Contains(lower, "device offline"):
		return StateOffline
	default:
		return StateError
	}
}

// Process represents a running asynchronous ADB subprocess (e.g. `adb shell`).
type Process interface {
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	Wait() error
	Stop(ctx context.Context) error
}

// Runner abstracts executing ADB commands for production and testing.
type Runner interface {
	Run(ctx context.Context, env []string, args ...string) ([]byte, error)
	Start(ctx context.Context, env []string, args ...string) (Process, error)
}

type osRunner struct {
	adbPath string
}

// NewOSRunner creates a Runner backed by exec.CommandContext with isolated
// process groups (Setpgid: true). Arguments are passed directly as argv without a shell.
func NewOSRunner(adbPath string) Runner {
	if adbPath == "" {
		adbPath = "adb"
	}
	return &osRunner{adbPath: adbPath}
}

func (r *osRunner) Run(ctx context.Context, env []string, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, r.adbPath, args...)
	if env != nil {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("adb: %w: %s", err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("adb: %w", err)
	}
	return stdout.Bytes(), nil
}

func (r *osRunner) Start(ctx context.Context, env []string, args ...string) (Process, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("adb: stdout pipe: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return nil, fmt.Errorf("adb: stderr pipe: %w", err)
	}

	cmd := exec.Command(r.adbPath, args...)
	if env != nil {
		cmd.Env = env
	}
	cmd.Stdout = outW
	cmd.Stderr = errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		_ = outR.Close()
		_ = outW.Close()
		_ = errR.Close()
		_ = errW.Close()
		return nil, fmt.Errorf("adb: start: %w", err)
	}

	// Close parent copies of write ends so readers observe EOF when the child exits.
	_ = outW.Close()
	_ = errW.Close()

	p := &osProcess{
		pgid:   cmd.Process.Pid,
		stdout: outR,
		stderr: errR,
		done:   make(chan struct{}),
	}

	go func() {
		waitErr := cmd.Wait()
		p.mu.Lock()
		p.err = waitErr
		p.mu.Unlock()
		close(p.done)
	}()

	if ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = p.Stop(context.Background())
			case <-p.done:
			}
		}()
	}

	return p, nil
}

type osProcess struct {
	pgid   int
	stdout io.ReadCloser
	stderr io.ReadCloser
	done   chan struct{}

	stopMu  sync.Mutex
	mu      sync.Mutex
	err     error
	cleaned bool
}

func (p *osProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *osProcess) Stderr() io.ReadCloser { return p.stderr }

func (p *osProcess) Wait() error {
	<-p.done
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

func (p *osProcess) Stop(ctx context.Context) error {
	if p == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	p.stopMu.Lock()
	defer p.stopMu.Unlock()

	p.mu.Lock()
	if p.cleaned {
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()

	if ctx.Err() == nil {
		if err := syscall.Kill(-p.pgid, syscall.SIGTERM); err != nil && errors.Is(err, syscall.ESRCH) {
			<-p.done
			p.markCleaned()
			return nil
		}

		grace := defaultStopGrace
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
		case <-p.done:
			timer.Stop()
			p.markCleaned()
			return nil
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}

	_ = syscall.Kill(-p.pgid, syscall.SIGKILL)
	killTimer := time.NewTimer(2 * time.Second)
	defer killTimer.Stop()
	select {
	case <-p.done:
		p.markCleaned()
		return nil
	case <-killTimer.C:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("adb: process group %d did not exit after SIGKILL", p.pgid)
	}
}

func (p *osProcess) markCleaned() {
	p.mu.Lock()
	p.cleaned = true
	p.mu.Unlock()
}

// Manager coordinates an isolated ADB server bound to loopback on a dedicated port.
type Manager struct {
	serverPort int
	homeDir    string
	runner     Runner

	mu      sync.RWMutex
	timeout time.Duration
}

// NewManager creates an ADB Manager pinned to serverPort and isolated to homeDir.
// If homeDir is non-empty, it ensures $homeDir/.android exists with mode 0700.
func NewManager(serverPort int, homeDir string, r Runner) *Manager {
	if serverPort <= 0 {
		serverPort = defaultServerPort
	}
	if r == nil {
		r = NewOSRunner("adb")
	}
	if homeDir != "" {
		androidDir := filepath.Join(homeDir, ".android")
		if err := os.MkdirAll(androidDir, 0o700); err == nil {
			_ = os.Chmod(androidDir, 0o700)
			if keyPath := filepath.Join(androidDir, "adbkey"); fileExists(keyPath) {
				_ = os.Chmod(keyPath, 0o600)
			}
		}
	}
	return &Manager{
		serverPort: serverPort,
		homeDir:    homeDir,
		runner:     r,
		timeout:    defaultCommandTimeout,
	}
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// SetTimeout configures the per-command timeout applied to short ADB commands.
func (m *Manager) SetTimeout(d time.Duration) {
	m.mu.Lock()
	m.timeout = d
	m.mu.Unlock()
}

func (m *Manager) commandTimeout() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.timeout
}

// Serial formats a target device address as "<ip>:<port>".
func Serial(ip string, port int) string {
	return net.JoinHostPort(ip, strconv.Itoa(port))
}

func (m *Manager) env() []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+2)
	for _, kv := range base {
		if strings.HasPrefix(kv, "ANDROID_ADB_SERVER_PORT=") {
			continue
		}
		if m.homeDir != "" && strings.HasPrefix(kv, "HOME=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "ANDROID_ADB_SERVER_PORT="+strconv.Itoa(m.serverPort))
	if m.homeDir != "" {
		out = append(out, "HOME="+m.homeDir)
	}
	return out
}

func (m *Manager) baseArgs(args ...string) []string {
	full := make([]string, 0, 2+len(args))
	full = append(full, "-P", strconv.Itoa(m.serverPort))
	full = append(full, args...)
	return full
}

func (m *Manager) run(ctx context.Context, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := m.commandTimeout()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return m.runner.Run(ctx, m.env(), m.baseArgs(args...)...)
}

// Probe queries the state of a specific device via `adb -P <port> -s <serial> get-state`.
func (m *Manager) Probe(ctx context.Context, serial string) (State, error) {
	if serial == "" {
		return StateError, errors.New("adb: empty serial")
	}
	out, err := m.run(ctx, "-s", serial, "get-state")
	if err == nil {
		return ParseState(string(out)), nil
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return StateError, err
	}

	combined := strings.TrimSpace(string(out))
	if combined != "" {
		combined += "\n" + err.Error()
	} else {
		combined = err.Error()
	}
	lower := strings.ToLower(combined)
	if strings.Contains(lower, "unauthorized") {
		return StateUnauthorized, nil
	}
	if strings.Contains(lower, "device offline") || strings.TrimSpace(string(out)) == "offline" {
		return StateOffline, nil
	}
	return StateError, err
}

// Connect connects the dedicated ADB server to the target device serial.
func (m *Manager) Connect(ctx context.Context, serial string) error {
	if serial == "" {
		return errors.New("adb: empty serial")
	}
	out, err := m.run(ctx, "connect", serial)
	if err != nil {
		return err
	}
	lower := strings.ToLower(string(out))
	if strings.Contains(lower, "unable to connect") ||
		strings.Contains(lower, "failed to connect") ||
		strings.Contains(lower, "cannot connect") {
		return fmt.Errorf("adb connect %s: %s", serial, strings.TrimSpace(string(out)))
	}
	return nil
}

// Disconnect disconnects only the specified target device serial.
func (m *Manager) Disconnect(ctx context.Context, serial string) error {
	if serial == "" {
		return errors.New("adb: empty serial")
	}
	_, err := m.run(ctx, "disconnect", serial)
	return err
}

// Push copies localPath to remotePath on the target device without invoking a shell.
func (m *Manager) Push(ctx context.Context, serial, localPath, remotePath string) error {
	if serial == "" {
		return errors.New("adb: empty serial")
	}
	if localPath == "" || remotePath == "" {
		return errors.New("adb: empty push path")
	}
	_, err := m.run(ctx, "-s", serial, "push", localPath, remotePath)
	return err
}

// Forward maps a loopback TCP port on the NAS to a remote abstract socket on the device.
func (m *Manager) Forward(ctx context.Context, serial string, localPort int, remoteAbstract string) error {
	if serial == "" {
		return errors.New("adb: empty serial")
	}
	if localPort <= 0 || localPort > 65535 {
		return fmt.Errorf("adb: invalid local port %d", localPort)
	}
	if remoteAbstract == "" {
		return errors.New("adb: empty remote socket")
	}
	_, err := m.run(ctx, "-s", serial, "forward", "tcp:"+strconv.Itoa(localPort), remoteAbstract)
	return err
}

// RemoveForward removes a previously created loopback TCP forward on the target device.
func (m *Manager) RemoveForward(ctx context.Context, serial string, localPort int) error {
	if serial == "" {
		return errors.New("adb: empty serial")
	}
	if localPort <= 0 || localPort > 65535 {
		return fmt.Errorf("adb: invalid local port %d", localPort)
	}
	_, err := m.run(ctx, "-s", serial, "forward", "--remove", "tcp:"+strconv.Itoa(localPort))
	return err
}

// StartShell starts a long-running `adb shell` process for the target device.
// Its stdout/stderr are intended for component logging, not raw video streaming.
func (m *Manager) StartShell(ctx context.Context, serial string, args ...string) (Process, error) {
	if serial == "" {
		return nil, errors.New("adb: empty serial")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdArgs := make([]string, 0, 3+len(args))
	cmdArgs = append(cmdArgs, "-s", serial, "shell")
	cmdArgs = append(cmdArgs, args...)
	return m.runner.Start(ctx, m.env(), m.baseArgs(cmdArgs...)...)
}

// ExecOut runs `adb exec-out` and returns raw binary stdout unchanged (e.g. PNG screenshots).
func (m *Manager) ExecOut(ctx context.Context, serial string, args ...string) ([]byte, error) {
	if serial == "" {
		return nil, errors.New("adb: empty serial")
	}
	cmdArgs := make([]string, 0, 3+len(args))
	cmdArgs = append(cmdArgs, "-s", serial, "exec-out")
	cmdArgs = append(cmdArgs, args...)
	return m.run(ctx, cmdArgs...)
}

// ScreenOn inspects `dumpsys power` to determine whether the TV display is awake/on.
func (m *Manager) ScreenOn(ctx context.Context, serial string) (bool, error) {
	if serial == "" {
		return false, errors.New("adb: empty serial")
	}
	out, err := m.run(ctx, "-s", serial, "shell", "dumpsys", "power")
	if err != nil {
		return false, err
	}
	return parseScreenOn(string(out))
}

// SDKVersion queries the Android API level (ro.build.version.sdk) of the target device.
// Android 11 corresponds to API level 30, which is the minimum required for scrcpy audio capture.
func (m *Manager) SDKVersion(ctx context.Context, serial string) (int, error) {
	if serial == "" {
		return 0, errors.New("adb: empty serial")
	}
	out, err := m.run(ctx, "-s", serial, "shell", "getprop", "ro.build.version.sdk")
	if err != nil {
		return 0, err
	}
	trimmed := strings.TrimSpace(string(out))
	sdk, err := strconv.Atoi(trimmed)
	if err != nil || sdk <= 0 {
		return 0, fmt.Errorf("adb: invalid sdk version %q", trimmed)
	}
	return sdk, nil
}

func parseScreenOn(out string) (bool, error) {
	var (
		hasWake, wakeOn       bool
		hasDisplay, displayOn bool
		hasScreen, screenOn   bool
	)

	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)

		if idx := strings.Index(lower, "mwakefulness="); idx >= 0 {
			val := firstToken(lower[idx+len("mwakefulness="):])
			switch val {
			case "awake":
				hasWake, wakeOn = true, true
			case "asleep", "dozing":
				hasWake, wakeOn = true, false
			}
		}

		if strings.Contains(lower, "display power:") {
			if idx := strings.Index(lower, "state="); idx >= 0 {
				val := firstToken(lower[idx+len("state="):])
				switch val {
				case "on":
					hasDisplay, displayOn = true, true
				case "off", "doze", "doze_suspend":
					hasDisplay, displayOn = true, false
				}
			}
		}

		if idx := strings.Index(lower, "mscreenon="); idx >= 0 {
			val := firstToken(lower[idx+len("mscreenon="):])
			switch val {
			case "true":
				hasScreen, screenOn = true, true
			case "false":
				hasScreen, screenOn = true, false
			}
		}
	}

	if hasDisplay && !displayOn {
		return false, nil
	}
	if hasWake {
		return wakeOn, nil
	}
	if hasDisplay {
		return displayOn, nil
	}
	if hasScreen {
		return screenOn, nil
	}
	return false, errors.New("adb: unable to determine screen state from dumpsys power")
}

func firstToken(s string) string {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n', ',', ';', ')':
			return s[:i]
		}
	}
	return s
}

// Close stops only the dedicated ADB server managed by this Manager.
func (m *Manager) Close(ctx context.Context) error {
	_, err := m.run(ctx, "kill-server")
	return err
}
