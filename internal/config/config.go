package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const (
	// CurrentSchemaVersion is the active JSON configuration schema version.
	CurrentSchemaVersion = 1
	// DefaultADBPort is the default ADB-over-TCP port on Android TV.
	DefaultADBPort = 5555
	// DefaultTVSelectEntity is the primary xiaomi_miot select entity for IR remote control.
	DefaultTVSelectEntity = "select.remote_ir_1936366888175165441"
	// MinBitrateMbps is the minimum allowed H.264 video bitrate in Mbps.
	MinBitrateMbps = 2
	// MaxBitrateMbps is the maximum allowed H.264 video bitrate in Mbps.
	MaxBitrateMbps = 20
	// DefaultIFrameInterval is the default keyframe interval in seconds.
	DefaultIFrameInterval = 2
	// BitrateModeDefault lets the TV hardware encoder pick its default rate control.
	BitrateModeDefault = "default"
	// BitrateModeVBR requests variable bitrate mode (Android MediaCodec BITRATE_MODE_VBR = 1).
	BitrateModeVBR = "vbr"
	// BitrateModeCBR requests constant bitrate mode (Android MediaCodec BITRATE_MODE_CBR = 2).
	BitrateModeCBR = "cbr"
)

// Config holds the persisted AIR_TV application configuration.
type Config struct {
	SchemaVersion int           `json:"schema_version"`
	Device        DeviceConfig  `json:"device"`
	Capture       CaptureConfig `json:"capture"`
	Remote        RemoteConfig  `json:"remote"`
}

// DeviceConfig identifies the target Android TV reachable over LAN ADB.
type DeviceConfig struct {
	IP      string `json:"ip"`
	ADBPort int    `json:"adb_port"`
}

// CaptureConfig controls scrcpy video and optional audio capture parameters.
type CaptureConfig struct {
	Resolution     string `json:"resolution"`
	FPS            int    `json:"fps"`
	BitrateMbps    int    `json:"bitrate_mbps"`
	Codec          string `json:"codec"`
	IFrameInterval int    `json:"i_frame_interval,omitempty"`
	BitrateMode    string `json:"bitrate_mode,omitempty"`
	AudioEnabled   bool   `json:"audio_enabled,omitempty"`
}

// EffectiveIFrameInterval returns the configured keyframe interval or the default (2s)
// when loading legacy configs that predate the field.
func (c CaptureConfig) EffectiveIFrameInterval() int {
	if c.IFrameInterval == 0 {
		return DefaultIFrameInterval
	}
	return c.IFrameInterval
}

// EffectiveBitrateMode returns the configured bitrate mode or "default" for legacy configs.
func (c CaptureConfig) EffectiveBitrateMode() string {
	if c.BitrateMode == "" {
		return BitrateModeDefault
	}
	return c.BitrateMode
}

// Normalize fills zero-value optional fields with safe defaults for backward compatibility.
func (c *CaptureConfig) Normalize() {
	if c.IFrameInterval == 0 {
		c.IFrameInterval = DefaultIFrameInterval
	}
	if strings.TrimSpace(c.BitrateMode) == "" {
		c.BitrateMode = BitrateModeDefault
	} else {
		c.BitrateMode = strings.ToLower(strings.TrimSpace(c.BitrateMode))
	}
}

// RemoteConfig configures the Home Assistant IR remote adapter.
type RemoteConfig struct {
	Enabled  bool                          `json:"enabled"`
	Provider string                        `json:"provider"`
	HAURL    string                        `json:"ha_base_url"`
	Actions  map[string]RemoteActionConfig `json:"actions"`
}

// RemoteActionConfig maps a fixed UI Action ID to a whitelisted Home Assistant service call.
type RemoteActionConfig struct {
	Domain   string `json:"domain"`
	Service  string `json:"service"`
	EntityID string `json:"entity_id"`
	Option   string `json:"option,omitempty"`
	Value    *int   `json:"value,omitempty"`
}

