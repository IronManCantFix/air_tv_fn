package screenshot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	// ErrInvalidName indicates a screenshot filename that fails strict validation.
	ErrInvalidName = errors.New("invalid screenshot name")
	// ErrInvalidPNG indicates capture output missing the PNG file signature.
	ErrInvalidPNG = errors.New("invalid png data")
)

var (
	pngMagic    = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	validNameRe = regexp.MustCompile(`^\d{8}-\d{6}-\d{3}\.png$`)
)

// Snapshot describes a stored screenshot file.
type Snapshot struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"createdAt"`
}

// Service captures, atomically persists, lists, and opens screenshots in a fixed directory.
type Service struct {
	dir     string
	capture func(context.Context) ([]byte, error)
	now     func() time.Time
	mu      sync.Mutex
}

// NewService creates a screenshot Service writing to dir using capture and clock now.
func NewService(dir string, capture func(context.Context) ([]byte, error), now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{
		dir:     dir,
		capture: capture,
		now:     now,
	}
}

// Take invokes the configured capture function, validates the PNG header, and
// atomically writes a uniquely named YYYYMMDD-HHMMSS-mmm.png file into dir.
func (s *Service) Take(ctx context.Context) (Snapshot, error) {
	if strings.TrimSpace(s.dir) == "" {
		return Snapshot{}, errors.New("screenshot directory is empty")
	}
	if s.capture == nil {
		return Snapshot{}, errors.New("screenshot capture function is nil")
	}

	data, err := s.capture(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	if len(data) < len(pngMagic) || !bytes.Equal(data[:len(pngMagic)], pngMagic) {
		return Snapshot{}, ErrInvalidPNG
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Create the leaf directory only if its parent already exists; a missing
	// parent must fail instead of silently inventing unrelated paths.
	if err := os.Mkdir(s.dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return Snapshot{}, fmt.Errorf("prepare screenshot dir: %w", err)
	}

	ts := s.now().Truncate(time.Millisecond)
	var name, target string
	for i := 0; i < 10000; i++ {
		candidate := formatName(ts)
		candidatePath := filepath.Join(s.dir, candidate)
		_, statErr := os.Stat(candidatePath)
		if errors.Is(statErr, os.ErrNotExist) {
			name = candidate
			target = candidatePath
			break
		}
		if statErr != nil {
			return Snapshot{}, fmt.Errorf("stat target screenshot: %w", statErr)
		}
		ts = ts.Add(time.Millisecond)
	}
	if name == "" {
		return Snapshot{}, errors.New("unable to allocate unique screenshot filename")
	}

	tmp, err := os.CreateTemp(s.dir, ".airtv-screenshot-*.tmp")
	if err != nil {
		return Snapshot{}, fmt.Errorf("create temp screenshot: %w", err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		return Snapshot{}, fmt.Errorf("chmod temp screenshot: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		return Snapshot{}, fmt.Errorf("write temp screenshot: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return Snapshot{}, fmt.Errorf("sync temp screenshot: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Snapshot{}, fmt.Errorf("close temp screenshot: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return Snapshot{}, fmt.Errorf("rename screenshot: %w", err)
	}
	committed = true

	return Snapshot{
		Name:      name,
		Size:      int64(len(data)),
		CreatedAt: ts,
	}, nil
}

// List returns valid YYYYMMDD-HHMMSS-mmm.png files in dir sorted newest first.
func (s *Service) List() ([]Snapshot, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Snapshot{}, nil
		}
		return nil, fmt.Errorf("read screenshot dir: %w", err)
	}

	snapshots := make([]Snapshot, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !isValidName(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("stat screenshot %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		snapshots = append(snapshots, Snapshot{
			Name:      name,
			Size:      info.Size(),
			CreatedAt: info.ModTime(),
		})
	}

	// Fixed-width YYYYMMDD-HHMMSS-mmm names sort chronologically in lexicographical order.
	sort.Slice(snapshots, func(i, j int) bool {
		return snapshots[i].Name > snapshots[j].Name
	})

	return snapshots, nil
}

// Open validates name strictly and opens the matching screenshot file in dir.
func (s *Service) Open(name string) (io.ReadCloser, error) {
	if !isValidName(name) {
		return nil, ErrInvalidName
	}

	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, ErrInvalidName
	}
	return f, nil
}

func formatName(t time.Time) string {
	ms := t.Nanosecond() / int(time.Millisecond)
	return fmt.Sprintf("%s-%03d.png", t.Format("20060102-150405"), ms)
}

func isValidName(name string) bool {
	if name == "" || name != filepath.Base(name) {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	return validNameRe.MatchString(name)
}
