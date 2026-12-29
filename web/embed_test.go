package web

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNoExternalURL(t *testing.T) {
	forbidden := []string{
		"http://",
		"https://",
		"//cdn.",
		`"/api/v1/`,
		`'/api/v1/`,
		"`/api/v1/",
		`"/stream/`,
		`'/stream/`,
		"`/stream/",
	}

	err := fs.WalkDir(assets, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(assets, path)
		if err != nil {
			return err
		}
		content := strings.ToLower(string(data))
		for _, token := range forbidden {
			if strings.Contains(content, token) {
				t.Errorf("embedded file %q contains forbidden reference %q", path, token)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded assets: %v", err)
	}
}

func TestContentSecurityPolicy(t *testing.T) {
	h := Handler()

	for _, path := range []string{"/", "/app.css", "/app.js", "/state.mjs"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", path, rec.Code)
		}

		csp := rec.Header().Get("Content-Security-Policy")
		for _, directive := range []string{
			"default-src 'self'",
			"img-src 'self' data: blob:",
			"media-src 'self' blob:",
			"connect-src 'self'",
			"style-src 'self'",
			"script-src 'self'",
			"frame-ancestors 'self'",
			"base-uri 'self'",
		} {
			if !strings.Contains(csp, directive) {
				t.Errorf("GET %s: CSP %q missing %q", path, csp, directive)
			}
		}

		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("GET %s: X-Content-Type-Options = %q, want nosniff", path, got)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("GET %s: Referrer-Policy = %q, want no-referrer", path, got)
		}
	}
}

func TestIndexHasSections(t *testing.T) {
	h := Handler()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: status = %d, want 200", rec.Code)
	}

	body := rec.Body.String()
	required := []string{
		`id="status-bar"`,
		`id="video-section"`,
		`<video`,
		`id="remote-section"`,
		`id="settings-section"`,
		`href="./app.css"`,
		`src="./app.js"`,
		`id="input-tv-ip"`,
		`id="input-adb-port"`,
		`id="select-resolution"`,
		`id="select-fps"`,
		`id="input-bitrate"`,
		`id="input-ha-url"`,
		`id="input-ha-token"`,
		`type="password"`,
		`data-action="power"`,
		`data-action="input_switch"`,
		`data-action="mute"`,
		`data-action="up"`,
		`data-action="down"`,
		`data-action="left"`,
		`data-action="right"`,
		`data-action="ok"`,
		`data-action="back"`,
		`data-action="home"`,
		`data-action="menu"`,
		`data-action="volume_up"`,
		`data-action="volume_down"`,
		`data-action="channel_up"`,
		`data-action="channel_down"`,
	}
	for _, needle := range required {
		if !strings.Contains(body, needle) {
			t.Errorf("index.html missing required markup %q", needle)
		}
	}

	// Ensure strict CSP compliance (no inline style or inline event handlers).
	for _, bad := range []string{` style="`, ` onclick="`, ` onchange="`, ` onsubmit="`} {
		if strings.Contains(strings.ToLower(body), bad) {
			t.Errorf("index.html must not contain inline attribute %q", bad)
		}
	}
}

func TestMethodNotAllowed(t *testing.T) {
	h := Handler()

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /: status = %d, want 405", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
			t.Errorf("%s /: Allow = %q, want %q", method, allow, "GET, HEAD")
		}
		if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self'") {
			t.Errorf("%s /: missing CSP header on 405 response", method)
		}
	}

	headReq := httptest.NewRequest(http.MethodHead, "/", nil)
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK {
		t.Errorf("HEAD /: status = %d, want 200", headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD /: expected empty body, got %d bytes", headRec.Body.Len())
	}
}

func TestAssetsAreRevalidated(t *testing.T) {
	h := Handler()

	// A cached stale app.js would omit X-AirTV-Client and start failing with 403
	// after an update, so every asset must force revalidation.
	for _, path := range []string{"/", "/app.css", "/app.js", "/state.mjs", "/hlsplayer.mjs"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", path, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("GET %s: Cache-Control = %q, want no-cache", path, got)
		}
	}
}