// ValidateOptions customizes validation behavior for testing or local debugging.
type ValidateOptions struct {
	AllowLoopbackHA bool
}

var saveMu sync.Mutex

// Default returns a valid baseline configuration with an unconfigured TV IP and HA URL.
func Default() Config {
	return Config{
		SchemaVersion: CurrentSchemaVersion,
		Device: DeviceConfig{
			IP:      "",
			ADBPort: DefaultADBPort,
		},
		Capture: CaptureConfig{
			Resolution:     "1080P",
			FPS:            30,
			BitrateMbps:    4,
			Codec:          "h264",
			IFrameInterval: DefaultIFrameInterval,
			BitrateMode:    BitrateModeDefault,
			AudioEnabled:   false,
		},
		Remote: RemoteConfig{
			Enabled:  true,
			Provider: "home_assistant",
			HAURL:    "",
			Actions:  DefaultRemoteActions(),
		},
	}
}

// DefaultRemoteActions returns the 15 core v1 remote actions mapped to the default
// xiaomi_miot select entity, preserving exact option names such as NAVIGATE_LEFT and HOMEPAGE.
func DefaultRemoteActions() map[string]RemoteActionConfig {
	selectOpt := func(option string) RemoteActionConfig {
		return RemoteActionConfig{
			Domain:   "select",
			Service:  "select_option",
			EntityID: DefaultTVSelectEntity,
			Option:   option,
		}
	}

	return map[string]RemoteActionConfig{
		"power":        selectOpt("电源"),
		"input_switch": selectOpt("信号源"),
		"mute":         selectOpt("静音"),
		"up":           selectOpt("上"),
		"down":         selectOpt("下"),
		"left":         selectOpt("NAVIGATE_LEFT"),
		"right":        selectOpt("右"),
		"ok":           selectOpt("确认"),
		"back":         selectOpt("返回"),
		"home":         selectOpt("HOMEPAGE"),
		"menu":         selectOpt("菜单"),
		"volume_up":    selectOpt("音量+"),
		"volume_down":  selectOpt("音量-"),
		"channel_up":   selectOpt("频道+"),
		"channel_down": selectOpt("频道-"),
	}
}

// MaxSize maps the configured resolution preset to scrcpy's max_size parameter.
func (c CaptureConfig) MaxSize() int {
	switch c.Resolution {
	case "720P":
		return 1280
	case "1080P":
		return 1920
	case "4K":
		return 3840
	default:
		return 0
	}
}

// AffectsCapture reports whether switching from prev to next requires restarting
// the video capture pipeline. Remote-only changes return false.
func AffectsCapture(prev, next Config) bool {
	return prev.Device != next.Device || prev.Capture != next.Capture
}

// Validate checks the configuration using strict production rules.
func (c Config) Validate() error {
	return c.ValidateWithOptions(ValidateOptions{})
}

// ValidateWithOptions checks all fields, optionally permitting loopback HA URLs in unit tests.
func (c Config) ValidateWithOptions(opts ValidateOptions) error {
	if c.SchemaVersion != CurrentSchemaVersion {
		return fmt.Errorf("unsupported schema_version %d (expected %d)", c.SchemaVersion, CurrentSchemaVersion)
	}

	if err := validateDevice(c.Device); err != nil {
		return err
	}
	if err := validateCapture(c.Capture); err != nil {
		return err
	}
	if err := validateRemote(c.Remote, opts); err != nil {
		return err
	}
	return nil
}

func validateDevice(d DeviceConfig) error {
	if d.ADBPort < 1 || d.ADBPort > 65535 {
		return fmt.Errorf("invalid device.adb_port %d: must be in 1..65535", d.ADBPort)
	}
	if d.IP == "" {
		return nil
	}
	if err := validateLANUnicastIP(d.IP, false); err != nil {
		return fmt.Errorf("invalid device.ip %q: %w", d.IP, err)
	}
	return nil
}

