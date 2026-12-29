package logging

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// MaxEntryMessageBytes caps one in-memory log line so the ring buffer stays bounded
// even when a component (FFmpeg, scrcpy) writes a very long diagnostic line.
const MaxEntryMessageBytes = 2000

// Entry is one captured log record as shown in the in-app log panel.
type Entry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Source  string    `json:"source"`
	Message string    `json:"message"`
}

// RingBuffer keeps the most recent log records in memory. The web UI reads them
// through the HTTP API because the fnOS package user has no shell access to the
// NAS, and diagnosing a black picture requires the pipeline's own log lines.
type RingBuffer struct {
	mu      sync.RWMutex
	entries []Entry
	max     int
	next    int
	full    bool
}

// NewRingBuffer creates a buffer holding at most max entries (default 500).
func NewRingBuffer(max int) *RingBuffer {
	if max <= 0 {
		max = 500
	}
	return &RingBuffer{entries: make([]Entry, max), max: max}
}

// Add appends one record, dropping the oldest once the buffer is full.
// A nil buffer is a no-op so callers need no guard.
func (b *RingBuffer) Add(level, source, message string) {
	if b == nil {
		return
	}
	if len(message) > MaxEntryMessageBytes {
		message = message[:MaxEntryMessageBytes] + "…"
	}
	if source == "" {
		source = "app"
	}
	entry := Entry{Time: time.Now(), Level: level, Source: source, Message: message}

	b.mu.Lock()
	b.entries[b.next] = entry
	b.next = (b.next + 1) % b.max
	if b.next == 0 {
		b.full = true
	}
	b.mu.Unlock()
}

// Tail returns the newest n entries in chronological order (oldest first).
func (b *RingBuffer) Tail(n int) []Entry {
	if b == nil {
		return nil
	}

	b.mu.RLock()
	defer b.mu.RUnlock()

	size := b.next
	if b.full {
		size = b.max
	}
	if n <= 0 || n > size {
		n = size
	}
	if n == 0 {
		return []Entry{}
	}

	start := b.next - n
	if start < 0 {
		start += b.max
	}
	out := make([]Entry, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, b.entries[(start+i)%b.max])
	}
	return out
}

// teeHandler forwards every record to the real handler and mirrors a readable
// copy into the ring buffer, so the panel shows exactly what the log file has.
type teeHandler struct {
	inner slog.Handler
	buf   *RingBuffer
}

// NewBufferHandler wraps h so records are also kept in buf for the web UI.
func NewBufferHandler(h slog.Handler, buf *RingBuffer) slog.Handler {
	if h == nil || buf == nil {
		return h
	}
	return &teeHandler{inner: h, buf: buf}
}

func (t *teeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return t.inner.Enabled(ctx, level)
}

func (t *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	source := "app"
	message := r.Message
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "component" {
			if v := a.Value.String(); v != "" {
				source = v
			}
			return true
		}
		message += " " + a.Key + "=" + fmt.Sprint(a.Value.Any())
		return true
	})
	t.buf.Add(levelName(r.Level), source, message)
	return t.inner.Handle(ctx, r)
}

func (t *teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &teeHandler{inner: t.inner.WithAttrs(attrs), buf: t.buf}
}

func (t *teeHandler) WithGroup(name string) slog.Handler {
	return &teeHandler{inner: t.inner.WithGroup(name), buf: t.buf}
}

func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError:
		return "error"
	case l >= slog.LevelWarn:
		return "warn"
	default:
		return "info"
	}
}
