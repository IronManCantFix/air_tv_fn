package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDefaultIsValid(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default().Validate() unexpected error: %v", err)
	}
	if cfg.Capture.MaxSize() != 1920 {
		t.Fatalf("expected default MaxSize 1920, got %d", cfg.Capture.MaxSize())
	}
	if (CaptureConfig{Resolution: "720P"}).MaxSize() != 1280 {
		t.Fatalf("expected 720P MaxSize 1280")
	}
	if (CaptureConfig{Resolution: "4K"}).MaxSize() != 3840 {
		t.Fatalf("expected 4K MaxSize 3840")
	}
}

func TestValidateRejectsPublicIP(t *testing.T) {
	cases := []struct {
		name string
		ip   string
		port int
	}{
		{name: "public_ipv4", ip: "8.8.8.8", port: 5555},
		{name: "loopback_ipv4", ip: "127.0.0.1", port: 5555},
		{name: "loopback_ipv6", ip: "::1", port: 5555},
		{name: "multicast", ip: "224.0.0.1", port: 5555},
		{name: "unspecified", ip: "0.0.0.0", port: 5555},
		{name: "invalid_ip", ip: "not-an-ip", port: 5555},
		{name: "hostname_rejected", ip: "tv.local", port: 5555},
		{name: "port_zero", ip: "192.168.5.20", port: 0},
		{name: "port_too_large", ip: "192.168.5.20", port: 70000},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			cfg.Device.IP = tc.ip
			cfg.Device.ADBPort = tc.port
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected error for ip=%q port=%d, got nil", tc.ip, tc.port)
			}
		})
	}

	// Valid private and link-local unicast IPs should pass.
	for _, ip := range []string{"192.168.5.20", "10.0.0.15", "172.16.1.10", "169.254.1.2", "fd00::1"} {
		cfg := Default()
		cfg.Device.IP = ip
		if err := cfg.Validate(); err != nil {
			t.Fatalf("expected private/LAN ip %q to be valid, got error: %v", ip, err)
		}
	}
}

func TestValidateRejectsCapture(t *testing.T) {
	t.Run("bad_resolution", func(t *testing.T) {
		cfg := Default()
		cfg.Capture.Resolution = "480P"
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for invalid resolution")
		}
	})

	t.Run("bad_fps", func(t *testing.T) {
		cfg := Default()
		cfg.Capture.FPS = 60
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for invalid fps")
		}
	})

	t.Run("bad_bitrate_low", func(t *testing.T) {
		cfg := Default()
		cfg.Capture.BitrateMbps = 1
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for low bitrate")
		}
	})

	t.Run("bad_bitrate_high", func(t *testing.T) {
		cfg := Default()
		cfg.Capture.BitrateMbps = 21
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for high bitrate")
		}
	})

	t.Run("valid_bitrate_20", func(t *testing.T) {
		cfg := Default()
		cfg.Capture.BitrateMbps = 20
		if err := cfg.Validate(); err != nil {
			t.Fatalf("expected 20 Mbps to be valid, got: %v", err)
		}
	})

	t.Run("bad_iframe_interval", func(t *testing.T) {
		cfg := Default()
		cfg.Capture.IFrameInterval = 3
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for invalid i_frame_interval")
		}
	})

	t.Run("valid_iframe_and_bitrate_mode", func(t *testing.T) {
		for _, iv := range []int{2, 4, 6} {
			for _, mode := range []string{BitrateModeDefault, BitrateModeVBR, BitrateModeCBR} {
				cfg := Default()
				cfg.Capture.IFrameInterval = iv
				cfg.Capture.BitrateMode = mode
				cfg.Capture.AudioEnabled = true
				if err := cfg.Validate(); err != nil {
					t.Fatalf("expected iv=%d mode=%q valid, got: %v", iv, mode, err)
				}
			}
		}
	})

	t.Run("bad_bitrate_mode", func(t *testing.T) {
		cfg := Default()
		cfg.Capture.BitrateMode = "cq"
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for invalid bitrate_mode")
		}
	})

	t.Run("bad_codec", func(t *testing.T) {
		cfg := Default()
		cfg.Capture.Codec = "h265"
		if err := cfg.Validate(); err == nil {
			t.Fatal("expected error for invalid codec")
		}
	})
}

