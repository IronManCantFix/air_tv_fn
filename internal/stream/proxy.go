package stream

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strconv"
	"strings"
)

const prefixHeader = "X-AirTV-Prefix"

type prefixCtxKey struct{}

// NewWHEPProxy returns a same-origin reverse proxy for /stream/whep and /stream/whep/*.
// It permits only POST, PATCH, DELETE, and OPTIONS, injects Basic Auth credentials,
// rewrites requests to /<streamPath>/whep..., and rewrites Location response headers
// so session URLs stay under the client's prefix (e.g. /app/airtv/stream/whep/<id>).
func NewWHEPProxy(targetBaseURL, streamPath, user, pass string, onStatus ...func(method, path string, status int)) (http.Handler, error) {
	target, authHeader, err := validateProxyArgs(targetBaseURL, streamPath, user, pass)
	if err != nil {
		return nil, err
	}

	upstreamPrefix := "/" + streamPath + "/whep"

	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			inPath := pr.In.URL.Path
			clientPrefix, rest, ok := splitStreamRoute(inPath, "/stream/whep")
			if !ok {
				rest = ""
			}
			if hdr := sanitizePrefix(pr.In.Header.Get(prefixHeader)); hdr != "" {
				clientPrefix = hdr
			}

			pr.SetURL(target)
			pr.Out.URL.Path = upstreamPrefix + rest
			pr.Out.URL.RawPath = ""
			pr.Out.Host = target.Host
			pr.Out.Header.Set("Authorization", authHeader)
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del(prefixHeader)
			pr.Out = pr.Out.WithContext(context.WithValue(pr.Out.Context(), prefixCtxKey{}, clientPrefix))
		},
		ModifyResponse: func(resp *http.Response) error {
			notifyUpstreamStatus(resp, onStatus)
			resp.Header.Del("Access-Control-Allow-Origin")
			// MediaMTX drops a WHEP session as soon as ICE fails or times out, so the
			// browser's teardown DELETE often races a session that is already gone.
			// DELETE is idempotent: report success instead of a noisy 404.
			if resp.Request != nil && resp.Request.Method == http.MethodDelete && resp.StatusCode == http.StatusNotFound {
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
				resp.StatusCode = http.StatusOK
				resp.Status = "200 OK"
				resp.Body = http.NoBody
				resp.ContentLength = 0
				resp.Header.Del("Content-Type")
				resp.Header.Set("Content-Length", "0")
				return nil
			}
			loc := resp.Header.Get("Location")
			if loc == "" {
				return nil
			}
			clientPrefix, _ := resp.Request.Context().Value(prefixCtxKey{}).(string)
			if rewritten, ok := rewriteWHEPLocation(loc, upstreamPrefix, clientPrefix); ok {
				resp.Header.Set("Location", rewritten)
			}
			return nil
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		default:
			w.Header().Set("Allow", "POST, PATCH, DELETE, OPTIONS")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		if _, rest, ok := splitStreamRoute(r.URL.Path, "/stream/whep"); !ok || hasTraversalSegment(rest) {
			http.NotFound(w, r)
			return
		}

		rp.ServeHTTP(w, r)
	}), nil
}

// NewHLSProxy returns a same-origin read-only reverse proxy for /stream/hls/*.
// It permits only GET and HEAD, only playlist/fMP4 file names, and injects Basic
// Auth credentials. MediaMTX's bundled HTML player page and scripts are not exposed.
func NewHLSProxy(targetBaseURL, streamPath, user, pass string, onStatus ...func(method, path string, status int)) (http.Handler, error) {
	target, authHeader, err := validateProxyArgs(targetBaseURL, streamPath, user, pass)
	if err != nil {
		return nil, err
	}
	upstreamPrefix := "/" + streamPath + "/"

	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			_, rest, _ := splitStreamRoute(pr.In.URL.Path, "/stream/hls")
			pr.SetURL(target)
			pr.Out.URL.Path = "/" + streamPath + rest
			pr.Out.URL.RawPath = ""
			q := pr.Out.URL.Query()
			// MediaMTX >= 1.2x answers a cookie-less playlist request with a 302 to
			// "/<path>/index.m3u8?cookieCheck=1". That absolute redirect escapes the
			// fnOS gateway prefix and cookies are stripped here anyway, so pre-satisfy
			// the check. Requests that already carry a muxer session need nothing.
			if q.Get("session") == "" && q.Get("cookieCheck") == "" {
				q.Set("cookieCheck", "1")
				pr.Out.URL.RawQuery = q.Encode()
			}
			pr.Out.Host = target.Host
			pr.Out.Header.Set("Authorization", authHeader)
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del(prefixHeader)
		},
		ModifyResponse: func(resp *http.Response) error {
			notifyUpstreamStatus(resp, onStatus)
			resp.Header.Del("Access-Control-Allow-Origin")
			resp.Header.Del("Set-Cookie")
			if loc := resp.Header.Get("Location"); loc != "" {
				// Keep any residual redirect inside our mount by making it relative.
				if u, err := url.Parse(loc); err == nil && u.Host == "" && strings.HasPrefix(u.Path, upstreamPrefix) {
					name := strings.TrimPrefix(u.Path, upstreamPrefix)
					if isSafeHLSName(name) {
						rel := name
						if u.RawQuery != "" {
							rel += "?" + u.RawQuery
						}
						resp.Header.Set("Location", rel)
						return nil
					}
				}
				resp.Header.Del("Location")
			}
			return nil
		},
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		if _, rest, ok := splitStreamRoute(r.URL.Path, "/stream/hls"); !ok || hasTraversalSegment(rest) || !isSafeHLSName(strings.TrimPrefix(rest, "/")) {
			http.NotFound(w, r)
			return
		}

		rp.ServeHTTP(w, r)
	}), nil
}

