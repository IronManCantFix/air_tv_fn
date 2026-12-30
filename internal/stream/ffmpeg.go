package stream

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// FFmpegArgs builds copy-only FFmpeg arguments that remux raw Annex B H.264 from
// stdin into a local MediaMTX ingest endpoint on 127.0.0.1.
// Supported proto values are "" / "rtmp" (default, FLV over RTMP) and "rtsp" (RTSP over TCP).
func FFmpegArgs(publishURL string, proto string) ([]string, error) {
	if proto == "" {
		proto = "rtmp"
	}
	proto = strings.ToLower(proto)
	if proto != "rtmp" && proto != "rtsp" {
		return nil, fmt.Errorf("unsupported publish protocol: %s", proto)
	}

	if err := validateLoopbackPublishURL(publishURL, proto); err != nil {
		return nil, err
	}

	args := []string{
		"-hide_banner",
		"-loglevel", "warning",
		"-fflags", "nobuffer",
		"-probesize", "131072",
		"-analyzeduration", "500000",
		"-f", "h264",
		"-use_wallclock_as_timestamps", "1",
		"-i", "pipe:0",
		"-an",
		"-c:v", "copy",
	}

	switch proto {
	case "rtmp":
		args = append(args, "-f", "flv", publishURL)
	case "rtsp":
		args = append(args, "-f", "rtsp", "-rtsp_transport", "tcp", "-pkt_size", "1200", publishURL)
	}
	return args, nil
}

// FFmpegAVArgs builds FFmpeg arguments that remux raw Annex B H.264 (pipe:0) with
// zero video transcoding (-c:v copy) alongside raw 48kHz stereo 16-bit LE PCM
// audio (pipe:3) into two local MediaMTX RTSP paths on 127.0.0.1:
//   - webrtcPublishURL carries Opus audio (native WebRTC codec);
//   - hlsPublishURL carries AAC audio (broad fMP4 HLS compatibility).
func FFmpegAVArgs(webrtcPublishURL, hlsPublishURL string) ([]string, error) {
	if err := validateLoopbackPublishURL(webrtcPublishURL, "rtsp"); err != nil {
		return nil, fmt.Errorf("webrtc publish URL: %w", err)
	}
	if err := validateLoopbackPublishURL(hlsPublishURL, "rtsp"); err != nil {
		return nil, fmt.Errorf("hls publish URL: %w", err)
	}

	return []string{
		"-hide_banner",
		"-loglevel", "warning",
		"-thread_queue_size", "512",
		"-fflags", "nobuffer",
		"-probesize", "131072",
		"-analyzeduration", "500000",
		"-f", "h264",
		"-use_wallclock_as_timestamps", "1",
		"-i", "pipe:0",
		"-thread_queue_size", "512",
		"-f", "s16le",
		"-ar", "48000",
		"-ac", "2",
		"-use_wallclock_as_timestamps", "1",
		"-i", "pipe:3",
		"-map", "0:v:0",
		"-map", "1:a:0",
		"-c:v", "copy",
		"-c:a", "libopus",
		"-b:a", "128k",
		"-ar", "48000",
		"-ac", "2",
		"-application", "lowdelay",
		"-f", "rtsp",
		"-rtsp_transport", "tcp",
		"-pkt_size", "1200",
		webrtcPublishURL,
		"-map", "0:v:0",
		"-map", "1:a:0",
		"-c:v", "copy",
		"-c:a", "aac",
		"-b:a", "128k",
		"-ar", "48000",
		"-ac", "2",
		"-f", "rtsp",
		"-rtsp_transport", "tcp",
		"-pkt_size", "1200",
		hlsPublishURL,
	}, nil
}

func validateLoopbackPublishURL(rawURL string, expectedScheme string) error {
	if strings.TrimSpace(rawURL) == "" || strings.ContainsAny(rawURL, " \t\r\n") {
		return errors.New("invalid publish URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("invalid publish URL")
	}
	if !strings.EqualFold(u.Scheme, expectedScheme) {
		return fmt.Errorf("publish URL scheme must be %s", expectedScheme)
	}
	if u.Hostname() != "127.0.0.1" {
		return errors.New("publish URL must bind strictly to 127.0.0.1")
	}
	portStr := u.Port()
	if portStr == "" {
		return errors.New("publish URL must include an explicit port")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("publish URL port out of range")
	}
	if u.Path == "" || u.Path == "/" {
		return errors.New("publish URL must include a stream path")
	}
	return nil
}