func TestValidateRejectsInvalidHAURL(t *testing.T) {
	rejected := []struct {
		name string
		url  string
	}{
		{name: "public_ip", url: "http://8.8.8.8:8123"},
		{name: "userinfo_rejected", url: "http://user:pass@192.168.5.100:8123"},
		{name: "file_scheme", url: "file:///etc/passwd"},
		{name: "ftp_scheme", url: "ftp://192.168.5.100:21"},
		{name: "path_prefix_rejected", url: "http://192.168.5.100:8123/api"},
		{name: "query_rejected", url: "http://192.168.5.100:8123?foo=bar"},
		{name: "hostname_rejected", url: "http://ha.example.com:8123"},
		{name: "multicast_rejected", url: "http://224.0.0.1:8123"},
		{name: "invalid_port", url: "http://192.168.5.100:99999"},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			cfg.Remote.HAURL = tc.url
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected Validate() error for ha_base_url=%q, got nil", tc.url)
			}
		})
	}

	// Private LAN and same-host loopback (fnOS NAS local HA) URLs pass Validate().
	for _, validURL := range []string{
		"http://192.168.5.100:8123",
		"http://127.0.0.1:8123",
		"http://localhost:8123",
		"http://[::1]:8123",
		NormalizeHAURL("127.0.0.1:8123"),
		NormalizeHAURL(" 192.168.5.100:8123/ "),
	} {
		cfg := Default()
		cfg.Remote.HAURL = validURL
		if err := cfg.Validate(); err != nil {
			t.Fatalf("expected HA URL %q to pass Validate(), got: %v", validURL, err)
		}
	}

	if got := NormalizeHAURL("127.0.0.1:8123"); got != "http://127.0.0.1:8123" {
		t.Fatalf("NormalizeHAURL(127.0.0.1:8123) = %q, want http://127.0.0.1:8123", got)
	}
	if got := NormalizeHAURL("https://192.168.5.100:8123/"); got != "https://192.168.5.100:8123" {
		t.Fatalf("NormalizeHAURL(https://.../) = %q, want https://192.168.5.100:8123", got)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	// Missing file returns Default() without error.
	missingCfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load missing file returned error: %v", err)
	}
	if !reflect.DeepEqual(missingCfg, Default()) {
		t.Fatalf("Load missing file did not return Default()")
	}

	want := Default()
	want.Device.IP = "192.168.5.20"
	want.Device.ADBPort = 5556
	want.Capture.Resolution = "720P"
	want.Capture.FPS = 25
	want.Capture.BitrateMbps = 6
	want.Remote.HAURL = "http://192.168.5.100:8123"

	if err := Save(path, want); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat saved config failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %o", info.Mode().Perm())
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round-trip mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestSaveFailurePreservesOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	orig := Default()
	orig.Device.IP = "192.168.5.20"
	if err := Save(path, orig); err != nil {
		t.Fatalf("initial Save failed: %v", err)
	}
	origBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read original failed: %v", err)
	}

	// Make directory read-only so CreateTemp fails.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod dir failed: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o700)
	})

	updated := orig
	updated.Device.IP = "192.168.5.99"
	if err := Save(path, updated); err == nil {
		t.Fatal("expected Save into read-only dir to fail, got nil")
	}

	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read after failed Save: %v", err)
	}
	if string(afterBytes) != string(origBytes) {
		t.Fatalf("original file was modified after failed Save")
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.json" {
		t.Fatalf("unexpected files left in dir after failed Save: %v", entries)
	}
}