// notifyUpstreamStatus reports 4xx/5xx answers from MediaMTX so the in-app log can
// tell a missing stream (404) apart from a rejected proxy request.
func notifyUpstreamStatus(resp *http.Response, onStatus []func(method, path string, status int)) {
	if resp == nil || resp.Request == nil || len(onStatus) == 0 || onStatus[0] == nil {
		return
	}
	if resp.StatusCode < 400 {
		return
	}
	onStatus[0](resp.Request.Method, resp.Request.URL.Path, resp.StatusCode)
}

func validateProxyArgs(targetBaseURL, streamPath, user, pass string) (*url.URL, string, error) {
	if strings.TrimSpace(targetBaseURL) == "" {
		return nil, "", errors.New("proxy target URL is required")
	}
	u, err := url.Parse(targetBaseURL)
	if err != nil {
		return nil, "", errors.New("invalid proxy target URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, "", errors.New("proxy target URL must use http or https")
	}
	if u.User != nil {
		return nil, "", errors.New("proxy target URL must not include userinfo")
	}
	if u.Hostname() != "127.0.0.1" {
		return nil, "", errors.New("proxy target URL must bind to 127.0.0.1")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return nil, "", errors.New("proxy target URL must include a valid port")
	}
	if !isSafeStreamPath(streamPath) {
		return nil, "", errors.New("invalid stream path")
	}
	if !isSafeCredential(user) {
		return nil, "", errors.New("invalid proxy username")
	}
	if !isSafeCredential(pass) {
		return nil, "", errors.New("invalid proxy password")
	}

	token := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
	return u, "Basic " + token, nil
}

// splitStreamRoute splits a request path around a fixed mount suffix (such as
// "/stream/whep"), returning any leading gateway prefix (e.g. "/app/airtv") and
// trailing subpath ("" or "/...").
func splitStreamRoute(reqPath, mount string) (prefix, rest string, ok bool) {
	idx := strings.Index(reqPath, mount)
	if idx < 0 {
		return "", "", false
	}
	prefix = sanitizePrefix(reqPath[:idx])
	rest = reqPath[idx+len(mount):]
	if rest != "" && !strings.HasPrefix(rest, "/") {
		return "", "", false
	}
	return prefix, rest, true
}

func sanitizePrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return ""
	}
	if strings.ContainsAny(p, "\r\n") {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	cleaned := path.Clean(p)
	if cleaned == "/" || cleaned == "." || strings.Contains(cleaned, "..") {
		return ""
	}
	return strings.TrimRight(cleaned, "/")
}

// isSafeHLSName accepts only flat MediaMTX playlist and fMP4 file names such as
// "index.m3u8", "video1_stream.m3u8" or "ab12_video1_seg3.mp4".
func isSafeHLSName(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	if !strings.HasSuffix(name, ".m3u8") && !strings.HasSuffix(name, ".mp4") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return !strings.HasPrefix(name, ".")
}

func hasTraversalSegment(p string) bool {
	if p == "" {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func rewriteWHEPLocation(loc, upstreamPrefix, clientPrefix string) (string, bool) {
	u, err := url.Parse(loc)
	if err != nil {
		return "", false
	}
	locPath := u.Path
	if locPath != upstreamPrefix && !strings.HasPrefix(locPath, upstreamPrefix+"/") {
		return "", false
	}
	suffix := strings.TrimPrefix(locPath, upstreamPrefix)
	rewritten := clientPrefix + "/stream/whep" + suffix
	if u.RawQuery != "" {
		rewritten += "?" + u.RawQuery
	}
	return rewritten, true
}
