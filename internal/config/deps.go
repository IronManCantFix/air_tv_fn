package config

import (
	"fmt"
	"os"
)

// DependencyPaths lists the external binaries and scrcpy server jar required at runtime.
type DependencyPaths struct {
	ADB          string
	FFmpeg       string
	MediaMTX     string
	ScrcpyServer string
}

// CheckDependencies verifies without executing any subprocess that all required
// binaries are executable files and scrcpy-server.jar is readable and non-empty.
func CheckDependencies(paths DependencyPaths) error {
	bins := []struct {
		name string
		path string
	}{
		{name: "adb", path: paths.ADB},
		{name: "ffmpeg", path: paths.FFmpeg},
		{name: "mediamtx", path: paths.MediaMTX},
	}

	for _, b := range bins {
		if err := checkExecutable(b.name, b.path); err != nil {
			return err
		}
	}
	if err := checkReadableFile("scrcpy-server.jar", paths.ScrcpyServer); err != nil {
		return err
	}
	return nil
}

func checkExecutable(name, path string) error {
	if path == "" {
		return fmt.Errorf("missing %s: path is empty", name)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("missing %s: %w", name, err)
	}
	if info.IsDir() {
		return fmt.Errorf("invalid %s: %s is a directory", name, path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not executable: %s", name, path)
	}
	return nil
}

func checkReadableFile(name, path string) error {
	if path == "" {
		return fmt.Errorf("missing %s: path is empty", name)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("missing %s: %w", name, err)
	}
	if info.IsDir() {
		return fmt.Errorf("invalid %s: %s is a directory", name, path)
	}
	if info.Size() == 0 {
		return fmt.Errorf("%s is empty: %s", name, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%s is not readable: %w", name, err)
	}
	_ = f.Close()
	return nil
}
