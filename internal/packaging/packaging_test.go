package packaging_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func packageRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join("..", "..", "packaging", "fnos", "airtv")
	abs, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("resolve package root: %v", err)
	}
	return abs
}

func addCmdMainPSShim(t *testing.T, tmp string, env []string) ([]string, string) {
	t.Helper()
	shimDir := filepath.Join(tmp, "test-ps")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatalf("mkdir ps shim: %v", err)
	}
	// The DSH file sandbox denies /bin/ps. Linux uses /proc directly; this
	// shim keeps the Darwin fallback executable without widening permissions.
	script := `#!/bin/bash
set -euo pipefail
if [ "$#" -ne 4 ] || [ "$1" != "-p" ] || [ "$3" != "-o" ]; then
  exit 2
fi
pid="$2"
format="$4"
kill -0 "$pid" 2>/dev/null
case "$format" in
  lstart=)
    printf ' Thu Jan  1 00:00:00 1970\n'
    ;;
  comm=)
    if [ -f "$AIRTV_TEST_PS_DIR/$pid.comm" ]; then
      IFS= read -r comm <"$AIRTV_TEST_PS_DIR/$pid.comm"
      printf ' %s\n' "$comm"
    else
      printf ' /usr/bin/unrelated\n'
    fi
    ;;
  *)
    exit 2
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(shimDir, "ps"), []byte(script), 0o755); err != nil {
		t.Fatalf("write ps shim: %v", err)
	}
	return append(env,
		"PATH="+shimDir+":"+os.Getenv("PATH"),
		"AIRTV_TEST_PS_DIR="+shimDir,
	), shimDir
}

func TestManifest(t *testing.T) {
	path := filepath.Join(packageRoot(t), "manifest")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}

	kv := make(map[string]string)
	for i, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("manifest line %d missing '=': %q", i+1, rawLine)
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if _, dup := kv[k]; dup {
			t.Fatalf("manifest duplicate key %q on line %d", k, i+1)
		}
		kv[k] = v
	}

	want := map[string]string{
		"appname":               "airtv",
		"display_name":          "电视投屏",
		"source":                "thirdparty",
		"platform":              "x86",
		"desktop_uidir":         "ui",
		"desktop_applaunchname": "airtv.main",
		"checkport":             "false",
		"ctl_stop":              "true",
	}
	for k, wantVal := range want {
		if got := kv[k]; got != wantVal {
			t.Errorf("manifest %s = %q, want %q", k, got, wantVal)
		}
	}

	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(kv["version"]) {
		t.Errorf("manifest version = %q, want MAJOR.MINOR.PATCH", kv["version"])
	}

	for _, requiredNonEmpty := range []string{"desc", "maintainer"} {
		if strings.TrimSpace(kv[requiredNonEmpty]) == "" {
			t.Errorf("manifest %s must be non-empty", requiredNonEmpty)
		}
	}

	for _, forbidden := range []string{"service_port", "os_min_version"} {
		if v, exists := kv[forbidden]; exists {
			t.Errorf("manifest must not declare %s (got %q)", forbidden, v)
		}
	}

	if kv["platform"] == "all" {
		t.Errorf("manifest platform must not be all")
	}
}

func TestGatewayConfig(t *testing.T) {
	path := filepath.Join(packageRoot(t), "app", "ui", "config")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read app/ui/config: %v", err)
	}

	var doc struct {
		URL map[string]struct {
			Title         string `json:"title"`
			Icon          string `json:"icon"`
			Type          string `json:"type"`
			Protocol      string `json:"protocol"`
			GatewayPrefix string `json:"gatewayPrefix"`
			GatewaySocket string `json:"gatewaySocket"`
			URL           string `json:"url"`
			AllUsers      *bool  `json:"allUsers"`
		} `json:".url"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse app/ui/config JSON: %v", err)
	}

	entry, ok := doc.URL["airtv.main"]
	if !ok {
		t.Fatalf("app/ui/config missing .url[\"airtv.main\"]")
	}

	if entry.Title != "电视投屏" {
		t.Errorf("title = %q, want %q", entry.Title, "电视投屏")
	}
	if entry.Icon != "images/icon_{0}.png" {
		t.Errorf("icon = %q, want %q", entry.Icon, "images/icon_{0}.png")
	}
	if entry.Type != "iframe" {
		t.Errorf("type = %q, want %q", entry.Type, "iframe")
	}
	if entry.Protocol != "" {
		t.Errorf("protocol = %q, want empty string", entry.Protocol)
	}
	if entry.GatewayPrefix != "/app/airtv" {
		t.Errorf("gatewayPrefix = %q, want %q", entry.GatewayPrefix, "/app/airtv")
	}
	if entry.GatewaySocket != "airtv.sock" {
		t.Errorf("gatewaySocket = %q, want %q", entry.GatewaySocket, "airtv.sock")
	}
	if strings.ContainsAny(entry.GatewaySocket, `/\`) {
		t.Errorf("gatewaySocket %q must not contain path separators", entry.GatewaySocket)
	}
	if entry.URL != "/app/airtv/" {
		t.Errorf("url = %q, want %q", entry.URL, "/app/airtv/")
	}
	if entry.AllUsers == nil || !*entry.AllUsers {
		t.Errorf("allUsers must be true")
	}
}

func TestPrivilegeConfig(t *testing.T) {
	path := filepath.Join(packageRoot(t), "config", "privilege")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config/privilege: %v", err)
	}

	var doc struct {
		Defaults struct {
			RunAs string `json:"run-as"`
		} `json:"defaults"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse config/privilege JSON: %v", err)
	}
	// root is deliberate and is the only privilege AIR_TV asks for: one-click self
	// update must replace the running executable in place (docs/adr/0002).
	if doc.Defaults.RunAs != "root" {
		t.Errorf("defaults.run-as = %q, want %q (required for in-app binary self update)", doc.Defaults.RunAs, "root")
	}
}

