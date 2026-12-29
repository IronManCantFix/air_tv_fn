package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.1.8", "0.1.7", 1},
		{"0.1.10", "0.1.9", 1},
		{"0.2.0", "0.1.99", 1},
		{"v0.1.7", "0.1.7", 0},
		{"0.1.7", "0.1.8", -1},
		{"0.1.0", "dev", 1},
		{"dev", "0.1.0", -1},
		{"dev", "unknown", 0},
	}
	for _, tc := range cases {
		if got := CompareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestParseFPKVersion(t *testing.T) {
	valid := map[string]string{
		"airtv-0.1.7-x86_64-unsigned-nonrelease.fpk": "0.1.7",
		"airtv-0.2.0-x86_64.fpk":                     "0.2.0",
		"airtv-1.12.34-x86_64-beta.fpk":              "1.12.34",
	}
	for name, want := range valid {
		got, ok := ParseFPKVersion(name)
		if !ok || got != want {
			t.Errorf("ParseFPKVersion(%q) = (%q, %v), want (%q, true)", name, got, ok, want)
		}
	}
	for _, bad := range []string{"airtv-0.1.7-x86_64.fpk.sha256", "other-1.0.0.fpk", "../airtv-0.1.7-x86_64.fpk"} {
		if got, ok := ParseFPKVersion(bad); ok {
			t.Errorf("ParseFPKVersion(%q) unexpectedly succeeded with %q", bad, got)
		}
	}
}

func TestCheckSelectsHighestVersionAcrossReleases(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/IronManCantFix/air_tv_fn/releases" {
			releases := []ghRelease{
				{
					TagName:    "preview",
					Name:       "AIR_TV Preview (main)",
					HTMLURL:    srv.URL + "/releases/tag/preview",
					Prerelease: true,
					Body:       "Latest preview build",
					Assets: []ghAsset{
						{
							Name:               "airtv-0.1.8-x86_64-unsigned-nonrelease.fpk",
							Size:               1024,
							Digest:             "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
							BrowserDownloadURL: srv.URL + "/dl/0.1.8.fpk",
						},
					},
				},
				{
					TagName:    "v0.1.5",
					Name:       "AIR_TV v0.1.5",
					HTMLURL:    srv.URL + "/releases/tag/v0.1.5",
					Prerelease: false,
					Assets: []ghAsset{
						{
							Name:               "airtv-0.1.5-x86_64.fpk",
							Size:               900,
							Digest:             "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
							BrowserDownloadURL: srv.URL + "/dl/0.1.5.fpk",
						},
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(releases)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	svc := NewService(Options{
		CurrentVersion: "0.1.7",
		CacheDir:       t.TempDir(),
		APIBaseURL:     srv.URL,
		Client:         srv.Client(),
		AllowAnyHost:   true,
	})

	info, err := svc.Check(context.Background())
	if err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if info.LatestVersion != "0.1.8" {
		t.Fatalf("LatestVersion = %q, want 0.1.8", info.LatestVersion)
	}
	if !info.HasUpdate {
		t.Fatalf("expected HasUpdate = true for 0.1.7 -> 0.1.8")
	}
	if info.TagName != "preview" {
		t.Fatalf("TagName = %q, want preview", info.TagName)
	}
}

func TestFetchDownloadsVerifiesSHA256AndServesFile(t *testing.T) {
	fpkPayload := bytes.Repeat([]byte("FPK-TEST-PAYLOAD-"), 512)
	sum := sha256.Sum256(fpkPayload)
	sumHex := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/IronManCantFix/air_tv_fn/releases":
			releases := []ghRelease{
				{
					TagName:    "preview",
					Name:       "AIR_TV Preview",
					HTMLURL:    srv.URL + "/releases/tag/preview",
					Prerelease: true,
					Assets: []ghAsset{
						{
							Name:               "airtv-0.1.9-x86_64-unsigned-nonrelease.fpk",
							Size:               int64(len(fpkPayload)),
							BrowserDownloadURL: srv.URL + "/dl/airtv-0.1.9.fpk",
						},
						{
							Name:               "airtv-0.1.9-x86_64-unsigned-nonrelease.fpk.sha256",
							Size:               109,
							BrowserDownloadURL: srv.URL + "/dl/airtv-0.1.9.fpk.sha256",
						},
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(releases)
		case "/dl/airtv-0.1.9.fpk.sha256":
			_, _ = w.Write([]byte(sumHex + "  airtv-0.1.9-x86_64-unsigned-nonrelease.fpk\n"))
		case "/dl/airtv-0.1.9.fpk":
			_, _ = w.Write(fpkPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	svc := NewService(Options{
		CurrentVersion: "0.1.7",
		CacheDir:       cacheDir,
		APIBaseURL:     srv.URL,
		Client:         srv.Client(),
		AllowAnyHost:   true,
	})

	if _, err := svc.StartFetch(context.Background()); err != nil {
		t.Fatalf("StartFetch failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap := svc.Snapshot()
		if snap.Download.State == "ready" {
			break
		}
		if snap.Download.State == "error" {
			t.Fatalf("unexpected download error: %s", snap.Download.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}

	snap := svc.Snapshot()
	if snap.Download.State != "ready" || snap.Download.SHA256 != sumHex {
		t.Fatalf("unexpected final download snapshot: %+v", snap.Download)
	}

	name, rc, size, err := svc.OpenReady()
	if err != nil {
		t.Fatalf("OpenReady failed: %v", err)
	}
	defer rc.Close()

	gotBytes, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read ready package: %v", err)
	}
	if name != "airtv-0.1.9-x86_64-unsigned-nonrelease.fpk" || size != int64(len(fpkPayload)) || !bytes.Equal(gotBytes, fpkPayload) {
		t.Fatalf("OpenReady mismatch: name=%q size=%d len=%d", name, size, len(gotBytes))
	}
}

func TestFetchRejectsChecksumMismatch(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/IronManCantFix/air_tv_fn/releases":
			releases := []ghRelease{
				{
					TagName:    "preview",
					Prerelease: true,
					Assets: []ghAsset{
						{
							Name:               "airtv-0.1.9-x86_64-unsigned-nonrelease.fpk",
							Size:               12,
							Digest:             "sha256:0000000000000000000000000000000000000000000000000000000000000001",
							BrowserDownloadURL: srv.URL + "/dl/bad.fpk",
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(releases)
		case "/dl/bad.fpk":
			_, _ = w.Write([]byte("corrupt-data"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	svc := NewService(Options{
		CurrentVersion: "0.1.7",
		CacheDir:       cacheDir,
		APIBaseURL:     srv.URL,
		Client:         srv.Client(),
		AllowAnyHost:   true,
	})

	if _, err := svc.StartFetch(context.Background()); err != nil {
		t.Fatalf("StartFetch failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if svc.Snapshot().Download.State == "error" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if snap := svc.Snapshot(); snap.Download.State != "error" {
		t.Fatalf("expected error state on checksum mismatch, got %+v", snap.Download)
	}
	if _, _, _, err := svc.OpenReady(); !errors.Is(err, ErrNotReady) {
		t.Fatalf("expected ErrNotReady after checksum mismatch, got %v", err)
	}
	if entries, _ := os.ReadDir(cacheDir); len(entries) != 0 {
		t.Fatalf("expected empty cacheDir after rejected download, found %d files", len(entries))
	}
	_ = filepath.Join(cacheDir, "unused")
}

func TestValidateGitHubHTTPSURL(t *testing.T) {
	for _, okURL := range []string{
		"https://api.github.com/repos/IronManCantFix/air_tv_fn/releases",
		"https://github.com/IronManCantFix/air_tv_fn/releases/download/preview/airtv-0.1.8-x86_64-unsigned-nonrelease.fpk",
		"https://objects.githubusercontent.com/github-production-release-asset-123/file",
		"https://release-assets.githubusercontent.com/file",
	} {
		if err := validateGitHubHTTPSURL(okURL); err != nil {
			t.Errorf("expected allowed URL %q, got %v", okURL, err)
		}
	}

	for _, badURL := range []string{
		"http://github.com/IronManCantFix/air_tv_fn",
		"https://evil.example.com/airtv.fpk",
		"https://127.0.0.1/airtv.fpk",
		"https://user:pass@github.com/file",
		"file:///etc/passwd",
	} {
		if err := validateGitHubHTTPSURL(badURL); err == nil {
			t.Errorf("expected untrusted URL %q to fail", badURL)
		}
	}
}
