package capture

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

const (
	// MinBitrateBps is the minimum supported H.264 video bitrate (2 Mbps).
	MinBitrateBps = 2_000_000
	// MaxBitrateBps is the maximum supported H.264 video bitrate (20 Mbps).
	MaxBitrateBps = 20_000_000

	dialRetryInitial = 50 * time.Millisecond
	dialRetryMax     = 250 * time.Millisecond
	dialAttemptTTL   = 2 * time.Second
	maxSPSBufferSize = 4096
)

// Options configures standalone scrcpy-server H.264 video (and optional raw PCM audio) capture arguments.
type Options struct {
	ServerVersion      string
	SCID               string
	MaxSize            int
	MaxFPS             int
	Bitrate            int
	IFrameInterval     int
	RepeatFrameAfterUs int64
	BitrateMode        string
	AudioEnabled       bool
}

// GenerateSCID returns a random 8-character lowercase hex scrcpy session identifier
// masked to 31 bits (0x00000000..0x7fffffff) because scrcpy-server parses scid with
// Java's signed Integer.parseInt(value, 16).
func GenerateSCID() (string, error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate scid: %w", err)
	}
	b[0] &= 0x7F
	return hex.EncodeToString(b[:]), nil
}

// Validate checks that Options conform to AIR_TV capture constraints.
func (o Options) Validate() error {
	if strings.TrimSpace(o.ServerVersion) == "" || strings.ContainsAny(o.ServerVersion, " \t\r\n") {
		return errors.New("invalid scrcpy server version")
	}
	if !isValidSCID(o.SCID) {
		return errors.New("invalid scid: must be 8 hex characters")
	}
	switch o.MaxSize {
	case 1280, 1920, 3840:
	default:
		return fmt.Errorf("invalid max_size: %d", o.MaxSize)
	}
	switch o.MaxFPS {
	case 15, 25, 30:
	default:
		return fmt.Errorf("invalid max_fps: %d", o.MaxFPS)
	}
	if o.Bitrate < MinBitrateBps || o.Bitrate > MaxBitrateBps {
		return fmt.Errorf("invalid bitrate: %d", o.Bitrate)
	}
	if o.IFrameInterval < 0 {
		return fmt.Errorf("invalid i-frame-interval: %d", o.IFrameInterval)
	}
	if o.RepeatFrameAfterUs < 0 {
		return fmt.Errorf("invalid repeat-previous-frame-after: %d", o.RepeatFrameAfterUs)
	}
	switch strings.ToLower(strings.TrimSpace(o.BitrateMode)) {
	case "", "default", "vbr", "cbr":
	default:
		return fmt.Errorf("invalid bitrate_mode: %q", o.BitrateMode)
	}
	return nil
}

func isValidSCID(s string) bool {
	if len(s) != 8 {
		return false
	}
	// First hex nibble must be 0..7 so Java Integer.parseInt(scid, 16) stays non-negative 31-bit.
	if s[0] < '0' || s[0] > '7' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// ServerArgs builds the argument slice passed to com.genymobile.scrcpy.Server.
func ServerArgs(o Options) ([]string, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}

	args := []string{
		o.ServerVersion,
		"scid=" + strings.ToLower(o.SCID),
		"tunnel_forward=true",
		"control=false",
		"cleanup=false",
	}
	if o.AudioEnabled {
		// In dual-socket mode, keep send_dummy_byte=true so the client knows the
		// server has accepted the video socket before dialing the audio socket,
		// while disabling all other framing/meta headers so both sockets carry raw media.
		args = append(args,
			"audio=true",
			"audio_codec=raw",
			"send_device_meta=false",
			"send_codec_meta=false",
			"send_frame_meta=false",
			"send_dummy_byte=true",
		)
	} else {
		args = append(args,
			"audio=false",
			"raw_stream=true",
		)
	}
	args = append(args,
		"video_codec=h264",
		fmt.Sprintf("max_size=%d", o.MaxSize),
		fmt.Sprintf("max_fps=%d", o.MaxFPS),
		fmt.Sprintf("video_bit_rate=%d", o.Bitrate),
	)

	var codecOpts []string
	if o.IFrameInterval > 0 {
		codecOpts = append(codecOpts, fmt.Sprintf("i-frame-interval=%d", o.IFrameInterval))
	}
	if o.RepeatFrameAfterUs > 0 {
		codecOpts = append(codecOpts, fmt.Sprintf("repeat-previous-frame-after:long=%d", o.RepeatFrameAfterUs))
	}
	switch strings.ToLower(strings.TrimSpace(o.BitrateMode)) {
	case "vbr":
		codecOpts = append(codecOpts, "bitrate-mode=1")
	case "cbr":
		codecOpts = append(codecOpts, "bitrate-mode=2")
	}
	if len(codecOpts) > 0 {
		args = append(args, "video_codec_options="+strings.Join(codecOpts, ","))
	}

	return args, nil
}

