package capture

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGenerateSCID(t *testing.T) {
	scid1, err := GenerateSCID()
	if err != nil {
		t.Fatalf("GenerateSCID failed: %v", err)
	}
	scid2, err := GenerateSCID()
	if err != nil {
		t.Fatalf("GenerateSCID failed: %v", err)
	}
	if len(scid1) != 8 {
		t.Fatalf("expected 8-char scid, got %q", scid1)
	}
	if scid1 != strings.ToLower(scid1) {
		t.Fatalf("expected lowercase hex scid, got %q", scid1)
	}
	if _, err := hex.DecodeString(scid1); err != nil {
		t.Fatalf("scid is not valid hex %q: %v", scid1, err)
	}
	if scid1 == scid2 {
		t.Fatalf("expected distinct random scids, got %q twice", scid1)
	}
	// Verify scid is always 31-bit non-negative (first hex nibble 0..7) for Java Integer.parseInt.
	for i := 0; i < 500; i++ {
		s, err := GenerateSCID()
		if err != nil {
			t.Fatalf("GenerateSCID iteration %d failed: %v", i, err)
		}
		if len(s) != 8 || s[0] < '0' || s[0] > '7' {
			t.Fatalf("scid %q violates 31-bit non-negative Java int constraint", s)
		}
	}
}

func TestServerArgsContainsRequired(t *testing.T) {
	opts := Options{
		ServerVersion:      "5.2",
		SCID:               "1a2b3c4d",
		MaxSize:            1920,
		MaxFPS:             30,
		Bitrate:            4_000_000,
		IFrameInterval:     2,
		RepeatFrameAfterUs: 100000,
	}

	args, err := ServerArgs(opts)
	if err != nil {
		t.Fatalf("ServerArgs returned unexpected error: %v", err)
	}

	if len(args) == 0 || args[0] != "5.2" {
		t.Fatalf("expected args[0] to be ServerVersion %q, got %v", "5.2", args)
	}

	required := []string{
		"scid=1a2b3c4d",
		"tunnel_forward=true",
		"audio=false",
		"control=false",
		"cleanup=false",
		"raw_stream=true",
		"video_codec=h264",
		"max_size=1920",
		"max_fps=30",
		"video_bit_rate=4000000",
		"video_codec_options=i-frame-interval=2,repeat-previous-frame-after:long=100000",
	}
	for _, want := range required {
		if !slices.Contains(args, want) {
			t.Errorf("missing required arg %q in %v", want, args)
		}
	}

	for _, arg := range args {
		if strings.HasPrefix(arg, "record=") || strings.Contains(arg, "--record") {
			t.Errorf("forbidden record arg present: %q", arg)
		}
	}

	// Verify codec options are omitted when unconfigured (0).
	noCodecOpts := opts
	noCodecOpts.IFrameInterval = 0
	noCodecOpts.RepeatFrameAfterUs = 0
	argsNoCodec, err := ServerArgs(noCodecOpts)
	if err != nil {
		t.Fatalf("ServerArgs without codec opts failed: %v", err)
	}
	for _, arg := range argsNoCodec {
		if strings.HasPrefix(arg, "video_codec_options=") {
			t.Errorf("unexpected video_codec_options when unconfigured: %q", arg)
		}
	}
}

func TestServerArgsAudioAndBitrateMode(t *testing.T) {
	opts := Options{
		ServerVersion:      "5.2",
		SCID:               "1a2b3c4d",
		MaxSize:            1920,
		MaxFPS:             30,
		Bitrate:            16_000_000,
		IFrameInterval:     4,
		RepeatFrameAfterUs: 100000,
		BitrateMode:        "vbr",
		AudioEnabled:       true,
	}

	args, err := ServerArgs(opts)
	if err != nil {
		t.Fatalf("ServerArgs with audio failed: %v", err)
	}

	for _, want := range []string{
		"audio=true",
		"audio_codec=raw",
		"send_device_meta=false",
		"send_codec_meta=false",
		"send_frame_meta=false",
		"send_dummy_byte=true",
		"video_bit_rate=16000000",
		"video_codec_options=i-frame-interval=4,repeat-previous-frame-after:long=100000,bitrate-mode=1",
	} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %q in %v", want, args)
		}
	}
	if slices.Contains(args, "raw_stream=true") {
		t.Errorf("audio mode must not pass raw_stream=true (would disable dummy byte handshake): %v", args)
	}

	opts.BitrateMode = "cbr"
	opts.AudioEnabled = false
	cbrArgs, err := ServerArgs(opts)
	if err != nil {
		t.Fatalf("ServerArgs cbr failed: %v", err)
	}
	if !slices.Contains(cbrArgs, "video_codec_options=i-frame-interval=4,repeat-previous-frame-after:long=100000,bitrate-mode=2") {
		t.Errorf("expected bitrate-mode=2 in %v", cbrArgs)
	}
}

