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
