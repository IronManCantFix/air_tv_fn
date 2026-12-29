package logging

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestLoggerRotates(t *testing.T) {
	dir := t.TempDir()
	const (
		maxBytes int64 = 512
		maxFiles       = 3
	)

	logger, closer, err := NewLogger(Options{
		Dir:      dir,
		MaxBytes: maxBytes,
		MaxFiles: maxFiles,
		Level:    slog.LevelInfo,
	})
	if err != nil {
		t.Fatalf("NewLogger failed: %v", err)
	}

	for i := 0; i < 25; i++ {
		logger.Info("pipeline event", "seq", i, "payload", strings.Repeat("x", 40))
	}
	logger.Info("final-log-marker", "final", true)

	if err := closer.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	// Closing twice must be idempotent.
	if err := closer.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	if len(entries) < 2 {
		t.Fatalf("expected rotated files, got %d", len(entries))
	}
	if len(entries) > maxFiles {
		t.Fatalf("expected at most %d files, got %d", maxFiles, len(entries))
	}

	expectedNames := []string{"airtv.log", "airtv.log.1", "airtv.log.2"}
	for _, name := range expectedNames {
		p := filepath.Join(dir, name)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("expected file %s to exist: %v", name, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("file %s permissions = %o, want 0600", name, perm)
		}
		if info.Size() == 0 || info.Size() > maxBytes {
			t.Errorf("file %s size = %d, want in (0, %d]", name, info.Size(), maxBytes)
		}
	}

	// Verify final line is preserved and valid JSON in the active log file.
	activePath := filepath.Join(dir, "airtv.log")
	f, err := os.Open(activePath)
	if err != nil {
		t.Fatalf("open active log: %v", err)
	}
	defer f.Close()

	var lastLine string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("invalid JSON log line %q: %v", line, err)
		}
		lastLine = line
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan active log: %v", err)
	}
	if !strings.Contains(lastLine, "final-log-marker") {
		t.Fatalf("expected final line to contain final-log-marker, got %q", lastLine)
	}
}

func TestLoggerDefaultsAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	logger, closer, err := NewLogger(Options{
		Dir:      dir,
		MaxBytes: 1024,
		MaxFiles: 4,
	})
	if err != nil {
		t.Fatalf("NewLogger failed: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				logger.Info("concurrent write", "worker", id, "iter", i)
			}
		}(g)
	}
	wg.Wait()

	if err := closer.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	info, err := os.Stat(filepath.Join(dir, "airtv.log"))
	if err != nil {
		t.Fatalf("stat default log file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("default log file permissions = %o, want 0600", perm)
	}
}

func TestLoggerRejectsInvalidOptions(t *testing.T) {
	if _, _, err := NewLogger(Options{}); err == nil {
		t.Fatal("expected error for empty Dir")
	}
	if _, _, err := NewLogger(Options{Dir: t.TempDir(), Filename: "../escape.log"}); err == nil {
		t.Fatal("expected error for path-traversal Filename")
	}
}