func validateCapture(c CaptureConfig) error {
	if c.MaxSize() == 0 {
		return fmt.Errorf("invalid capture.resolution %q: must be 720P, 1080P, or 4K", c.Resolution)
	}
	switch c.FPS {
	case 15, 25, 30:
	default:
		return fmt.Errorf("invalid capture.fps %d: must be 15, 25, or 30", c.FPS)
	}
	if c.BitrateMbps < MinBitrateMbps || c.BitrateMbps > MaxBitrateMbps {
		return fmt.Errorf("invalid capture.bitrate_mbps %d: must be in %d..%d", c.BitrateMbps, MinBitrateMbps, MaxBitrateMbps)
	}
	if c.Codec != "h264" {
		return fmt.Errorf("invalid capture.codec %q: must be h264", c.Codec)
	}
	switch c.EffectiveIFrameInterval() {
	case 2, 4, 6:
	default:
		return fmt.Errorf("invalid capture.i_frame_interval %d: must be 2, 4, or 6", c.IFrameInterval)
	}
	switch c.EffectiveBitrateMode() {
	case BitrateModeDefault, BitrateModeVBR, BitrateModeCBR:
	default:
		return fmt.Errorf("invalid capture.bitrate_mode %q: must be default, vbr, or cbr", c.BitrateMode)
	}
	return nil
}

func validateRemote(r RemoteConfig, opts ValidateOptions) error {
	if r.Provider != "" && r.Provider != "home_assistant" {
		return fmt.Errorf("invalid remote.provider %q: must be home_assistant", r.Provider)
	}
	if r.Enabled && r.Provider == "" {
		return errors.New("invalid remote.provider: must be home_assistant when remote is enabled")
	}
	if r.HAURL != "" {
		if err := validateHAURL(r.HAURL, opts.AllowLoopbackHA); err != nil {
			return fmt.Errorf("invalid remote.ha_base_url: %w", err)
		}
	}
	for id, act := range r.Actions {
		if strings.TrimSpace(id) == "" {
			return errors.New("invalid remote.actions: empty action key")
		}
		if err := validateRemoteAction(id, act); err != nil {
			return err
		}
	}
	return nil
}

// NormalizeHAURL trims whitespace, strips a trailing slash, and prepends http://
// when the user enters a bare host:port such as "127.0.0.1:8123" or "192.168.5.100:8123".
func NormalizeHAURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") && !strings.HasPrefix(strings.ToLower(s), "file:") {
		s = "http://" + s
	}
	return strings.TrimRight(s, "/")
}

func validateHAURL(raw string, _ bool) error {
	if strings.TrimSpace(raw) != raw {
		return errors.New("must not contain leading or trailing whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported scheme %q: must be http or https", u.Scheme)
	}
	if u.User != nil {
		return errors.New("userinfo is not allowed")
	}
	if u.Opaque != "" {
		return errors.New("opaque URL is not allowed")
	}
	if u.Host == "" {
		return errors.New("host is required")
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("path %q is not allowed", u.Path)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("query and fragment are not allowed")
	}
	if portStr := u.Port(); portStr != "" {
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			return fmt.Errorf("invalid port %q", portStr)
		}
	}

	host := u.Hostname()
	if host == "" {
		return errors.New("host is required")
	}
	// Home Assistant frequently runs on the same fnOS NAS host (127.0.0.1 / localhost)
	// or on a LAN host; allow loopback and private/link-local unicast while rejecting public IPs.
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	return validateLANUnicastIP(host, true)
}