// DialStream dials the local adb-forwarded TCP port and reads the first non-empty
// H.264 chunk. Because `adb forward` accepts TCP connections before scrcpy-server
// binds its localabstract socket and immediately closes them with EOF, DialStream
// retries with short backoff until data arrives, ctx is canceled, or serverExited fires.
func DialStream(ctx context.Context, addr string, serverExited <-chan error) (io.ReadCloser, []byte, error) {
	attemptCtx, cancelAttempt := context.WithCancel(ctx)
	defer cancelAttempt()

	var (
		mu         sync.Mutex
		activeConn net.Conn
		exited     bool
		exitErr    error
	)

	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-stopWatch:
			return
		case <-ctx.Done():
			mu.Lock()
			if activeConn != nil {
				_ = activeConn.Close()
			}
			mu.Unlock()
			cancelAttempt()
		case err, ok := <-serverExited:
			mu.Lock()
			exited = true
			if ok && err != nil {
				exitErr = fmt.Errorf("scrcpy server exited: %w", err)
			} else {
				exitErr = errors.New("scrcpy server exited before stream started")
			}
			if activeConn != nil {
				_ = activeConn.Close()
			}
			mu.Unlock()
			cancelAttempt()
		}
	}()

	stopWatcher := func() {
		select {
		case <-stopWatch:
		default:
			close(stopWatch)
		}
		<-watchDone
	}
	defer stopWatcher()

	checkAborted := func() error {
		mu.Lock()
		isExited := exited
		sErr := exitErr
		mu.Unlock()
		if isExited {
			return sErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return nil
	}

	backoff := dialRetryInitial
	dialer := &net.Dialer{Timeout: dialAttemptTTL}

	for {
		if err := checkAborted(); err != nil {
			return nil, nil, err
		}

		conn, err := dialer.DialContext(attemptCtx, "tcp", addr)
		if err == nil {
			mu.Lock()
			if exited {
				sErr := exitErr
				mu.Unlock()
				_ = conn.Close()
				return nil, nil, sErr
			}
			if ctx.Err() != nil {
				cErr := ctx.Err()
				mu.Unlock()
				_ = conn.Close()
				return nil, nil, cErr
			}
			activeConn = conn
			mu.Unlock()

			buf := make([]byte, 32*1024)
			n, readErr := conn.Read(buf)

			mu.Lock()
			activeConn = nil
			isExited := exited
			sErr := exitErr
			mu.Unlock()

			if isExited {
				_ = conn.Close()
				return nil, nil, sErr
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				_ = conn.Close()
				return nil, nil, ctxErr
			}
			if n > 0 {
				// Detach watcher before returning live connection to caller.
				stopWatcher()
				chunk := make([]byte, n)
				copy(chunk, buf[:n])
				return conn, chunk, nil
			}
			_ = conn.Close()
			_ = readErr // Immediate EOF or transient read error; retry while server starts.
		}

		if err := checkAborted(); err != nil {
			return nil, nil, err
		}

		timer := time.NewTimer(backoff)
		select {
		case <-attemptCtx.Done():
			timer.Stop()
			if err := checkAborted(); err != nil {
				return nil, nil, err
			}
			return nil, nil, attemptCtx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > dialRetryMax {
			backoff = dialRetryMax
		}
	}
}

// DialAVStreams connects to a standalone scrcpy-server launched with audio=true and
// send_dummy_byte=true. It dials the video socket first, waits for the 1-byte dummy
// handshake (retrying immediate adb-forward EOFs until the server listens), dials
// the second socket for raw PCM audio, and then reads the first H.264 video chunk.
func DialAVStreams(ctx context.Context, addr string, serverExited <-chan error) (io.ReadCloser, []byte, io.ReadCloser, error) {
	attemptCtx, cancelAttempt := context.WithCancel(ctx)
	defer cancelAttempt()

	var (
		mu          sync.Mutex
		videoActive net.Conn
		audioActive net.Conn
		exited      bool
		exitErr     error
	)

	closeActive := func() {
		if videoActive != nil {
			_ = videoActive.Close()
		}
		if audioActive != nil {
			_ = audioActive.Close()
		}
	}

	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-stopWatch:
			return
		case <-ctx.Done():
			mu.Lock()
			closeActive()
			mu.Unlock()
			cancelAttempt()
		case err, ok := <-serverExited:
			mu.Lock()
			exited = true
			if ok && err != nil {
				exitErr = fmt.Errorf("scrcpy server exited: %w", err)
			} else {
				exitErr = errors.New("scrcpy server exited before stream started")
			}
			closeActive()
			mu.Unlock()
			cancelAttempt()
		}
	}()

	stopWatcher := func() {
		select {
		case <-stopWatch:
		default:
			close(stopWatch)
		}
		<-watchDone
	}
	defer stopWatcher()

	checkAborted := func() error {
		mu.Lock()
		isExited := exited
		sErr := exitErr
		mu.Unlock()
		if isExited {
			return sErr
		}
		return ctx.Err()
	}

	backoff := dialRetryInitial
	dialer := &net.Dialer{Timeout: dialAttemptTTL}

	for {
		if err := checkAborted(); err != nil {
			return nil, nil, nil, err
		}

		vConn, err := dialer.DialContext(attemptCtx, "tcp", addr)
		if err == nil {
			mu.Lock()
			if exited || ctx.Err() != nil {
				sErr := exitErr
				if !exited {
					sErr = ctx.Err()
				}
				mu.Unlock()
				_ = vConn.Close()
				return nil, nil, nil, sErr
			}
			videoActive = vConn
			mu.Unlock()

			// Wait for the 1-byte dummy byte confirming scrcpy-server accepted the video socket.
			buf := make([]byte, 32*1024)
			n, readErr := vConn.Read(buf)
			if err := checkAborted(); err != nil {
				mu.Lock()
				videoActive = nil
				mu.Unlock()
				_ = vConn.Close()
				return nil, nil, nil, err
			}
			if n <= 0 {
				mu.Lock()
				videoActive = nil
				mu.Unlock()
				_ = vConn.Close()
				_ = readErr
			} else {
				// Server has accepted video and sent dummy byte; immediately open the audio socket.
				aConn, aErr := dialer.DialContext(attemptCtx, "tcp", addr)
				if aErr != nil {
					mu.Lock()
					videoActive = nil
					mu.Unlock()
					_ = vConn.Close()
					if abortErr := checkAborted(); abortErr != nil {
						return nil, nil, nil, abortErr
					}
					return nil, nil, nil, fmt.Errorf("dial scrcpy audio socket: %w", aErr)
				}

				mu.Lock()
				if exited || ctx.Err() != nil {
					sErr := exitErr
					if !exited {
						sErr = ctx.Err()
					}
					videoActive = nil
					mu.Unlock()
					_ = vConn.Close()
					_ = aConn.Close()
					return nil, nil, nil, sErr
				}
				audioActive = aConn
				mu.Unlock()

				var firstVideo []byte
				if n > 1 {
					firstVideo = make([]byte, n-1)
					copy(firstVideo, buf[1:n])
				} else {
					vn, vErr := vConn.Read(buf)
					if abortErr := checkAborted(); abortErr != nil {
						mu.Lock()
						videoActive = nil
						audioActive = nil
						mu.Unlock()
						_ = vConn.Close()
						_ = aConn.Close()
						return nil, nil, nil, abortErr
					}
					if vn <= 0 {
						mu.Lock()
						videoActive = nil
						audioActive = nil
						mu.Unlock()
						_ = vConn.Close()
						_ = aConn.Close()
						if vErr == nil {
							vErr = io.EOF
						}
						return nil, nil, nil, fmt.Errorf("read initial video chunk: %w", vErr)
					}
					firstVideo = make([]byte, vn)
					copy(firstVideo, buf[:vn])
				}

				mu.Lock()
				videoActive = nil
				audioActive = nil
				mu.Unlock()
				stopWatcher()
				return vConn, firstVideo, aConn, nil
			}
		}

		if err := checkAborted(); err != nil {
			return nil, nil, nil, err
		}

		timer := time.NewTimer(backoff)
		select {
		case <-attemptCtx.Done():
			timer.Stop()
			if err := checkAborted(); err != nil {
				return nil, nil, nil, err
			}
			return nil, nil, nil, attemptCtx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > dialRetryMax {
			backoff = dialRetryMax
		}
	}
}

