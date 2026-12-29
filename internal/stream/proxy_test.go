package stream

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWHEPProxyInjectsAuthAndRewritesLocation(t *testing.T) {
	const (
		user = "reader"
		pass = "s3cr3t"
	)
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))

	var lastMethod, lastPath, lastAuth, lastCookie string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastMethod = r.Method
		lastPath = r.URL.Path
		lastAuth = r.Header.Get("Authorization")
		lastCookie = r.Header.Get("Cookie")

		switch r.Method {
		case http.MethodPost:
			w.Header().Set("Location", "/airtv/whep/sess-42")
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Content-Type", "application/sdp")
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, "v=0\r\n")
		case http.MethodPatch, http.MethodDelete, http.MethodOptions:
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer upstream.Close()

	handler, err := NewWHEPProxy(upstream.URL, "airtv", user, pass)
	if err != nil {
		t.Fatalf("NewWHEPProxy failed: %v", err)
	}

	t.Run("without gateway prefix", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/stream/whep", strings.NewReader("v=0\r\n"))
		req.Header.Set("Cookie", "fnos_session=secret")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("status=%d, want 201", rec.Code)
		}
		if lastMethod != http.MethodPost || lastPath != "/airtv/whep" {
			t.Fatalf("upstream got %s %s, want POST /airtv/whep", lastMethod, lastPath)
		}
		if lastAuth != wantAuth {
			t.Fatalf("upstream Authorization=%q, want %q", lastAuth, wantAuth)
		}
		if lastCookie != "" {
			t.Fatalf("cookie should be stripped, got %q", lastCookie)
		}
		if got := rec.Header().Get("Location"); got != "/stream/whep/sess-42" {
			t.Fatalf("Location=%q, want /stream/whep/sess-42", got)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("expected upstream CORS wildcard stripped, got %q", got)
		}
	})

	t.Run("with /app/airtv path prefix", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/app/airtv/stream/whep", strings.NewReader("v=0\r\n"))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("status=%d, want 201", rec.Code)
		}
		if lastPath != "/airtv/whep" {
			t.Fatalf("upstream path=%q, want /airtv/whep", lastPath)
		}
		if got := rec.Header().Get("Location"); got != "/app/airtv/stream/whep/sess-42" {
			t.Fatalf("Location=%q, want /app/airtv/stream/whep/sess-42", got)
		}
	})

	t.Run("with X-AirTV-Prefix header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/stream/whep", strings.NewReader("v=0\r\n"))
		req.Header.Set("X-AirTV-Prefix", "/app/airtv")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("status=%d, want 201", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/app/airtv/stream/whep/sess-42" {
			t.Fatalf("Location=%q, want /app/airtv/stream/whep/sess-42", got)
		}
	})

	t.Run("session PATCH and DELETE rewrite subpath", func(t *testing.T) {
		for _, method := range []string{http.MethodPatch, http.MethodDelete, http.MethodOptions} {
			req := httptest.NewRequest(method, "/app/airtv/stream/whep/sess-42", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("%s status=%d, want 204", method, rec.Code)
			}
			if lastPath != "/airtv/whep/sess-42" {
				t.Fatalf("%s upstream path=%q, want /airtv/whep/sess-42", method, lastPath)
			}
		}
	})

	t.Run("rejects disallowed methods", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			req := httptest.NewRequest(method, "/stream/whep", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s status=%d, want 405", method, rec.Code)
			}
		}
	})
}