func TestPageSendsClientHeaderOnWrites(t *testing.T) {
	// The API accepts a custom header as same-origin proof when the gateway rewrites
	// Host. If the page stopped sending it, LAN writes would 403 again.
	data, err := assets.ReadFile("app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	src := string(data)
	if !strings.Contains(src, "X-AirTV-Client") {
		t.Fatal("app.js must send the X-AirTV-Client header")
	}
	for _, call := range []string{
		"headers: {\n        ...CLIENT_HEADER,", // WHEP POST
		"headers: CLIENT_HEADER,",               // WHEP DELETE
		"...CLIENT_HEADER,",                     // apiRequest
	} {
		if !strings.Contains(src, call) {
			t.Errorf("app.js missing header wiring %q", call)
		}
	}
}

// TestRemoteDockNeverScrolls guards the layout requirement: the right-hand remote
// must scale with the window instead of showing its own scrollbar. The dock and its
// contents therefore must not carry overflow-y: auto/scroll, and the D-pad must size
// itself from viewport height rather than a fixed pixel value.
func TestRemoteDockNeverScrolls(t *testing.T) {
	data, err := assets.ReadFile("app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(data)

	// Split into rule blocks so a scrollbar anywhere inside a remote selector is caught.
	for _, block := range strings.Split(css, "}") {
		idx := strings.Index(block, "{")
		if idx < 0 {
			continue
		}
		selector := block[:idx]
		body := block[idx+1:]
		if !strings.Contains(selector, "remote") && !strings.Contains(selector, "dpad") && !strings.Contains(selector, "rocker") {
			continue
		}
		if strings.Contains(body, "overflow-y: auto") || strings.Contains(body, "overflow-y: scroll") {
			t.Errorf("remote selector must not scroll: %q", strings.TrimSpace(selector))
		}
	}

	// The dock is clipped, and the pad follows viewport height.
	if !strings.Contains(css, ".remote-dock {\n  /* The remote must fit the window instead of scrolling") {
		t.Error("expected the remote-dock sizing comment explaining why it must not scroll")
	}
	for _, want := range []string{
		"--remote-dpad: min(196px, 22vh)",
		"height: 100%;\n  max-height: var(--remote-dpad);",
		"aspect-ratio: 1 / 1",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css missing responsive remote rule %q", want)
		}
	}
}

// TestRemoteFeedbackFloats guards the layout requirement that a remote feedback
// banner must not shift the remote's controls. It therefore has to be positioned
// out of flow (fixed) rather than sitting in the dock's flex column.
func TestRemoteFeedbackFloats(t *testing.T) {
	data, err := assets.ReadFile("app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(data)

	block := ruleBody(css, ".remote-feedback,\n.remote-error")
	if block == "" {
		t.Fatal("app.css missing the shared .remote-feedback/.remote-error rule")
	}
	for _, want := range []string{"position: fixed", "top: calc(var(--topbar-h)", "left: 50%", "z-index:"} {
		if !strings.Contains(block, want) {
			t.Errorf("remote feedback rule missing %q (must float, not shift layout)", want)
		}
	}
	// An in-flow banner in the dock column is what shifted the buttons.
	if strings.Contains(block, "flex: 0 0 auto") {
		t.Error("remote feedback must not be a flex item in the dock column")
	}
}

// ruleBody returns the declarations of the first rule whose selector list matches.
func ruleBody(css, selector string) string {
	idx := strings.Index(css, selector)
	if idx < 0 {
		return ""
	}
	open := strings.Index(css[idx:], "{")
	if open < 0 {
		return ""
	}
	start := idx + open + 1
	end := strings.Index(css[start:], "}")
	if end < 0 {
		return ""
	}
	return css[start : start+end]
}

func TestDeviceConnectControlsPresent(t *testing.T) {
	h := Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="btn-device-connect"`,
		`id="btn-device-disconnect"`,
		`id="btn-device-connect-text"`,
		`id="btn-device-disconnect-text"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html missing %s", want)
		}
	}

	js, err := assets.ReadFile("app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	src := string(js)
	// The two actions must hit the dedicated endpoints: connect retries immediately,
	// disconnect stops retrying.
	for _, want := range []string{
		"./api/v1/device/connect",
		"./api/v1/device/disconnect",
		"renderDeviceControls",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("app.js missing %q", want)
		}
	}
}