func TestDialAVStreamsHandshakeAndAudio(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()

	wantVideo := []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x64, 0x00, 0x28}
	wantAudio := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		// First accept simulates adb forward before server binds (immediate EOF).
		if c, err := ln.Accept(); err == nil {
			_ = c.Close()
		}
		// Second accept is the video socket: send 1-byte dummy byte, then wait for audio socket.
		vConn, err := ln.Accept()
		if err != nil {
			return
		}
		defer vConn.Close()
		_, _ = vConn.Write([]byte{0x00})

		aConn, err := ln.Accept()
		if err != nil {
			return
		}
		defer aConn.Close()

		_, _ = vConn.Write(wantVideo)
		_, _ = aConn.Write(wantAudio)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	vConn, firstVideo, aConn, err := DialAVStreams(ctx, ln.Addr().String(), make(chan error, 1))
	if err != nil {
		t.Fatalf("DialAVStreams failed: %v", err)
	}
	defer vConn.Close()
	defer aConn.Close()

	restVideo, err := io.ReadAll(vConn)
	if err != nil {
		t.Fatalf("read remaining video: %v", err)
	}
	gotVideo := append(firstVideo, restVideo...)
	if !bytes.Equal(gotVideo, wantVideo) {
		t.Fatalf("video mismatch: got %x, want %x", gotVideo, wantVideo)
	}

	gotAudio, err := io.ReadAll(aConn)
	if err != nil {
		t.Fatalf("read audio: %v", err)
	}
	if !bytes.Equal(gotAudio, wantAudio) {
		t.Fatalf("audio mismatch: got %x, want %x", gotAudio, wantAudio)
	}
	<-serverDone
}

func TestServerArgsRejectsInvalid(t *testing.T) {
	base := Options{
		ServerVersion:      "5.2",
		SCID:               "1a2b3c4d",
		MaxSize:            1920,
		MaxFPS:             30,
		Bitrate:            4_000_000,
		IFrameInterval:     2,
		RepeatFrameAfterUs: 100000,
	}

	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{"empty version", func(o *Options) { o.ServerVersion = "" }},
		{"version with spaces", func(o *Options) { o.ServerVersion = "5.2 --bad" }},
		{"short scid", func(o *Options) { o.SCID = "abcd" }},
		{"non-hex scid", func(o *Options) { o.SCID = "zzzz1234" }},
		{"scid high bit set 80000000", func(o *Options) { o.SCID = "80000000" }},
		{"scid high bit set ffffffff", func(o *Options) { o.SCID = "ffffffff" }},
		{"invalid max_size", func(o *Options) { o.MaxSize = 1080 }},
		{"invalid max_fps", func(o *Options) { o.MaxFPS = 60 }},
		{"bitrate too low", func(o *Options) { o.Bitrate = 1_000_000 }},
		{"bitrate too high", func(o *Options) { o.Bitrate = 21_000_000 }},
		{"invalid bitrate mode", func(o *Options) { o.BitrateMode = "cq" }},
		{"negative iframe interval", func(o *Options) { o.IFrameInterval = -1 }},
		{"negative repeat frame", func(o *Options) { o.RepeatFrameAfterUs = -10 }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := base
			tc.mutate(&o)
			if _, err := ServerArgs(o); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestDialStreamRetriesImmediateEOF(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()

	wantFirst := []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x64}
	wantSecond := []byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xeb}

	var attempts atomic.Int32
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			n := attempts.Add(1)
			if n <= 2 {
				// Simulate adb forward accepting before scrcpy-server listens and closing immediately.
				_ = conn.Close()
				continue
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write(wantFirst)
				time.Sleep(20 * time.Millisecond)
				_, _ = c.Write(wantSecond)
			}(conn)
			return
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	serverExited := make(chan error, 1)
	conn, firstChunk, err := DialStream(ctx, ln.Addr().String(), serverExited)
	if err != nil {
		t.Fatalf("DialStream failed: %v", err)
	}
	defer conn.Close()

	if attempts.Load() < 3 {
		t.Fatalf("expected at least 3 dial attempts, got %d", attempts.Load())
	}

	rest, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("reading remaining stream failed: %v", err)
	}
	got := append(firstChunk, rest...)
	want := append(append([]byte{}, wantFirst...), wantSecond...)
	if !bytes.Equal(got, want) {
		t.Fatalf("stream mismatch: got %x, want %x", got, want)
	}
	<-serverDone
}