// Proxy forwards raw Annex B H.264 bytes from conn to dst while reporting byte counts
// and passively scanning for SPS NAL units to detect actual resolution changes.
type Proxy struct {
	firstChunk []byte
	conn       io.ReadCloser
	dst        io.Writer
	onBytes    func(int)
	onSPS      func(w, h int)

	lastW int
	lastH int

	// spsBuf retains an in-progress SPS NAL across TCP read boundaries.
	spsBuf     []byte
	collecting bool
	tail       []byte
}

// NewProxy constructs a stream proxy that writes firstChunk followed by conn into dst.
func NewProxy(firstChunk []byte, conn io.ReadCloser, dst io.Writer, onBytes func(int), onSPS func(w, h int)) *Proxy {
	var first []byte
	if len(firstChunk) > 0 {
		first = make([]byte, len(firstChunk))
		copy(first, firstChunk)
	}
	return &Proxy{
		firstChunk: first,
		conn:       conn,
		dst:        dst,
		onBytes:    onBytes,
		onSPS:      onSPS,
	}
}

// Run copies bytes from firstChunk and conn to dst until EOF, write error, or ctx cancellation.
// Canceling ctx closes conn to unblock any in-flight Read cleanly.
func (p *Proxy) Run(ctx context.Context) error {
	if p.conn == nil || p.dst == nil {
		return errors.New("proxy requires non-nil conn and dst")
	}

	done := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = p.conn.Close()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		_ = p.conn.Close()
		<-watchDone
	}()

	if err := ctx.Err(); err != nil {
		return err
	}

	if len(p.firstChunk) > 0 {
		if err := p.handleChunk(p.firstChunk); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
	}

	buf := make([]byte, 32*1024)
	for {
		n, readErr := p.conn.Read(buf)
		if n > 0 {
			if err := p.handleChunk(buf[:n]); err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return ctxErr
				}
				return err
			}
		}
		if readErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func (p *Proxy) handleChunk(chunk []byte) error {
	if err := writeAll(p.dst, chunk); err != nil {
		return err
	}
	if p.onBytes != nil {
		p.onBytes(len(chunk))
	}
	if p.onSPS != nil {
		p.scanSPS(chunk)
	}
	return nil
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

// scanSPS inspects Annex B chunks for NAL type 7 (SPS), handling SPS NALs that
// span across read boundaries, and invokes onSPS whenever dimensions are first
// parsed or change.
func (p *Proxy) scanSPS(chunk []byte) {
	if len(chunk) == 0 {
		return
	}

	if p.collecting {
		remaining := maxSPSBufferSize - len(p.spsBuf)
		if remaining > 0 {
			toCopy := len(chunk)
			if toCopy > remaining {
				toCopy = remaining
			}
			p.spsBuf = append(p.spsBuf, chunk[:toCopy]...)
			if p.tryReportSPS(p.spsBuf) {
				p.collecting = false
				p.spsBuf = p.spsBuf[:0]
			} else if len(p.spsBuf) >= maxSPSBufferSize {
				p.collecting = false
				p.spsBuf = p.spsBuf[:0]
			}
		} else {
			p.collecting = false
			p.spsBuf = p.spsBuf[:0]
		}
	}

	// Combine previous 4-byte tail with chunk so start codes split across reads are found.
	scan := chunk
	if len(p.tail) > 0 {
		scan = make([]byte, 0, len(p.tail)+len(chunk))
		scan = append(scan, p.tail...)
		scan = append(scan, chunk...)
	}

	for i := 0; i < len(scan)-3; {
		scLen := 0
		if i+4 < len(scan) && scan[i] == 0x00 && scan[i+1] == 0x00 && scan[i+2] == 0x00 && scan[i+3] == 0x01 {
			scLen = 4
		} else if scan[i] == 0x00 && scan[i+1] == 0x00 && scan[i+2] == 0x01 {
			scLen = 3
		}
		if scLen == 0 {
			i++
			continue
		}

		nalPos := i + scLen
		if nalPos >= len(scan) {
			break
		}
		nalHeader := scan[nalPos]
		if (nalHeader&0x80) == 0 && (nalHeader&0x1F) == 7 {
			// Find next start code in scan, if present.
			end := len(scan)
			for j := nalPos + 1; j < len(scan)-2; j++ {
				if scan[j] == 0x00 && scan[j+1] == 0x00 &&
					(scan[j+2] == 0x01 || (j+3 < len(scan) && scan[j+2] == 0x00 && scan[j+3] == 0x01)) {
					end = j
					break
				}
			}
			candidate := scan[i:end]
			if p.tryReportSPS(candidate) {
				p.collecting = false
				p.spsBuf = p.spsBuf[:0]
			} else if end == len(scan) && len(candidate) < maxSPSBufferSize {
				// SPS might be split across the next chunk; buffer it.
				p.spsBuf = append(p.spsBuf[:0], candidate...)
				p.collecting = true
			}
			i = end
			continue
		}
		i = nalPos
	}

	// Keep up to 4 trailing bytes to catch a start code + NAL header across the boundary.
	if len(scan) >= 4 {
		p.tail = append(p.tail[:0], scan[len(scan)-4:]...)
	} else {
		p.tail = append(p.tail[:0], scan...)
	}
}

func (p *Proxy) tryReportSPS(buf []byte) bool {
	w, h, err := ProbeSPS(buf)
	if err != nil {
		return false
	}
	if w != p.lastW || h != p.lastH {
		p.lastW = w
		p.lastH = h
		p.onSPS(w, h)
	}
	return true
}