func TestDefaultRemoteActions(t *testing.T) {
	actions := DefaultRemoteActions()
	if len(actions) != 15 {
		t.Fatalf("expected 15 core actions, got %d", len(actions))
	}

	expectedOptions := map[string]string{
		"power":        "电源",
		"input_switch": "信号源",
		"mute":         "静音",
		"up":           "上",
		"down":         "下",
		"left":         "NAVIGATE_LEFT",
		"right":        "右",
		"ok":           "确认",
		"back":         "返回",
		"home":         "HOMEPAGE",
		"menu":         "菜单",
		"volume_up":    "音量+",
		"volume_down":  "音量-",
		"channel_up":   "频道+",
		"channel_down": "频道-",
	}

	for id, wantOpt := range expectedOptions {
		act, ok := actions[id]
		if !ok {
			t.Fatalf("missing action %q", id)
		}
		if act.Domain != "select" || act.Service != "select_option" {
			t.Fatalf("action %q unexpected service %s.%s", id, act.Domain, act.Service)
		}
		if act.EntityID != DefaultTVSelectEntity {
			t.Fatalf("action %q unexpected entity %q", id, act.EntityID)
		}
		if act.Option != wantOpt {
			t.Fatalf("action %q option = %q, want %q", id, act.Option, wantOpt)
		}
	}
}

func TestAffectsCapture(t *testing.T) {
	base := Default()
	base.Device.IP = "192.168.5.20"

	// Remote-only changes must not trigger capture restart.
	remoteChanged := base
	remoteChanged.Remote.HAURL = "http://192.168.5.100:8123"
	remoteChanged.Remote.Enabled = false
	if AffectsCapture(base, remoteChanged) {
		t.Fatal("expected remote-only change to return AffectsCapture=false")
	}

	// Device change must trigger capture restart.
	deviceChanged := base
	deviceChanged.Device.IP = "192.168.5.21"
	if !AffectsCapture(base, deviceChanged) {
		t.Fatal("expected device IP change to return AffectsCapture=true")
	}

	// Device port change must trigger capture restart.
	portChanged := base
	portChanged.Device.ADBPort = 5556
	if !AffectsCapture(base, portChanged) {
		t.Fatal("expected device port change to return AffectsCapture=true")
	}

	// Capture setting change must trigger capture restart.
	captureChanged := base
	captureChanged.Capture.BitrateMbps = 8
	if !AffectsCapture(base, captureChanged) {
		t.Fatal("expected capture bitrate change to return AffectsCapture=true")
	}

	audioChanged := base
	audioChanged.Capture.AudioEnabled = true
	if !AffectsCapture(base, audioChanged) {
		t.Fatal("expected capture audio_enabled change to return AffectsCapture=true")
	}

	modeChanged := base
	modeChanged.Capture.BitrateMode = BitrateModeVBR
	if !AffectsCapture(base, modeChanged) {
		t.Fatal("expected capture bitrate_mode change to return AffectsCapture=true")
	}
}

func TestLoadLegacyConfigNormalizesOptionalCaptureFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	legacyJSON := `{
  "schema_version": 1,
  "device": { "ip": "192.168.5.20", "adb_port": 5555 },
  "capture": { "resolution": "1080P", "fps": 30, "bitrate_mbps": 4, "codec": "h264" },
  "remote": { "enabled": true, "provider": "home_assistant", "ha_base_url": "", "actions": {} }
}`
	if err := os.WriteFile(path, []byte(legacyJSON), 0o600); err != nil {
		t.Fatalf("write legacy config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load legacy config failed: %v", err)
	}
	if cfg.Capture.IFrameInterval != DefaultIFrameInterval {
		t.Fatalf("IFrameInterval = %d, want %d", cfg.Capture.IFrameInterval, DefaultIFrameInterval)
	}
	if cfg.Capture.BitrateMode != BitrateModeDefault {
		t.Fatalf("BitrateMode = %q, want %q", cfg.Capture.BitrateMode, BitrateModeDefault)
	}
	if cfg.Capture.AudioEnabled {
		t.Fatal("expected AudioEnabled to default to false")
	}
}