// TestPrivilegeRequestsNothingElse keeps the permission surface minimal: the
// gateway socket, ADB over TCP and HA REST need no USB, video or network caps.
func TestPrivilegeRequestsNothingElse(t *testing.T) {
	path := filepath.Join(packageRoot(t), "config", "privilege")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config/privilege: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("parse config/privilege JSON: %v", err)
	}
	if len(raw) != 1 {
		t.Fatalf("privilege must only declare defaults, got keys %v", reflect.ValueOf(raw).MapKeys())
	}
	defaults, ok := raw["defaults"].(map[string]any)
	if !ok {
		t.Fatalf("privilege.defaults missing or not an object")
	}
	if len(defaults) != 1 {
		t.Fatalf("privilege.defaults must only set run-as, got %v", defaults)
	}
}

func TestDataShare(t *testing.T) {
	path := filepath.Join(packageRoot(t), "config", "resource")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config/resource: %v", err)
	}

	var doc struct {
		DataShare struct {
			Shares []struct {
				Name       string `json:"name"`
				Permission struct {
					RW []string `json:"rw"`
				} `json:"permission"`
			} `json:"shares"`
		} `json:"data-share"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse config/resource JSON: %v", err)
	}

	found := false
	for _, s := range doc.DataShare.Shares {
		if s.Name != "airtv/screenshots" {
			continue
		}
		for _, user := range s.Permission.RW {
			if user == "airtv" {
				found = true
				break
			}
		}
	}
	if !found {
		t.Fatalf("config/resource missing data-share for airtv/screenshots with rw permission for airtv")
	}
}

func TestCmdScripts(t *testing.T) {
	root := packageRoot(t)
	scripts := []string{
		"main",
		"install_init",
		"install_callback",
		"upgrade_init",
		"upgrade_callback",
		"uninstall_init",
		"uninstall_callback",
		"config_init",
		"config_callback",
	}

	for _, name := range scripts {
		p := filepath.Join(root, "cmd", name)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat cmd/%s: %v", name, err)
		}
		if info.Mode()&0111 == 0 {
			t.Errorf("cmd/%s must be executable (mode=%o)", name, info.Mode())
		}

		contentBytes, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read cmd/%s: %v", name, err)
		}
		content := string(contentBytes)
		if strings.Contains(content, "/vol") {
			t.Errorf("cmd/%s must not hardcode /vol paths", name)
		}
		if strings.Contains(content, "pkill") {
			t.Errorf("cmd/%s must not use pkill", name)
		}

		cmd := exec.Command("bash", "-n", p)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("bash -n cmd/%s failed: %v\n%s", name, err, out)
		}
	}

	mainPath := filepath.Join(root, "cmd", "main")
	mainBytes, err := os.ReadFile(mainPath)
	if err != nil {
		t.Fatalf("read cmd/main: %v", err)
	}
	mainContent := string(mainBytes)

	requiredTokens := []string{
		"start",
		"stop",
		"status",
		"exit 3",
		"TRIM_APPDEST",
		"TRIM_PKGETC",
		"TRIM_PKGVAR",
		"TRIM_PKGTMP",
		"TRIM_PKGHOME",
		"TRIM_DATA_SHARE_PATHS",
		"TRIM_TEMP_LOGFILE",
		"airtv.pid",
		"airtv.sock",
		"TERM",
		"KILL",
	}
	for _, tok := range requiredTokens {
		if !strings.Contains(mainContent, tok) {
			t.Errorf("cmd/main missing expected token %q", tok)
		}
	}

	// Behavioral verification: status returns 3 when stopped; stop is idempotent with missing PID.
	tmp := t.TempDir()
	env := append(os.Environ(),
		"TRIM_APPDEST="+filepath.Join(tmp, "app"),
		"TRIM_PKGETC="+filepath.Join(tmp, "etc"),
		"TRIM_PKGVAR="+filepath.Join(tmp, "var"),
		"TRIM_PKGTMP="+filepath.Join(tmp, "tmp"),
		"TRIM_PKGHOME="+filepath.Join(tmp, "home"),
		"TRIM_DATA_SHARE_PATHS="+filepath.Join(tmp, "share", "airtv", "screenshots"),
		"TRIM_TEMP_LOGFILE="+filepath.Join(tmp, "temp.log"),
	)

	statusCmd := exec.Command(mainPath, "status")
	statusCmd.Env = env
	err = statusCmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("cmd/main status when stopped: err=%v, want exit code 3", err)
	}

	stopCmd := exec.Command(mainPath, "stop")
	stopCmd.Env = env
	if out, err := stopCmd.CombinedOutput(); err != nil {
		t.Fatalf("cmd/main stop when stopped failed: %v\n%s", err, out)
	}
}

func TestIconsValidPNG(t *testing.T) {
	root := packageRoot(t)
	pngSig := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

	icons := []struct {
		rel    string
		width  int
		height int
	}{
		{"ICON.PNG", 64, 64},
		{"ICON_256.PNG", 256, 256},
		{filepath.Join("app", "ui", "images", "icon_64.png"), 64, 64},
		{filepath.Join("app", "ui", "images", "icon_256.png"), 256, 256},
	}

	for _, ic := range icons {
		p := filepath.Join(root, ic.rel)
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", ic.rel, err)
		}
		if len(data) < len(pngSig) || !bytes.Equal(data[:len(pngSig)], pngSig) {
			t.Errorf("%s does not have a valid PNG signature", ic.rel)
			continue
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Errorf("decode PNG config %s: %v", ic.rel, err)
			continue
		}
		if cfg.Width != ic.width || cfg.Height != ic.height {
			t.Errorf("%s dimensions = %dx%d, want %dx%d", ic.rel, cfg.Width, cfg.Height, ic.width, ic.height)
		}
	}
}

func TestWizardKeepFileExists(t *testing.T) {
	p := filepath.Join(packageRoot(t), "wizard", ".gitkeep")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("wizard/.gitkeep missing: %v", err)
	}
}

func TestHelperAirTVProcess(t *testing.T) {
	if os.Getenv("AIRTV_HELPER_PROCESS") != "1" {
		return
	}
	sockPath := filepath.Join(os.Getenv("TRIM_APPDEST"), "airtv.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "helper listen failed: %v\n", err)
		os.Exit(2)
	}
	defer ln.Close()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	<-sigCh
	if termFile := os.Getenv("AIRTV_HELPER_TERM_FILE"); termFile != "" {
		if err := os.WriteFile(termFile, []byte("terminated\n"), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "helper record termination failed: %v\n", err)
			os.Exit(2)
		}
	}
	_ = ln.Close()
	os.Exit(0)
}

func TestCmdMainLifecycle(t *testing.T) {
	mainPath := filepath.Join(packageRoot(t), "cmd", "main")

	// Use short path under /tmp to stay well below macOS 104-byte Unix socket sun_path limit.
	tmp, err := os.MkdirTemp("/tmp", "airtv-pkg-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })

	appDest := filepath.Join(tmp, "app")
	binDir := filepath.Join(appDest, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	tempLog := filepath.Join(tmp, "temp.log")
	termFile := filepath.Join(tmp, "helper-term")
	env := append(os.Environ(),
		"TRIM_APPDEST="+appDest,
		"TRIM_PKGETC="+filepath.Join(tmp, "etc"),
		"TRIM_PKGVAR="+filepath.Join(tmp, "var"),
		"TRIM_PKGTMP="+filepath.Join(tmp, "tmp"),
		"TRIM_PKGHOME="+filepath.Join(tmp, "home"),
		"TRIM_DATA_SHARE_PATHS="+filepath.Join(tmp, "share", "airtv", "screenshots"),
		"TRIM_TEMP_LOGFILE="+tempLog,
		"AIRTV_HELPER_TERM_FILE="+termFile,
	)
	env, _ = addCmdMainPSShim(t, tmp, env)

	// Starting with missing binary must fail and log actionable message to TRIM_TEMP_LOGFILE.
	failStart := exec.Command(mainPath, "start")
	failStart.Env = env
	if err := failStart.Run(); err == nil {
		t.Fatalf("expected start to fail when binary is missing")
	}
	logBytes, err := os.ReadFile(tempLog)
	if err != nil || len(bytes.TrimSpace(logBytes)) == 0 {
		t.Fatalf("expected actionable error written to TRIM_TEMP_LOGFILE, err=%v content=%q", err, string(logBytes))
	}

	// Create fake airtv binary invoking this test binary's helper process.
	fakeBin := filepath.Join(binDir, "airtv")
	wrapper := fmt.Sprintf("#!/bin/bash\nexec env AIRTV_HELPER_PROCESS=1 %q -test.run=^TestHelperAirTVProcess$\n", os.Args[0])
	if err := os.WriteFile(fakeBin, []byte(wrapper), 0o755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}

	// Start succeeds and creates PID + socket.
	startCmd := exec.Command(mainPath, "start")
	startCmd.Env = env
	if out, err := startCmd.CombinedOutput(); err != nil {
		t.Fatalf("cmd/main start failed: %v\n%s", err, out)
	}

	pidPath := filepath.Join(tmp, "var", "airtv.pid")
	sockPath := filepath.Join(appDest, "airtv.sock")
	pid1, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatalf("read pid file: %v", err)
	}
	if _, err := os.Stat(sockPath); err != nil {
		t.Fatalf("expected airtv.sock to exist: %v", err)
	}

	// Second start is idempotent and preserves PID.
	startCmd2 := exec.Command(mainPath, "start")
	startCmd2.Env = env
	if out, err := startCmd2.CombinedOutput(); err != nil {
		t.Fatalf("idempotent cmd/main start failed: %v\n%s", err, out)
	}
	pid2, err := os.ReadFile(pidPath)
	if err != nil || !bytes.Equal(bytes.TrimSpace(pid1), bytes.TrimSpace(pid2)) {
		t.Fatalf("idempotent start changed pid: %q -> %q (err=%v)", pid1, pid2, err)
	}

	// Status returns 0 while running.
	statusCmd := exec.Command(mainPath, "status")
	statusCmd.Env = env
	if out, err := statusCmd.CombinedOutput(); err != nil {
		t.Fatalf("cmd/main status while running failed: %v\n%s", err, out)
	}

	// In-place self update replaces the executable without changing the running PID.
	updatedWrapper := fmt.Sprintf("#!/bin/bash\n# self-updated\nexec env AIRTV_HELPER_PROCESS=1 %q -test.run=^TestHelperAirTVProcess$\n", os.Args[0])
	updatePath := fakeBin + ".new"
	if err := os.WriteFile(updatePath, []byte(updatedWrapper), 0o755); err != nil {
		t.Fatalf("write updated fake bin: %v", err)
	}
	if err := os.Rename(updatePath, fakeBin); err != nil {
		t.Fatalf("replace fake bin: %v", err)
	}
	statusUpdated := exec.Command(mainPath, "status")
	statusUpdated.Env = env
	if out, err := statusUpdated.CombinedOutput(); err != nil {
		t.Fatalf("cmd/main status after self update failed: %v\n%s", err, out)
	}
	pidAfterUpdate, err := os.ReadFile(pidPath)
	if err != nil || !bytes.Equal(bytes.TrimSpace(pid1), bytes.TrimSpace(pidAfterUpdate)) {
		t.Fatalf("self update changed pid: %q -> %q (err=%v)", pid1, pidAfterUpdate, err)
	}

	// Stop terminates gracefully and cleans PID + socket.
	stopCmd := exec.Command(mainPath, "stop")
	stopCmd.Env = env
	if out, err := stopCmd.CombinedOutput(); err != nil {
		t.Fatalf("cmd/main stop failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected pid file removed after stop, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "var", "airtv.pid.start")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected pid start marker removed after stop, err=%v", err)
	}
	if _, err := os.Stat(sockPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected socket removed after stop, err=%v", err)
	}
	if got, err := os.ReadFile(termFile); err != nil || string(got) != "terminated\n" {
		t.Errorf("expected helper to handle graceful SIGTERM, content=%q err=%v", got, err)
	}

	// Status returns 3 after stop.
	statusAfter := exec.Command(mainPath, "status")
	statusAfter.Env = env
	err = statusAfter.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("cmd/main status after stop: err=%v, want exit code 3", err)
	}
}

func TestCmdMainRejectsUnrelatedPID(t *testing.T) {
	mainPath := filepath.Join(packageRoot(t), "cmd", "main")
	tmp, err := os.MkdirTemp("/tmp", "airtv-unrelated-pid-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })

	appDest := filepath.Join(tmp, "app")
	if err := os.MkdirAll(appDest, 0o755); err != nil {
		t.Fatalf("mkdir app: %v", err)
	}
	env := append(os.Environ(),
		"TRIM_APPDEST="+appDest,
		"TRIM_PKGETC="+filepath.Join(tmp, "etc"),
		"TRIM_PKGVAR="+filepath.Join(tmp, "var"),
		"TRIM_PKGTMP="+filepath.Join(tmp, "tmp"),
		"TRIM_PKGHOME="+filepath.Join(tmp, "home"),
		"TRIM_DATA_SHARE_PATHS="+filepath.Join(tmp, "share", "airtv", "screenshots"),
		"TRIM_TEMP_LOGFILE="+filepath.Join(tmp, "temp.log"),
	)
	env, _ = addCmdMainPSShim(t, tmp, env)

	helper := exec.Command(os.Args[0], "-test.run=^TestHelperAirTVProcess$")
	helper.Env = append(env, "AIRTV_HELPER_PROCESS=1")
	var helperOutput bytes.Buffer
	helper.Stdout = &helperOutput
	helper.Stderr = &helperOutput
	if err := helper.Start(); err != nil {
		t.Fatalf("start unrelated helper: %v", err)
	}
	waitDone := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = helper.Wait()
		close(waitDone)
	}()
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		<-waitDone
	})

	sockPath := filepath.Join(appDest, "airtv.sock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		select {
		case <-waitDone:
			t.Fatalf("unrelated helper exited during setup: %v\n%s", waitErr, helperOutput.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("unrelated helper did not create socket: %s", helperOutput.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	varDir := filepath.Join(tmp, "var")
	if err := os.MkdirAll(varDir, 0o755); err != nil {
		t.Fatalf("mkdir var: %v", err)
	}
	pidPath := filepath.Join(varDir, "airtv.pid")
	if err := os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n", helper.Process.Pid)), 0o644); err != nil {
		t.Fatalf("write unrelated pid: %v", err)
	}

	statusCmd := exec.Command(mainPath, "status")
	statusCmd.Env = env
	statusErr := statusCmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(statusErr, &exitErr) || exitErr.ExitCode() != 3 {
		t.Errorf("status with unrelated PID: err=%v, want exit code 3", statusErr)
	}

	stopCmd := exec.Command(mainPath, "stop")
	stopCmd.Env = env
	if out, err := stopCmd.CombinedOutput(); err != nil {
		t.Errorf("stop with unrelated PID failed: %v\n%s", err, out)
	}
	select {
	case <-waitDone:
		t.Errorf("stop terminated unrelated helper: %v", waitErr)
	default:
	}

	// A new-format record must reject a live PID whose start marker differs.
	if err := os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n", helper.Process.Pid)), 0o644); err != nil {
		t.Fatalf("rewrite unrelated pid: %v", err)
	}
	startPath := filepath.Join(varDir, "airtv.pid.start")
	if err := os.WriteFile(startPath, []byte("mismatched-start-marker\n"), 0o600); err != nil {
		t.Fatalf("write mismatched start marker: %v", err)
	}
	statusMismatch := exec.Command(mainPath, "status")
	statusMismatch.Env = env
	statusErr = statusMismatch.Run()
	exitErr = nil
	if !errors.As(statusErr, &exitErr) || exitErr.ExitCode() != 3 {
		t.Errorf("status with mismatched start marker: err=%v, want exit code 3", statusErr)
	}
	stopMismatch := exec.Command(mainPath, "stop")
	stopMismatch.Env = env
	if out, err := stopMismatch.CombinedOutput(); err != nil {
		t.Errorf("stop with mismatched start marker failed: %v\n%s", err, out)
	}
	select {
	case <-waitDone:
		t.Errorf("stop with mismatched start marker terminated helper: %v", waitErr)
	default:
	}
	for _, path := range []string{pidPath, startPath} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected stale identity file %s removed, err=%v", path, err)
		}
	}
}

func TestCmdMainLegacyPIDFile(t *testing.T) {
	testCmdMainLegacyPIDFile(t, false)
}

func TestCmdMainLegacyDeletedPIDFile(t *testing.T) {
	testCmdMainLegacyPIDFile(t, true)
}

func testCmdMainLegacyPIDFile(t *testing.T, deleted bool) {
	mainPath := filepath.Join(packageRoot(t), "cmd", "main")
	tmp, err := os.MkdirTemp("/tmp", "airtv-legacy-pid-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })

	appDest := filepath.Join(tmp, "app")
	binDir := filepath.Join(appDest, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	env := append(os.Environ(),
		"TRIM_APPDEST="+appDest,
		"TRIM_PKGETC="+filepath.Join(tmp, "etc"),
		"TRIM_PKGVAR="+filepath.Join(tmp, "var"),
		"TRIM_PKGTMP="+filepath.Join(tmp, "tmp"),
		"TRIM_PKGHOME="+filepath.Join(tmp, "home"),
		"TRIM_DATA_SHARE_PATHS="+filepath.Join(tmp, "share", "airtv", "screenshots"),
		"TRIM_TEMP_LOGFILE="+filepath.Join(tmp, "temp.log"),
	)
	env, psDir := addCmdMainPSShim(t, tmp, env)

	fakeBin := filepath.Join(binDir, "airtv")
	testBinary, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	if err := os.WriteFile(fakeBin, testBinary, 0o755); err != nil {
		t.Fatalf("copy helper binary: %v", err)
	}
	helper := exec.Command(fakeBin, "-test.run=^TestHelperAirTVProcess$")
	helper.Env = append(env, "AIRTV_HELPER_PROCESS=1")
	var helperOutput bytes.Buffer
	helper.Stdout = &helperOutput
	helper.Stderr = &helperOutput
	if err := helper.Start(); err != nil {
		t.Fatalf("start legacy helper: %v", err)
	}
	waitDone := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = helper.Wait()
		close(waitDone)
	}()
	t.Cleanup(func() {
		_ = helper.Process.Kill()
		<-waitDone
	})

	sockPath := filepath.Join(appDest, "airtv.sock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		select {
		case <-waitDone:
			t.Fatalf("legacy helper exited during setup: %v\n%s", waitErr, helperOutput.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("legacy helper did not create socket: %s", helperOutput.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	pid := fmt.Sprintf("%d", helper.Process.Pid)
	executableIdentity := fakeBin
	if deleted {
		if err := os.Remove(fakeBin); err != nil {
			t.Fatalf("unlink running legacy binary: %v", err)
		}
		executableIdentity += " (deleted)"
	}
	if err := os.WriteFile(filepath.Join(psDir, pid+".comm"), []byte(executableIdentity+"\n"), 0o600); err != nil {
		t.Fatalf("write legacy comm metadata: %v", err)
	}
	varDir := filepath.Join(tmp, "var")
	if err := os.MkdirAll(varDir, 0o755); err != nil {
		t.Fatalf("mkdir var: %v", err)
	}
	if err := os.WriteFile(filepath.Join(varDir, "airtv.pid"), []byte(pid+"\n"), 0o644); err != nil {
		t.Fatalf("write legacy pidfile: %v", err)
	}

	statusCmd := exec.Command(mainPath, "status")
	statusCmd.Env = env
	if out, err := statusCmd.CombinedOutput(); err != nil {
		t.Fatalf("status with executable-matching legacy pidfile failed: %v\n%s", err, out)
	}
	stopCmd := exec.Command(mainPath, "stop")
	stopCmd.Env = env
	if out, err := stopCmd.CombinedOutput(); err != nil {
		t.Fatalf("stop with executable-matching legacy pidfile failed: %v\n%s", err, out)
	}
	select {
	case <-waitDone:
		if waitErr != nil {
			t.Fatalf("legacy helper did not stop gracefully: %v", waitErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("legacy helper is still running after stop")
	}
}

func TestCmdMainStartMarkerFailureDoesNotSignal(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err == nil {
		t.Skip("marker lookup failure is injected through the non-/proc ps fallback")
	}
	mainPath := filepath.Join(packageRoot(t), "cmd", "main")
	tmp, err := os.MkdirTemp("/tmp", "airtv-marker-failure-*")
	if err != nil {
		t.Fatalf("mkdirtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })

	appDest := filepath.Join(tmp, "app")
	binDir := filepath.Join(appDest, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	helperPidPath := filepath.Join(tmp, "helper.pid")
	termFile := filepath.Join(tmp, "helper-term")
	env := append(os.Environ(),
		"TRIM_APPDEST="+appDest,
		"TRIM_PKGETC="+filepath.Join(tmp, "etc"),
		"TRIM_PKGVAR="+filepath.Join(tmp, "var"),
		"TRIM_PKGTMP="+filepath.Join(tmp, "tmp"),
		"TRIM_PKGHOME="+filepath.Join(tmp, "home"),
		"TRIM_DATA_SHARE_PATHS="+filepath.Join(tmp, "share", "airtv", "screenshots"),
		"TRIM_TEMP_LOGFILE="+filepath.Join(tmp, "temp.log"),
		"AIRTV_HELPER_PID_FILE="+helperPidPath,
		"AIRTV_HELPER_TERM_FILE="+termFile,
	)
	env, psDir := addCmdMainPSShim(t, tmp, env)
	failingPS := `#!/bin/bash
set -euo pipefail
for i in $(seq 1 100); do
  if [ -S "$TRIM_APPDEST/airtv.sock" ]; then
    sleep 0.1
    exit 1
  fi
  sleep 0.01
done
exit 1
`
	if err := os.WriteFile(filepath.Join(psDir, "ps"), []byte(failingPS), 0o755); err != nil {
		t.Fatalf("write failing ps shim: %v", err)
	}
	fakeBin := filepath.Join(binDir, "airtv")
	wrapper := fmt.Sprintf("#!/bin/bash\nprintf '%%s\\n' \"$$\" >\"$AIRTV_HELPER_PID_FILE\"\nexec env AIRTV_HELPER_PROCESS=1 %q -test.run=^TestHelperAirTVProcess$\n", os.Args[0])
	if err := os.WriteFile(fakeBin, []byte(wrapper), 0o755); err != nil {
		t.Fatalf("write fake bin: %v", err)
	}
	t.Cleanup(func() {
		if data, err := os.ReadFile(helperPidPath); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	startCmd := exec.Command(mainPath, "start")
	startCmd.Env = env
	if out, err := startCmd.CombinedOutput(); err == nil {
		t.Fatalf("start unexpectedly succeeded without a process marker: %s", out)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		if _, err := os.Stat(termFile); err == nil {
			t.Errorf("marker lookup failure sent SIGTERM to unidentified helper")
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	pidData, err := os.ReadFile(helperPidPath)
	if err != nil {
		t.Fatalf("read helper pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil {
		t.Fatalf("parse helper pid: %v", err)
	}
	if _, err := os.Stat(termFile); errors.Is(err, os.ErrNotExist) {
		if err := syscall.Kill(pid, 0); err != nil {
			t.Errorf("helper is not alive after marker lookup failure: %v", err)
		}
	}
	for _, path := range []string{
		filepath.Join(tmp, "var", "airtv.pid"),
		filepath.Join(tmp, "var", "airtv.pid.start"),
		filepath.Join(appDest, "airtv.sock"),
	} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected startup failure to remove %s, err=%v", path, err)
		}
	}
}

func TestUninstallCallbackRemovesStartMarker(t *testing.T) {
	root := packageRoot(t)
	tmp := t.TempDir()
	varDir := filepath.Join(tmp, "var")
	appDest := filepath.Join(tmp, "app")
	if err := os.MkdirAll(varDir, 0o755); err != nil {
		t.Fatalf("mkdir var: %v", err)
	}
	if err := os.MkdirAll(appDest, 0o755); err != nil {
		t.Fatalf("mkdir app: %v", err)
	}
	paths := []string{
		filepath.Join(varDir, "airtv.pid"),
		filepath.Join(varDir, "airtv.pid.start"),
		filepath.Join(appDest, "airtv.sock"),
	}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("transient\n"), 0o600); err != nil {
			t.Fatalf("write transient file %s: %v", path, err)
		}
	}
	cmd := exec.Command(filepath.Join(root, "cmd", "uninstall_callback"))
	cmd.Env = append(os.Environ(), "TRIM_PKGVAR="+varDir, "TRIM_APPDEST="+appDest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("uninstall_callback failed: %v\n%s", err, out)
	}
	for _, path := range paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected uninstall to remove %s, err=%v", path, err)
		}
	}
}