func TestHLSProxyRejectsWriteMethods(t *testing.T) {
	const (
		user = "hls_reader"
		pass = "hls_pass"
	)
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))

	upstreamCalled := 0
	var lastPath, lastAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalled++
		lastPath = r.URL.Path
		lastAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "#EXTM3U\n")
	}))
	defer upstream.Close()

	handler, err := NewHLSProxy(upstream.URL, "airtv", user, pass)
	if err != nil {
		t.Fatalf("NewHLSProxy failed: %v", err)
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		req := httptest.NewRequest(method, "/stream/hls/index.m3u8", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status=%d, want 405", method, rec.Code)
		}
	}
	if upstreamCalled != 0 {
		t.Fatalf("expected 0 upstream calls for disallowed methods, got %d", upstreamCalled)
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		req := httptest.NewRequest(method, "/app/airtv/stream/hls/index.m3u8", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d, want 200", method, rec.Code)
		}
		if lastPath != "/airtv/index.m3u8" {
			t.Fatalf("%s upstream path=%q, want /airtv/index.m3u8", method, lastPath)
		}
		if lastAuth != wantAuth {
			t.Fatalf("%s upstream auth=%q, want %q", method, lastAuth, wantAuth)
		}
	}
}

func TestHLSProxyCookieCheckAndAllowlist(t *testing.T) {
	var lastPath, lastQuery, lastCookie string
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		lastPath = r.URL.Path
		lastQuery = r.URL.RawQuery
		lastCookie = r.Header.Get("Cookie")
		if r.URL.Query().Get("session") == "" && r.URL.Query().Get("cookieCheck") == "" {
			http.SetCookie(w, &http.Cookie{Name: "cookieCheck", Value: "1"})
			w.Header().Set("Location", "/airtv/index.m3u8?cookieCheck=1")
			w.WriteHeader(http.StatusFound)
			return
		}
		if r.URL.Path == "/airtv/redirect.m3u8" {
			w.Header().Set("Location", "/airtv/index.m3u8?cookieCheck=1")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "#EXTM3U\n")
	}))
	defer upstream.Close()

	handler, err := NewHLSProxy(upstream.URL, "airtv", "reader", "pass")
	if err != nil {
		t.Fatalf("NewHLSProxy failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/app/airtv/stream/hls/index.m3u8", nil)
	req.Header.Set("Cookie", "fnos_session=secret")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("index.m3u8 status=%d, want 200 (cookieCheck must be pre-satisfied)", rec.Code)
	}
	if lastQuery != "cookieCheck=1" || lastCookie != "" {
		t.Fatalf("upstream query=%q cookie=%q, want cookieCheck=1 and no cookie", lastQuery, lastCookie)
	}
	if rec.Header().Get("Set-Cookie") != "" {
		t.Fatalf("Set-Cookie must not leak to client")
	}

	req = httptest.NewRequest(http.MethodGet, "/stream/hls/video1_stream.m3u8?session=abc", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || lastPath != "/airtv/video1_stream.m3u8" || lastQuery != "session=abc" {
		t.Fatalf("media playlist code=%d path=%q query=%q", rec.Code, lastPath, lastQuery)
	}

	req = httptest.NewRequest(http.MethodGet, "/app/airtv/stream/hls/redirect.m3u8?session=x", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if got := rec.Header().Get("Location"); got != "index.m3u8?cookieCheck=1" {
		t.Fatalf("redirect Location=%q, want relative index.m3u8?cookieCheck=1", got)
	}

	before := calls
	for _, p := range []string{"/stream/hls", "/stream/hls/", "/stream/hls/hls.min.js", "/stream/hls/sub/x.mp4", "/stream/hls/.hidden.mp4", "/stream/hls/a%2F..%2Fb.mp4"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status=%d, want 404", p, rec.Code)
		}
	}
	if calls != before {
		t.Fatalf("disallowed HLS names must not reach upstream")
	}
}

func TestWHEPProxyDeleteIsIdempotent(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"status":"error","error":"session not found"}`)
	}))
	defer upstream.Close()

	handler, err := NewWHEPProxy(upstream.URL, "airtv", "reader", "pass")
	if err != nil {
		t.Fatalf("NewWHEPProxy failed: %v", err)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/app/airtv/stream/whep/22c56217-51e5", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("DELETE on gone session code=%d body=%q, want 200 empty", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/stream/whep", strings.NewReader("v=0")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST 404 must pass through unchanged, got %d", rec.Code)
	}
}
