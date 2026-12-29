package logging

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	defaultFilename = "airtv.log"
	defaultMaxBytes = 10 * 1024 * 1024 // 10 MiB
	defaultMaxFiles = 5
)

// Options configures the structured rotating file logger.
type Options struct {
	Dir      string
	Filename string
	MaxBytes int64
	MaxFiles int
	Level    slog.Level
	// Buffer, when set, also keeps recent records in memory for the web log panel.
	Buffer *RingBuffer
}

// NewLogger creates a JSON slog.Logger backed by a thread-safe size-rotating
// file writer. Log files are created with 0600 permissions.
func NewLogger(opts Options) (*slog.Logger, io.Closer, error) {
	if strings.TrimSpace(opts.Dir) == "" {
		return nil, nil, errors.New("logging directory must not be empty")
	}

	filename := opts.Filename
	if filename == "" {
		filename = defaultFilename
	}
	if filepath.Base(filename) != filename || strings.ContainsAny(filename, `/\`) || filename == "." || filename == ".." {
		return nil, nil, fmt.Errorf("invalid log filename %q", filename)
	}

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	maxFiles := opts.MaxFiles
	if maxFiles <= 0 {
		maxFiles = defaultMaxFiles
	}

	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create log dir: %w", err)
	}

	w, err := newRotatingWriter(filepath.Join(opts.Dir, filename), maxBytes, maxFiles)
	if err != nil {
		return nil, nil, err
	}

	var slogHandler slog.Handler = slog.NewJSONHandler(w, &slog.HandlerOptions{Level: opts.Level})
	if opts.Buffer != nil {
		slogHandler = NewBufferHandler(slogHandler, opts.Buffer)
	}
	return slog.New(slogHandler), w, nil
}

type rotatingWriter struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	maxFiles int
	file     *os.File
	size     int64
	closed   bool
}

func newRotatingWriter(path string, maxBytes int64, maxFiles int) (*rotatingWriter, error) {
	f, size, err := openLogFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND)
	if err != nil {
		return nil, err
	}
	return &rotatingWriter{
		path:     path,
		maxBytes: maxBytes,
		maxFiles: maxFiles,
		file:     f,
		size:     size,
	}, nil
}

func openLogFile(path string, flags int) (*os.File, int64, error) {
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return nil, 0, fmt.Errorf("open log file: %w", err)
	}
	// Tighten permissions even if the file already existed with a broader mode.
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("chmod log file: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("stat log file: %w", err)
	}
	return f, info.Size(), nil
}

func (w *rotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return 0, os.ErrClosed
	}

	if w.file == nil {
		f, size, err := openLogFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND)
		if err != nil {
			return 0, err
		}
		w.file = f
		w.size = size
	}

	// Rotate before writing when the active file already has data and adding p
	// would exceed maxBytes, so rotated files stay bounded without dropping lines.
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}

	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return nil
	}
	w.closed = true

	if w.file == nil {
		return nil
	}
	f := w.file
	w.file = nil

	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func (w *rotatingWriter) rotateLocked() error {
	if w.file != nil {
		syncErr := w.file.Sync()
		closeErr := w.file.Close()
		w.file = nil
		if syncErr != nil {
			return fmt.Errorf("sync log file before rotate: %w", syncErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close log file before rotate: %w", closeErr)
		}
	}

	if w.maxFiles <= 1 {
		if err := os.Remove(w.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove log file on rotate: %w", err)
		}
	} else {
		oldest := fmt.Sprintf("%s.%d", w.path, w.maxFiles-1)
		if err := os.Remove(oldest); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove oldest log file: %w", err)
		}
		for i := w.maxFiles - 2; i >= 1; i-- {
			src := fmt.Sprintf("%s.%d", w.path, i)
			dst := fmt.Sprintf("%s.%d", w.path, i+1)
			if err := os.Rename(src, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("rotate log file %s: %w", src, err)
			}
		}
		if err := os.Rename(w.path, fmt.Sprintf("%s.1", w.path)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("rotate active log file: %w", err)
		}
	}

	f, size, err := openLogFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC)
	if err != nil {
		return err
	}
	w.file = f
	w.size = size
	return nil
}
