package screenshot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func samplePNG(payload string) []byte {
	out := append([]byte(nil), pngMagic...)
	return append(out, []byte(payload)...)
}

func TestTakeWritesAtomicPNG(t *testing.T) {
	dir := t.TempDir()
	fixedNow := time.Date(2026, 12, 29, 14, 5, 9, 123_000_000, time.UTC)

	var seq int
	svc := NewService(dir, func(ctx context.Context) ([]byte, error) {
		seq++
		if seq == 1 {
			return samplePNG("frame-one"), nil
		}
		return samplePNG("frame-two"), nil
	}, func() time.Time {
		return fixedNow
	})

	snap1, err := svc.Take(context.Background())
	if err != nil {
		t.Fatalf("first Take failed: %v", err)
	}
	if snap1.Name != "20261229-140509-123.png" {
		t.Fatalf("first name = %q, want 20261229-140509-123.png", snap1.Name)
	}
	if snap1.Size != int64(len(samplePNG("frame-one"))) {
		t.Fatalf("first size = %d, want %d", snap1.Size, len(samplePNG("frame-one")))
	}

	// Same-millisecond rapid second take must not overwrite the first file.
	snap2, err := svc.Take(context.Background())
	if err != nil {
		t.Fatalf("second Take failed: %v", err)
	}
	if snap2.Name == snap1.Name {
		t.Fatalf("rapid Take overwrote filename %q", snap1.Name)
	}
	if snap2.Name != "20261229-140509-124.png" {
		t.Fatalf("second name = %q, want 20261229-140509-124.png", snap2.Name)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 files without temp leftovers, got %d", len(entries))
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("unexpected temp file left behind: %s", entry.Name())
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatalf("entry.Info: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("file %s permissions = %o, want 0600", entry.Name(), perm)
		}
	}

	got1, err := os.ReadFile(filepath.Join(dir, snap1.Name))
	if err != nil {
		t.Fatalf("read snap1: %v", err)
	}
	if !bytes.Equal(got1, samplePNG("frame-one")) {
		t.Fatalf("snap1 content overwritten: got %q", got1)
	}

	got2, err := os.ReadFile(filepath.Join(dir, snap2.Name))
	if err != nil {
		t.Fatalf("read snap2: %v", err)
	}
	if !bytes.Equal(got2, samplePNG("frame-two")) {
		t.Fatalf("snap2 content mismatch: got %q", got2)
	}
}

func TestTakeNoPartialFileOnWriteError(t *testing.T) {
	t.Run("missing parent directory", func(t *testing.T) {
		base := t.TempDir()
		missingDir := filepath.Join(base, "no-such-parent", "screenshots")
		svc := NewService(missingDir, func(ctx context.Context) ([]byte, error) {
			return samplePNG("data"), nil
		}, time.Now)

		if _, err := svc.Take(context.Background()); err == nil {
			t.Fatal("expected error for missing parent directory")
		}
		entries, err := os.ReadDir(base)
		if err != nil {
			t.Fatalf("ReadDir base: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected no files created in base dir, got %d", len(entries))
		}
	})

	t.Run("read-only directory", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory write permissions")
		}
		roDir := t.TempDir()
		if err := os.Chmod(roDir, 0o500); err != nil {
			t.Fatalf("chmod roDir: %v", err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(roDir, 0o700)
		})

		svc := NewService(roDir, func(ctx context.Context) ([]byte, error) {
			return samplePNG("data"), nil
		}, time.Now)

		if _, err := svc.Take(context.Background()); err == nil {
			t.Fatal("expected error for read-only directory")
		}
		entries, err := os.ReadDir(roDir)
		if err != nil {
			t.Fatalf("ReadDir roDir: %v", err)
		}
		if len(entries) != 0 {
			t.Fatalf("expected no partial files in roDir, got %d", len(entries))
		}
	})
}

