package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/IronManCantFix/air_tv_fn/internal/config"
)

const (
	envAppDest         = "TRIM_APPDEST"
	envPkgEtc          = "TRIM_PKGETC"
	envPkgVar          = "TRIM_PKGVAR"
	envPkgTmp          = "TRIM_PKGTMP"
	envPkgHome         = "TRIM_PKGHOME"
	envDataSharePaths  = "TRIM_DATA_SHARE_PATHS"
	screenshotsSubPath = "airtv/screenshots"
)

// Paths holds all resolved runtime directories injected by fnOS.
type Paths struct {
	AppDest        string
	ConfigDir      string
	VarDir         string
	TmpDir         string
	HomeDir        string
	ScreenshotsDir string
}

// PathsFromEnv resolves all required fnOS package environment variables.
// Missing any required variable returns an error naming the missing variable.
func PathsFromEnv() (Paths, error) {
	appDest, err := requireEnv(envAppDest)
	if err != nil {
		return Paths{}, err
	}
	cfgDir, err := requireEnv(envPkgEtc)
	if err != nil {
		return Paths{}, err
	}
	varDir, err := requireEnv(envPkgVar)
	if err != nil {
		return Paths{}, err
	}
	tmpDir, err := requireEnv(envPkgTmp)
	if err != nil {
		return Paths{}, err
	}
	homeDir, err := requireEnv(envPkgHome)
	if err != nil {
		return Paths{}, err
	}
	rawShares, err := requireEnv(envDataSharePaths)
	if err != nil {
		return Paths{}, err
	}

	screenshotsDir, err := resolveScreenshotsDir(rawShares)
	if err != nil {
		return Paths{}, err
	}

	return Paths{
		AppDest:        filepath.Clean(appDest),
		ConfigDir:      filepath.Clean(cfgDir),
		VarDir:         filepath.Clean(varDir),
		TmpDir:         filepath.Clean(tmpDir),
		HomeDir:        filepath.Clean(homeDir),
		ScreenshotsDir: screenshotsDir,
	}, nil
}

func requireEnv(name string) (string, error) {
	val := strings.TrimSpace(os.Getenv(name))
	if val == "" {
		return "", fmt.Errorf("missing required environment variable %s", name)
	}
	return val, nil
}

func resolveScreenshotsDir(raw string) (string, error) {
	parts := strings.Split(raw, ":")
	var cleaned []string
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		clean := filepath.Clean(trimmed)
		slash := filepath.ToSlash(clean)
		if slash == screenshotsSubPath || strings.HasSuffix(slash, "/"+screenshotsSubPath) {
			return clean, nil
		}
		cleaned = append(cleaned, clean)
	}
	if len(cleaned) == 0 {
		return "", fmt.Errorf("invalid environment variable %s: no share paths present", envDataSharePaths)
	}

	first := cleaned[0]
	slash := filepath.ToSlash(first)
	if slash == "airtv" || strings.HasSuffix(slash, "/airtv") {
		return filepath.Join(first, "screenshots"), nil
	}
	return filepath.Join(first, "airtv", "screenshots"), nil
}

// DependencyPaths returns the staged paths of runtime binaries and scrcpy-server.jar
// under AppDest, matching the layout assembled by scripts/build-fnos.sh.
func (p Paths) DependencyPaths() config.DependencyPaths {
	return config.DependencyPaths{
		ADB:          filepath.Join(p.AppDest, "bin", "adb"),
		FFmpeg:       filepath.Join(p.AppDest, "bin", "ffmpeg"),
		MediaMTX:     filepath.Join(p.AppDest, "bin", "mediamtx"),
		ScrcpyServer: filepath.Join(p.AppDest, "share", "scrcpy-server.jar"),
	}
}

// BinaryPath returns the AIR_TV executable that one-click updates replace.
func (p Paths) BinaryPath() string {
	return filepath.Join(p.AppDest, "bin", "airtv")
}

// ConfigPath returns the JSON configuration file path ($TRIM_PKGETC/config.json).
func (p Paths) ConfigPath() string {
	return filepath.Join(p.ConfigDir, "config.json")
}

// HATokenPath returns the Home Assistant Bearer token file path ($TRIM_PKGETC/ha-token).
func (p Paths) HATokenPath() string {
	return filepath.Join(p.ConfigDir, "ha-token")
}

// StatePath returns the persisted desired-state file path ($TRIM_PKGVAR/state.json).
func (p Paths) StatePath() string {
	return filepath.Join(p.VarDir, "state.json")
}

// LogDir returns the structured log directory path ($TRIM_PKGVAR/logs).
func (p Paths) LogDir() string {
	return filepath.Join(p.VarDir, "logs")
}

// SocketPath returns the fnOS gateway Unix domain socket path ($TRIM_APPDEST/airtv.sock).
func (p Paths) SocketPath() string {
	return filepath.Join(p.AppDest, "airtv.sock")
}
