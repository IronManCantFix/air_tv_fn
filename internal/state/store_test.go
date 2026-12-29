package state

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestLoadMissingDefaultsToRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store := NewStore(path)

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load missing file error: %v", err)
	}
	if got != DesiredRunning {
		t.Fatalf("got %q, want %q", got, DesiredRunning)
	}
}

func TestSetStoppedPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store := NewStore(path)

	if err := store.Set(DesiredStopped); err != nil {
		t.Fatalf("Set(stopped) error: %v", err)
	}

	reloaded := NewStore(path)
	got, err := reloaded.Load()
	if err != nil {
		t.Fatalf("Load after reopen error: %v", err)
	}
	if got != DesiredStopped {
		t.Fatalf("got %q, want %q", got, DesiredStopped)
	}

	if err := reloaded.Set(DesiredRunning); err != nil {
		t.Fatalf("Set(running) error: %v", err)
	}
	got, err = NewStore(path).Load()
	if err != nil {
		t.Fatalf("Load after running error: %v", err)
	}
	if got != DesiredRunning {
		t.Fatalf("got %q, want %q", got, DesiredRunning)
	}
}

func TestSetRejectsUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store := NewStore(path)

	for _, bad := range []DesiredState{"", "paused", "RUNNING", "unknown"} {
		if err := store.Set(bad); err == nil {
			t.Fatalf("expected error for unknown state %q, got nil", bad)
		}
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected no state file to be written on invalid Set, stat err=%v", err)
	}
}

func TestSetAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	store := NewStore(path)

	if err := store.Set(DesiredStopped); err != nil {
		t.Fatalf("initial Set failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat state file failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %o", info.Mode().Perm())
	}

	// Concurrent Set calls must not corrupt the JSON or leave temp files behind.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		st := DesiredRunning
		if i%2 == 0 {
			st = DesiredStopped
		}
		go func(v DesiredState) {
			defer wg.Done()
			if err := store.Set(v); err != nil {
				t.Errorf("concurrent Set(%q) failed: %v", v, err)
			}
		}(st)
	}
	wg.Wait()

	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load after concurrent Set failed: %v", err)
	}
	if got != DesiredRunning && got != DesiredStopped {
		t.Fatalf("unexpected state after concurrent Set: %q", got)
	}

	// Verify failed atomic write preserves original file and leaves no temp file.
	if err := store.Set(DesiredStopped); err != nil {
		t.Fatalf("Set(stopped) before read-only check failed: %v", err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod dir failed: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o700)
	})

	if err := store.Set(DesiredRunning); err == nil {
		t.Fatal("expected Set into read-only directory to fail")
	}

	got, err = store.Load()
	if err != nil {
		t.Fatalf("Load after failed Set error: %v", err)
	}
	if got != DesiredStopped {
		t.Fatalf("state changed after failed Set: got %q, want %q", got, DesiredStopped)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("unexpected temp files left behind: %v", entries)
	}
}
