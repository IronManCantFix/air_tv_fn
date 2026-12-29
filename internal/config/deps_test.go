package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckDependenciesMissing(t *testing.T) {
	newAll := func(t *testing.T) DependencyPaths {
		t.Helper()
		dir := t.TempDir()
		mkBin := func(name string) string {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
			return p
		}
		jar := filepath.Join(dir, "scrcpy-server.jar")
		if err := os.WriteFile(jar, []byte("PK\x03\x04jar"), 0o644); err != nil {
			t.Fatalf("write jar: %v", err)
		}
		return DependencyPaths{
			ADB:          mkBin("adb"),
			FFmpeg:       mkBin("ffmpeg"),
			MediaMTX:     mkBin("mediamtx"),
			ScrcpyServer: jar,
		}
	}

	// All present and valid returns nil.
	if err := CheckDependencies(newAll(t)); err != nil {
		t.Fatalf("expected all dependencies valid, got: %v", err)
	}

	cases := []struct {
		name      string
		mutate    func(p *DependencyPaths)
		wantInErr string
	}{
		{
			name:      "missing_adb",
			mutate:    func(p *DependencyPaths) { _ = os.Remove(p.ADB) },
			wantInErr: "adb",
		},
		{
			name:      "non_exec_ffmpeg",
			mutate:    func(p *DependencyPaths) { _ = os.Chmod(p.FFmpeg, 0o644) },
			wantInErr: "ffmpeg",
		},
		{
			name:      "missing_mediamtx",
			mutate:    func(p *DependencyPaths) { _ = os.Remove(p.MediaMTX) },
			wantInErr: "mediamtx",
		},
		{
			name:      "missing_scrcpy_jar",
			mutate:    func(p *DependencyPaths) { _ = os.Remove(p.ScrcpyServer) },
			wantInErr: "scrcpy-server.jar",
		},
		{
			name:      "empty_scrcpy_jar",
			mutate:    func(p *DependencyPaths) { _ = os.WriteFile(p.ScrcpyServer, nil, 0o644) },
			wantInErr: "scrcpy-server.jar",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths := newAll(t)
			tc.mutate(&paths)
			err := CheckDependencies(paths)
			if err == nil {
				t.Fatalf("expected error mentioning %q, got nil", tc.wantInErr)
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("expected error %q to contain %q", err.Error(), tc.wantInErr)
			}
		})
	}
}