func TestTakeRejectsInvalidPNG(t *testing.T) {
	dir := t.TempDir()
	cases := [][]byte{
		nil,
		{},
		[]byte("not a png"),
		[]byte("\x89PNG\r\n"), // truncated magic
		[]byte("GIF89a......"),
	}

	for _, payload := range cases {
		svc := NewService(dir, func(ctx context.Context) ([]byte, error) {
			return payload, nil
		}, time.Now)

		_, err := svc.Take(context.Background())
		if !errors.Is(err, ErrInvalidPNG) {
			t.Fatalf("Take(%q) err = %v, want ErrInvalidPNG", payload, err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no files written for invalid PNG, got %d", len(entries))
	}
}

func TestOpenRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	validName := "20261229-140509-123.png"
	wantData := samplePNG("valid")
	if err := os.WriteFile(filepath.Join(dir, validName), wantData, 0o600); err != nil {
		t.Fatalf("write valid screenshot: %v", err)
	}

	svc := NewService(dir, nil, time.Now)

	badNames := []string{
		"",
		"../secret.png",
		"../20261229-140509-123.png",
		"%2e%2e/20261229-140509-123.png",
		"%2e%2e",
		"sub/20261229-140509-123.png",
		`sub\20261229-140509-123.png`,
		`/etc/passwd`,
		`20261229-140509-123.png.tmp`,
		`arbitrary.png`,
		`20261229-140509-12.png`,
	}
	for _, name := range badNames {
		rc, err := svc.Open(name)
		if rc != nil {
			_ = rc.Close()
		}
		if !errors.Is(err, ErrInvalidName) {
			t.Errorf("Open(%q) err = %v, want ErrInvalidName", name, err)
		}
	}

	rc, err := svc.Open(validName)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", validName, err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read valid screenshot: %v", err)
	}
	if !bytes.Equal(got, wantData) {
		t.Fatalf("Open(%q) content mismatch", validName)
	}
}

func TestOpenRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "screenshots")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir screenshot dir: %v", err)
	}

	outsidePath := filepath.Join(base, "outside.png")
	outsideData := samplePNG("outside")
	if err := os.WriteFile(outsidePath, outsideData, 0o600); err != nil {
		t.Fatalf("write outside PNG: %v", err)
	}

	name := "20261229-140509-123.png"
	if err := os.Symlink(outsidePath, filepath.Join(dir, name)); err != nil {
		t.Fatalf("create escaping symlink: %v", err)
	}

	svc := NewService(dir, nil, time.Now)
	rc, err := svc.Open(name)
	if rc != nil {
		defer rc.Close()
	}
	if err == nil {
		got, readErr := io.ReadAll(rc)
		if readErr != nil {
			t.Fatalf("read escaping symlink: %v", readErr)
		}
		if !bytes.Equal(got, outsideData) {
			t.Fatalf("Open read unexpected content %q, want outside content %q", got, outsideData)
		}
		t.Fatalf("Open returned outside content %q; want rejection", got)
	}
	if rc != nil {
		t.Fatal("Open returned a non-nil reader for an escaping symlink")
	}
}

func TestListOnlyPNG(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(dir, nil, time.Now)

	// Empty directory must return an empty slice, not an error.
	empty, err := svc.List()
	if err != nil {
		t.Fatalf("List empty dir failed: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", empty)
	}

	// Populate valid screenshots alongside ignored files and subdirectories.
	files := map[string][]byte{
		"20261229-100000-001.png": samplePNG("older"),
		"20261229-120000-500.png": samplePNG("newest"),
		"20261229-110000-050.png": samplePNG("middle"),
		"notes.txt":               []byte("ignore"),
		"random.png":              samplePNG("bad-name"),
		".airtv-screenshot-1.tmp": samplePNG("temp"),
		"20261229-120000-999.jpg": []byte("jpeg"),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "20261229-130000-000.png"), 0o755); err != nil {
		t.Fatalf("mkdir disguised dir: %v", err)
	}

	list, err := svc.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}

	wantOrder := []string{
		"20261229-120000-500.png",
		"20261229-110000-050.png",
		"20261229-100000-001.png",
	}
	if len(list) != len(wantOrder) {
		t.Fatalf("List len = %d, want %d (%#v)", len(list), len(wantOrder), list)
	}
	for i, want := range wantOrder {
		if list[i].Name != want {
			t.Errorf("list[%d].Name = %q, want %q", i, list[i].Name, want)
		}
		if list[i].Size <= 0 {
			t.Errorf("list[%d].Size = %d, want > 0", i, list[i].Size)
		}
	}
}

func TestTakeUsesScreencapOutput(t *testing.T) {
	dir := t.TempDir()
	// Include LF/CRLF bytes after PNG magic to verify binary output is preserved verbatim.
	rawScreencap := append(samplePNG("binary\r\n\n\x00\xff"), 0x01, 0x02, 0x03)

	var calls atomic.Int32
	svc := NewService(dir, func(ctx context.Context) ([]byte, error) {
		calls.Add(1)
		if ctx == nil {
			t.Error("expected non-nil context")
		}
		return rawScreencap, nil
	}, func() time.Time {
		return time.Date(2026, 12, 29, 15, 30, 0, 7_000_000, time.UTC)
	})

	snap, err := svc.Take(context.Background())
	if err != nil {
		t.Fatalf("Take failed: %v", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("capture called %d times, want 1", got)
	}

	rc, err := svc.Open(snap.Name)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", snap.Name, err)
	}
	defer rc.Close()

	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if !bytes.Equal(got, rawScreencap) {
		t.Fatalf("stored PNG bytes differ from screencap output: got %x, want %x", got, rawScreencap)
	}
}
