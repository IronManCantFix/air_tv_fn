package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

func TestRingBufferTailKeepsNewestInOrder(t *testing.T) {
	buf := NewRingBuffer(3)
	for _, msg := range []string{"one", "two", "three", "four"} {
		buf.Add("info", "test", msg)
	}

	got := buf.Tail(10)
	if len(got) != 3 {
		t.Fatalf("Tail(10) length = %d, want 3 (capacity)", len(got))
	}
	want := []string{"two", "three", "four"}
	for i, entry := range got {
		if entry.Message != want[i] {
			t.Errorf("entry %d = %q, want %q", i, entry.Message, want[i])
		}
	}
}

func TestRingBufferTailSmallerWindow(t *testing.T) {
	buf := NewRingBuffer(10)
	for _, msg := range []string{"a", "b", "c"} {
		buf.Add("warn", "test", msg)
	}

	got := buf.Tail(2)
	if len(got) != 2 || got[0].Message != "b" || got[1].Message != "c" {
		t.Fatalf("Tail(2) = %+v, want b,c", got)
	}
}

func TestRingBufferEmptyAndNilSafe(t *testing.T) {
	var nilBuf *RingBuffer
	nilBuf.Add("info", "x", "safe no-op")
	if got := nilBuf.Tail(5); got != nil {
		t.Fatalf("nil buffer Tail = %v, want nil", got)
	}

	buf := NewRingBuffer(5)
	if got := buf.Tail(5); len(got) != 0 {
		t.Fatalf("empty buffer Tail length = %d, want 0", len(got))
	}
}

func TestRingBufferTruncatesLongMessage(t *testing.T) {
	buf := NewRingBuffer(2)
	buf.Add("error", "ffmpeg", strings.Repeat("x", MaxEntryMessageBytes+500))

	got := buf.Tail(1)
	if len(got) != 1 {
		t.Fatalf("Tail(1) length = %d, want 1", len(got))
	}
	if len(got[0].Message) > MaxEntryMessageBytes+8 {
		t.Fatalf("message not truncated: %d bytes", len(got[0].Message))
	}
}

func TestRingBufferConcurrentAccess(t *testing.T) {
	buf := NewRingBuffer(50)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				buf.Add("info", "concurrent", "entry")
				_ = buf.Tail(10)
			}
		}()
	}
	wg.Wait()

	if got := buf.Tail(1000); len(got) != 50 {
		t.Fatalf("after concurrency Tail length = %d, want 50", len(got))
	}
}

func TestLoggerMirrorsRecordsIntoBuffer(t *testing.T) {
	buf := NewRingBuffer(20)
	var fileBuf bytes.Buffer

	inner := slog.NewJSONHandler(&fileBuf, &slog.HandlerOptions{Level: slog.LevelInfo})
	log := slog.New(NewBufferHandler(inner, buf))

	log.Info("pipeline started", "component", "capture")
	log.Error("ffmpeg exited", "component", "ffmpeg", "code", 224)

	entries := buf.Tail(10)
	if len(entries) != 2 {
		t.Fatalf("buffer length = %d, want 2", len(entries))
	}

	if entries[0].Source != "capture" || entries[0].Level != "info" {
		t.Errorf("first entry = %+v, want info/capture", entries[0])
	}
	if entries[0].Message != "pipeline started" {
		t.Errorf("first message = %q, want %q", entries[0].Message, "pipeline started")
	}
	if entries[1].Level != "error" || entries[1].Source != "ffmpeg" {
		t.Errorf("second entry = %+v, want error/ffmpeg", entries[1])
	}
	if !strings.Contains(entries[1].Message, "code=224") {
		t.Errorf("second message = %q, want it to include code=224", entries[1].Message)
	}

	// The wrapped handler must still write the original JSON to the file writer.
	if !strings.Contains(fileBuf.String(), "pipeline started") || !strings.Contains(fileBuf.String(), "ffmpeg exited") {
		t.Fatalf("inner handler lost records: %s", fileBuf.String())
	}
}

func TestLoggerBufferNilKeepsWorking(t *testing.T) {
	var fileBuf bytes.Buffer
	inner := slog.NewJSONHandler(&fileBuf, &slog.HandlerOptions{Level: slog.LevelInfo})
	if got := NewBufferHandler(inner, nil); got != inner {
		t.Fatal("NewBufferHandler with nil buffer should return the inner handler")
	}

	log := slog.New(inner)
	log.Info("no buffer", "component", "app")
	if !strings.Contains(fileBuf.String(), "no buffer") {
		t.Fatalf("log record lost: %s", fileBuf.String())
	}
}

func TestBufferHandlerRespectsLevelFiltering(t *testing.T) {
	buf := NewRingBuffer(10)
	var fileBuf bytes.Buffer
	inner := slog.NewJSONHandler(&fileBuf, &slog.HandlerOptions{Level: slog.LevelWarn})
	log := slog.New(NewBufferHandler(inner, buf))

	log.Info("suppressed info")
	log.Warn("visible warn")

	entries := buf.Tail(10)
	if len(entries) != 1 || entries[0].Level != "warn" {
		t.Fatalf("entries = %+v, want only the warn record", entries)
	}
}

func TestBufferHandlerWithAttrsKeepsBuffer(t *testing.T) {
	buf := NewRingBuffer(10)
	inner := slog.NewJSONHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelInfo})
	log := slog.New(NewBufferHandler(inner, buf)).With("component", "stream")

	ctx := context.Background()
	log.InfoContext(ctx, "media ready")

	entries := buf.Tail(5)
	if len(entries) != 1 || entries[0].Message != "media ready" {
		t.Fatalf("entries = %+v, want one 'media ready' record", entries)
	}
}

func TestEntryJSONShape(t *testing.T) {
	buf := NewRingBuffer(5)
	buf.Add("info", "web", "hello")

	raw, err := json.Marshal(buf.Tail(1)[0])
	if err != nil {
		t.Fatalf("marshal entry: %v", err)
	}
	for _, key := range []string{`"time"`, `"level"`, `"source"`, `"message"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("entry JSON %s missing key %s", raw, key)
		}
	}
}