func TestDialStreamAbortsOnServerExit(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	defer ln.Close()

	// Accept and immediately close forever, simulating a server that never binds.
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sentinel := errors.New("exit status 1")
	serverExited := make(chan error, 1)
	go func() {
		time.Sleep(80 * time.Millisecond)
		serverExited <- sentinel
	}()

	start := time.Now()
	conn, first, err := DialStream(ctx, ln.Addr().String(), serverExited)
	elapsed := time.Since(start)
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil {
		t.Fatalf("expected error when server exits, got nil (first=%x)", first)
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected error wrapping %v, got %v", sentinel, err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("DialStream did not abort promptly on server exit: %v", elapsed)
	}
}

func TestProxyCopiesReportsSPSAndStops(t *testing.T) {
	sps1080, err := os.ReadFile(filepath.Join("testdata", "sps_1920x1080.h264"))
	if err != nil {
		t.Fatalf("read 1080p sps fixture: %v", err)
	}
	sps720, err := hex.DecodeString("000000016742c01fd9005005bb0110000003001000000303c0f1832480")
	if err != nil {
		t.Fatalf("decode 720p sps: %v", err)
	}
	ppsAndSlice := []byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xeb, 0xe3, 0xcb, 0x22, 0xc0, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84}

	pr, pw := io.Pipe()
	var dst bytes.Buffer
	var dstMu sync.Mutex
	safeDst := &lockedWriter{mu: &dstMu, w: &dst}

	var totalBytes atomic.Int64
	type dim struct{ w, h int }
	var (
		spsMu   sync.Mutex
		spsList []dim
	)
	got720 := make(chan struct{})

	// Split the 1080p SPS between firstChunk and the next write to also verify cross-chunk detection.
	firstChunk := sps1080[:10]
	rest1080 := sps1080[10:]

	proxy := NewProxy(
		firstChunk,
		pr,
		safeDst,
		func(n int) { totalBytes.Add(int64(n)) },
		func(w, h int) {
			spsMu.Lock()
			spsList = append(spsList, dim{w, h})
			spsMu.Unlock()
			if w == 1280 && h == 720 {
				close(got720)
			}
		},
	)

	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() {
		runErr <- proxy.Run(ctx)
	}()

	// Write remainder of 1080p SPS, PPS/IDR, duplicate 1080p SPS (should not re-fire), then 720p SPS.
	streamPayload := bytes.Join([][]byte{rest1080, ppsAndSlice, sps1080, sps720}, nil)
	if _, err := pw.Write(streamPayload); err != nil {
		t.Fatalf("write payload to pipe: %v", err)
	}

	select {
	case <-got720:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for 720p SPS callback")
	}

	// Cancel context while pipe writer is still open (blocking Read) to verify clean stop.
	cancel()

	select {
	case err := <-runErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("proxy.Run did not stop after ctx cancel")
	}
	_ = pw.Close()

	expectedBytes := append(append([]byte{}, firstChunk...), streamPayload...)
	dstMu.Lock()
	gotBytes := append([]byte{}, dst.Bytes()...)
	dstMu.Unlock()

	if !bytes.Equal(gotBytes, expectedBytes) {
		t.Fatalf("copied bytes mismatch: got %d bytes, want %d bytes", len(gotBytes), len(expectedBytes))
	}
	if totalBytes.Load() != int64(len(expectedBytes)) {
		t.Fatalf("onBytes total=%d, want %d", totalBytes.Load(), len(expectedBytes))
	}

	spsMu.Lock()
	defer spsMu.Unlock()
	wantDims := []dim{{1920, 1080}, {1280, 720}}
	if !slices.Equal(spsList, wantDims) {
		t.Fatalf("onSPS calls=%v, want %v", spsList, wantDims)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
