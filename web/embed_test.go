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

func TestAPIRequestModuleEmbedded(t *testing.T) {
	h := Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api.mjs", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api.mjs: status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "text/javascript") {
		t.Errorf("GET /api.mjs: Content-Type = %q, want text/javascript", got)
	}
	if !strings.Contains(rec.Body.String(), "export async function apiRequest") {
		t.Error("GET /api.mjs did not return the request module")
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
		`<title>电视投屏</title>`,
		`<span class="brand-name">电视投屏</span>`,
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
	} {
		if !strings.Contains(src, call) {
			t.Errorf("app.js missing header wiring %q", call)
		}
	}

	data, err = assets.ReadFile("api.mjs")
	if err != nil {
		t.Fatalf("read api.mjs: %v", err)
	}
	apiSrc := string(data)
	for _, want := range []string{
		`const CLIENT_HEADER = { "X-AirTV-Client": "web" };`,
		`Accept: "application/json",`,
		`...CLIENT_HEADER,`,
		`{ "Content-Type": "application/json" }`,
	} {
		if !strings.Contains(apiSrc, want) {
			t.Errorf("api.mjs missing request header wiring %q", want)
		}
	}
}

func TestStatusRequestsHaveTimeout(t *testing.T) {
	data, err := assets.ReadFile("app.js")
	if err != nil {
		t.Fatalf("read app.js: %v", err)
	}
	src := string(data)
	const prefix = `apiRequest("./api/v1/status"`
	calls := 0
	for offset := 0; offset < len(src); {
		rel := strings.Index(src[offset:], prefix)
		if rel < 0 {
			break
		}
		start := offset + rel
		args := start + len(prefix)
		end := strings.Index(src[args:], ")")
		if end < 0 {
			t.Fatalf("unterminated status request at byte %d", start)
		}
		call := src[start : args+end]
		if !strings.Contains(call, "timeoutMs: STATUS_REQUEST_TIMEOUT_MS") {
			t.Errorf("status request lacks STATUS_REQUEST_TIMEOUT_MS: %s", call)
		}
		calls++
		offset = args + end + 1
	}
	if calls == 0 {
		t.Fatal("app.js has no status requests")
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

// TestMobileTopbarCollapsesSecondaryActions guards the phone layout requirement:
// the five top-bar buttons did not fit next to the status, so the secondary ones
// must live in a menu behind a 更多 button while the primary ones stay visible.
func TestMobileTopbarCollapsesSecondaryActions(t *testing.T) {
	index, err := assets.ReadFile("index.html")
	if err != nil {
		t.Fatalf("read index.html: %v", err)
	}
	html := string(index)
	if !strings.Contains(html, `id="topbar-secondary"`) {
		t.Fatal("index.html must wrap the secondary actions in #topbar-secondary")
	}
	if !strings.Contains(html, `id="btn-topbar-more"`) {
		t.Fatal("index.html must provide the 更多 toggle")
	}
	// The remote toggle is a primary action: it must sit outside the collapsible
	// group, i.e. after the wrapper's closing tag.
	groupStart := strings.Index(html, `id="topbar-secondary"`)
	groupEnd := strings.Index(html[groupStart:], `</div>`)
	remoteIdx := strings.Index(html, `id="btn-remote-drawer"`)
	if groupStart < 0 || groupEnd < 0 || remoteIdx < 0 {
		t.Fatal("expected topbar-secondary, its closing tag and btn-remote-drawer")
	}
	if remoteIdx < groupStart+groupEnd {
		t.Error("the remote toggle must not be inside the collapsible secondary group")
	}
	// The screenshot/menu actions belong inside it.
	for _, id := range []string{`id="btn-take-screenshot"`, `id="btn-open-screenshots"`, `id="btn-open-logs"`} {
		idx := strings.Index(html, id)
		if idx < 0 || idx > groupStart+groupEnd {
			t.Errorf("%s must stay inside the collapsible group", id)
		}
	}

	css, err := assets.ReadFile("app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	styles := string(css)

	// Desktop keeps the buttons inline; the wrapper must be layout-transparent.
	if !strings.Contains(styles, ".topbar-secondary {\n  display: contents;") {
		t.Error("desktop must lay the secondary actions out inline (display: contents)")
	}
	// The 更多 button is hidden on desktop with enough specificity to beat `.btn`.
	if !strings.Contains(styles, ".topbar-actions .btn-topbar-more {\n  display: none;") {
		t.Error("the 更多 button must be hidden on desktop with a specific selector")
	}
	// Phones show the menu as a dropdown.
	for _, want := range []string{
		".topbar-actions .btn-topbar-more {\n    display: inline-flex;",
		".topbar-secondary.is-open {\n    display: flex;",
	} {
		if !strings.Contains(styles, want) {
			t.Errorf("app.css missing mobile menu rule %q", want)
		}
	}
}

// TestMobileRemoteIsCompact guards the second phone requirement: the remote took
// more than half the screen, so it now lays out in two columns with a smaller pad.
func TestMobileRemoteIsCompact(t *testing.T) {
	data, err := assets.ReadFile("app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	css := string(data)

	for _, want := range []string{
		// Two-column grid: top row, then D-pad beside the rockers, then nav row.
		`"top top"`,
		`"dpad rockers"`,
		`"nav nav"`,
		// The back/home/menu group needs its own area; sharing "top" overlapped them.
		".remote-nav-row {\n    grid-area: nav;",
		// Smaller pad than the previous 180px.
		"--remote-dpad: 138px;",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css missing compact mobile remote rule %q", want)
		}
	}

	// The landscape block must reset the grid, otherwise the portrait two-column
	// rules leak into a short landscape window and the pad collapses.
	if !strings.Contains(css, "display: flex;\n    flex-direction: column;\n    justify-content: flex-start;\n    grid-template-columns: none;") {
		t.Error("the landscape block must reset the portrait grid layout")
	}
}
