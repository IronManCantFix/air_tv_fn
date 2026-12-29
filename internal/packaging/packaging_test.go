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
	"strings"
	"syscall"
	"testing"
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
		"display_name":          "AIR_TV",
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

	if entry.Title != "AIR_TV" {
		t.Errorf("title = %q, want %q", entry.Title, "AIR_TV")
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
	env := append(os.Environ(),
		"TRIM_APPDEST="+appDest,
		"TRIM_PKGETC="+filepath.Join(tmp, "etc"),
		"TRIM_PKGVAR="+filepath.Join(tmp, "var"),
		"TRIM_PKGTMP="+filepath.Join(tmp, "tmp"),
		"TRIM_PKGHOME="+filepath.Join(tmp, "home"),
		"TRIM_DATA_SHARE_PATHS="+filepath.Join(tmp, "share", "airtv", "screenshots"),
		"TRIM_TEMP_LOGFILE="+tempLog,
	)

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

	// Stop terminates gracefully and cleans PID + socket.
	stopCmd := exec.Command(mainPath, "stop")
	stopCmd.Env = env
	if out, err := stopCmd.CombinedOutput(); err != nil {
		t.Fatalf("cmd/main stop failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected pid file removed after stop, err=%v", err)
	}
	if _, err := os.Stat(sockPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected socket removed after stop, err=%v", err)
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
