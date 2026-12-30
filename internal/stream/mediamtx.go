package stream

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// MediaMTXOptions defines the runtime configuration parameters for MediaMTX.
// Control/signaling ports are always bound to 127.0.0.1; only WebRTCICEUDPPort
// listens on the LAN interface for WebRTC media transport.
type MediaMTXOptions struct {
	RTMPPort         int
	RTSPPort         int
	HLSPort          int
	WebRTCHTTPPort   int
	WebRTCICEUDPPort int
	Path             string
	// HLSPath optionally declares a dedicated MediaMTX stream path for HLS
	// (e.g. carrying AAC audio while Path carries Opus for WebRTC).
	HLSPath     string
	ReadUser    string
	ReadPass    string
	PublishUser string
	PublishPass string
}

// ValidateMediaMTXOptions checks all ports, path, and credential fields.
// Error messages never include secret passwords.
func ValidateMediaMTXOptions(o MediaMTXOptions) error {
	ports := []struct {
		name string
		val  int
	}{
		{"rtmp", o.RTMPPort},
		{"rtsp", o.RTSPPort},
		{"hls", o.HLSPort},
		{"webrtc_http", o.WebRTCHTTPPort},
		{"webrtc_ice_udp", o.WebRTCICEUDPPort},
	}
	for _, p := range ports {
		if p.val < 1 || p.val > 65535 {
			return fmt.Errorf("invalid %s port: %d", p.name, p.val)
		}
	}

	// Ensure loopback TCP ports do not collide with each other.
	seenTCP := map[int]string{}
	for _, p := range ports[:4] {
		if prev, exists := seenTCP[p.val]; exists {
			return fmt.Errorf("duplicate loopback port %d for %s and %s", p.val, prev, p.name)
		}
		seenTCP[p.val] = p.name
	}

	if !isSafeStreamPath(o.Path) {
		return errors.New("invalid stream path")
	}
	if o.HLSPath != "" && !isSafeStreamPath(o.HLSPath) {
		return errors.New("invalid hls stream path")
	}
	if !isSafeCredential(o.ReadUser) {
		return errors.New("invalid read username")
	}
	if !isSafeCredential(o.ReadPass) {
		return errors.New("invalid read password")
	}
	if !isSafeCredential(o.PublishUser) {
		return errors.New("invalid publish username")
	}
	if !isSafeCredential(o.PublishPass) {
		return errors.New("invalid publish password")
	}
	return nil
}

func isSafeStreamPath(p string) bool {
	if p == "" || len(p) > 64 {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func isSafeCredential(s string) bool {
	if strings.TrimSpace(s) == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// RenderMediaMTXConfig renders the hardened MediaMTX YAML configuration.
// All HTTP/RTMP/RTSP listeners bind strictly to 127.0.0.1, API is disabled,
// public STUN/TURN and wildcard CORS are disabled, and internal auth scopes
// separate publish and read users to o.Path.
func RenderMediaMTXConfig(o MediaMTXOptions) ([]byte, error) {
	if err := ValidateMediaMTXOptions(o); err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "logLevel: warn\n")
	fmt.Fprintf(&buf, "logDestinations: [stdout]\n\n")

	fmt.Fprintf(&buf, "api: false\n")
	fmt.Fprintf(&buf, "metrics: false\n")
	fmt.Fprintf(&buf, "pprof: false\n")
	fmt.Fprintf(&buf, "playback: false\n")
	fmt.Fprintf(&buf, "moq: false\n\n")

	fmt.Fprintf(&buf, "rtsp: true\n")
	fmt.Fprintf(&buf, "rtspAddress: 127.0.0.1:%d\n", o.RTSPPort)
	fmt.Fprintf(&buf, "rtspTransports: [tcp]\n\n")

	fmt.Fprintf(&buf, "rtmp: true\n")
	fmt.Fprintf(&buf, "rtmpAddress: 127.0.0.1:%d\n\n", o.RTMPPort)

	fmt.Fprintf(&buf, "hls: true\n")
	fmt.Fprintf(&buf, "hlsAddress: 127.0.0.1:%d\n", o.HLSPort)
	fmt.Fprintf(&buf, "hlsAllowOrigins: []\n")
	// Plain fMP4 HLS (not low-latency) is playable both natively (Safari/iOS) and by
	// the embedded MSE player; always-remux keeps the muxer warm so the HTTP fallback
	// (used when WebRTC UDP media cannot reach the NAS) starts without a cold wait.
	fmt.Fprintf(&buf, "hlsVariant: fmp4\n")
	fmt.Fprintf(&buf, "hlsAlwaysRemux: true\n")
	fmt.Fprintf(&buf, "hlsSegmentCount: 7\n")
	fmt.Fprintf(&buf, "hlsSegmentDuration: 1s\n\n")

	fmt.Fprintf(&buf, "webrtc: true\n")
	fmt.Fprintf(&buf, "webrtcAddress: 127.0.0.1:%d\n", o.WebRTCHTTPPort)
	fmt.Fprintf(&buf, "webrtcAllowOrigins: []\n")
	fmt.Fprintf(&buf, "webrtcTrustedProxies: ['127.0.0.1']\n")
	fmt.Fprintf(&buf, "webrtcLocalUDPAddress: :%d\n", o.WebRTCICEUDPPort)
	fmt.Fprintf(&buf, "webrtcLocalTCPAddress: \"\"\n")
	fmt.Fprintf(&buf, "webrtcICEServers2: []\n\n")

	fmt.Fprintf(&buf, "srt: false\n\n")

	extraHLSPath := o.HLSPath != "" && o.HLSPath != o.Path

	fmt.Fprintf(&buf, "authMethod: internal\n")
	fmt.Fprintf(&buf, "authInternalUsers:\n")
	fmt.Fprintf(&buf, "  - user: %s\n", strconv.Quote(o.PublishUser))
	fmt.Fprintf(&buf, "    pass: %s\n", strconv.Quote(o.PublishPass))
	fmt.Fprintf(&buf, "    ips: ['127.0.0.1']\n")
	fmt.Fprintf(&buf, "    permissions:\n")
	fmt.Fprintf(&buf, "      - action: publish\n")
	fmt.Fprintf(&buf, "        path: %s\n", strconv.Quote(o.Path))
	if extraHLSPath {
		fmt.Fprintf(&buf, "      - action: publish\n")
		fmt.Fprintf(&buf, "        path: %s\n", strconv.Quote(o.HLSPath))
	}
	fmt.Fprintf(&buf, "  - user: %s\n", strconv.Quote(o.ReadUser))
	fmt.Fprintf(&buf, "    pass: %s\n", strconv.Quote(o.ReadPass))
	fmt.Fprintf(&buf, "    ips: ['127.0.0.1']\n")
	fmt.Fprintf(&buf, "    permissions:\n")
	fmt.Fprintf(&buf, "      - action: read\n")
	fmt.Fprintf(&buf, "        path: %s\n", strconv.Quote(o.Path))
	if extraHLSPath {
		fmt.Fprintf(&buf, "      - action: read\n")
		fmt.Fprintf(&buf, "        path: %s\n", strconv.Quote(o.HLSPath))
	}
	fmt.Fprintf(&buf, "\n")

	fmt.Fprintf(&buf, "paths:\n")
	fmt.Fprintf(&buf, "  %s: {}\n", o.Path)
	if extraHLSPath {
		fmt.Fprintf(&buf, "  %s: {}\n", o.HLSPath)
	}

	return buf.Bytes(), nil
}