func validateLANUnicastIP(raw string, allowLoopback bool) error {
	if strings.TrimSpace(raw) != raw {
		return errors.New("must not contain whitespace")
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return fmt.Errorf("must be a valid IP address: %w", err)
	}
	if addr.Zone() != "" {
		return errors.New("IP zone identifier is not allowed")
	}
	if addr.Is4In6() {
		return errors.New("IPv4-mapped IPv6 address is not allowed")
	}
	if addr.IsUnspecified() || addr.IsMulticast() {
		return errors.New("must be a unicast address")
	}
	if addr.IsLoopback() {
		if allowLoopback {
			return nil
		}
		return errors.New("loopback address is not allowed")
	}
	if !addr.IsPrivate() && !addr.IsLinkLocalUnicast() {
		return errors.New("must be a private or link-local LAN address")
	}
	return nil
}

func validateRemoteAction(id string, act RemoteActionConfig) error {
	switch {
	case act.Domain == "select" && act.Service == "select_option":
		if err := validateEntityID("select", act.EntityID); err != nil {
			return fmt.Errorf("invalid remote.actions[%q]: %w", id, err)
		}
		if strings.TrimSpace(act.Option) == "" {
			return fmt.Errorf("invalid remote.actions[%q]: option is required for select.select_option", id)
		}
		if act.Value != nil {
			return fmt.Errorf("invalid remote.actions[%q]: value is not allowed for select.select_option", id)
		}
	case act.Domain == "button" && act.Service == "press":
		if err := validateEntityID("button", act.EntityID); err != nil {
			return fmt.Errorf("invalid remote.actions[%q]: %w", id, err)
		}
		if act.Value != nil {
			return fmt.Errorf("invalid remote.actions[%q]: value is not allowed for button.press", id)
		}
	case act.Domain == "number" && act.Service == "set_value":
		if err := validateEntityID("number", act.EntityID); err != nil {
			return fmt.Errorf("invalid remote.actions[%q]: %w", id, err)
		}
		if act.Value != nil && (*act.Value < 1 || *act.Value > 20) {
			return fmt.Errorf("invalid remote.actions[%q]: value %d must be in 1..20", id, *act.Value)
		}
	default:
		return fmt.Errorf("invalid remote.actions[%q]: unsupported service %s.%s", id, act.Domain, act.Service)
	}
	return nil
}

func validateEntityID(domain, entityID string) error {
	prefix := domain + "."
	if !strings.HasPrefix(entityID, prefix) || len(entityID) == len(prefix) {
		return fmt.Errorf("entity_id %q must start with %q", entityID, prefix)
	}
	if strings.ContainsAny(entityID, " \t\r\n/?#\\") {
		return fmt.Errorf("entity_id %q contains illegal characters", entityID)
	}
	return nil
}

// Load reads and validates configuration from path. If the file does not exist,
// Load returns Default() and a nil error. If the file is corrupt or invalid,
// Load returns Default() alongside the error so callers can fall back safely.
func Load(path string) (Config, error) {
	return LoadWithOptions(path, ValidateOptions{})
}

// LoadWithOptions behaves like Load with custom validation options.
func LoadWithOptions(path string, opts ValidateOptions) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Default(), nil
		}
		return Default(), fmt.Errorf("read config %s: %w", path, err)
	}

	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Default(), fmt.Errorf("parse config %s: %w", path, err)
	}
	cfg.Capture.Normalize()
	if err := cfg.ValidateWithOptions(opts); err != nil {
		return Default(), fmt.Errorf("validate config %s: %w", path, err)
	}
	return cfg, nil
}

// Save validates and atomically persists cfg to path with mode 0600.
func Save(path string, cfg Config) error {
	return SaveWithOptions(path, cfg, ValidateOptions{})
}

// SaveWithOptions validates with opts and atomically persists cfg to path with mode 0600.
func SaveWithOptions(path string, cfg Config, opts ValidateOptions) error {
	cfg.Capture.Normalize()
	if err := cfg.ValidateWithOptions(opts); err != nil {
		return err
	}

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	data = append(data, '\n')

	saveMu.Lock()
	defer saveMu.Unlock()

	return writeFileAtomic(path, data, 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp config: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp config to %s: %w", path, err)
	}
	cleanup = false
	return nil
}
