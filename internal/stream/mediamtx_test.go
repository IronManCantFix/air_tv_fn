package stream

import (
	"strings"
	"testing"
)

func validMediaMTXOptions() MediaMTXOptions {
	return MediaMTXOptions{
		RTMPPort:         19350,
		RTSPPort:         18554,
		HLSPort:          18888,
		WebRTCHTTPPort:   18889,
		WebRTCICEUDPPort: 8189,
		Path:             "airtv",
		ReadUser:         "airtv_read",
		ReadPass:         "super-secret-read-pass",
		PublishUser:      "airtv_pub",
		PublishPass:      "super-secret-pub-pass",
	}
}

func TestRenderConfigBindsLoopback(t *testing.T) {
	opts := validMediaMTXOptions()
	raw, err := RenderMediaMTXConfig(opts)
	if err != nil {
		t.Fatalf("RenderMediaMTXConfig failed: %v", err)
	}
	cfg := string(raw)

	required := []string{
		"api: false",
		"moq: false",
		"rtmpAddress: 127.0.0.1:19350",
		"rtspAddress: 127.0.0.1:18554",
		"hlsAddress: 127.0.0.1:18888",
		"webrtcAddress: 127.0.0.1:18889",
		"webrtcLocalUDPAddress: :8189",
		"webrtcTrustedProxies: ['127.0.0.1']",
		"webrtcICEServers2: []",
		"webrtcAllowOrigins: []",
		"hlsAllowOrigins: []",
		"hlsVariant: fmp4",
		"hlsAlwaysRemux: true",
		"authMethod: internal",
		`user: "airtv_pub"`,
		`action: publish`,
		`user: "airtv_read"`,
		`action: read`,
		`path: "airtv"`,
		"airtv: {}",
	}
	for _, want := range required {
		if !strings.Contains(cfg, want) {
			t.Errorf("rendered config missing %q:\n%s", want, cfg)
		}
	}

	forbidden := []string{
		"webrtcAllowOrigin: '*'",
		"webrtcAllowOrigins: ['*']",
		"webrtcAllowOrigins: [\"*\"]",
		"stun:",
		"turn:",
		"api: true",
	}
	for _, bad := range forbidden {
		if strings.Contains(cfg, bad) {
			t.Errorf("rendered config must not contain %q:\n%s", bad, cfg)
		}
	}
}

func TestRenderConfigWithSeparateHLSPath(t *testing.T) {
	opts := validMediaMTXOptions()
	opts.HLSPath = "airtv_hls"
	raw, err := RenderMediaMTXConfig(opts)
	if err != nil {
		t.Fatalf("RenderMediaMTXConfig with HLSPath failed: %v", err)
	}
	cfg := string(raw)
	for _, want := range []string{
		`path: "airtv"`,
		`path: "airtv_hls"`,
		"  airtv: {}\n",
		"  airtv_hls: {}\n",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("rendered config missing %q:\n%s", want, cfg)
		}
	}

	opts.HLSPath = "bad/path"
	if _, err := RenderMediaMTXConfig(opts); err == nil {
		t.Fatal("expected error for unsafe HLSPath")
	}
}

func TestRenderConfigRejectsEmptyPass(t *testing.T) {
	t.Run("empty read pass", func(t *testing.T) {
		o := validMediaMTXOptions()
		o.ReadPass = ""
		if _, err := RenderMediaMTXConfig(o); err == nil {
			t.Fatal("expected error for empty ReadPass")
		}
	})

	t.Run("empty publish pass", func(t *testing.T) {
		o := validMediaMTXOptions()
		o.PublishPass = "   "
		if _, err := RenderMediaMTXConfig(o); err == nil {
			t.Fatal("expected error for whitespace PublishPass")
		}
	})

	t.Run("duplicate loopback ports", func(t *testing.T) {
		o := validMediaMTXOptions()
		o.HLSPort = o.WebRTCHTTPPort
		if _, err := RenderMediaMTXConfig(o); err == nil {
			t.Fatal("expected error for duplicate loopback ports")
		}
	})
}

func TestRenderConfigNoSecretInError(t *testing.T) {
	secretRead := "TOP_SECRET_READ_TOKEN_98765"
	secretPub := "TOP_SECRET_PUB_TOKEN_12345"

	cases := []MediaMTXOptions{
		func() MediaMTXOptions {
			o := validMediaMTXOptions()
			o.ReadPass = secretRead + "\ninjected: true"
			o.PublishPass = secretPub
			return o
		}(),
		func() MediaMTXOptions {
			o := validMediaMTXOptions()
			o.ReadPass = secretRead
			o.PublishPass = secretPub + "\r\ninjected: true"
			return o
		}(),
		func() MediaMTXOptions {
			o := validMediaMTXOptions()
			o.RTMPPort = 0
			o.ReadPass = secretRead
			o.PublishPass = secretPub
			return o
		}(),
	}

	for i, tc := range cases {
		_, err := RenderMediaMTXConfig(tc)
		if err == nil {
			t.Fatalf("case %d: expected validation error", i)
		}
		msg := err.Error()
		if strings.Contains(msg, secretRead) || strings.Contains(msg, secretPub) {
			t.Fatalf("case %d: error leaked secret password: %q", i, msg)
		}
	}
}
