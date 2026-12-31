package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func makeTarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     0o755,
		Size:     int64(len(content)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatalf("write tar body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

// fakeBinaryScript returns a shell script that answers "--version" like AIR_TV does.
func fakeBinaryScript(version, bundle string) []byte {
	return []byte("#!/bin/sh\necho \"airtv " + version + " (test) bundle=" + bundle + "\"\n")
}

func writeFakeCurrentBinary(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "airtv")
	if err := os.WriteFile(path, fakeBinaryScript("0.1.0", "BUNDLE_A"), 0o755); err != nil {
		t.Fatalf("write current binary: %v", err)
	}
	return path
}

func TestParseSHA256Sums(t *testing.T) {
	sums := strings.Join([]string{
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  airtv-0.1.7-x86_64-unsigned.fpk",
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb *airtv-linux-amd64.tar.gz",
		"garbage line",
	}, "\n")

	digest, ok := parseSHA256Sums(sums, "airtv-linux-amd64.tar.gz")
	if !ok || digest != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("parse = (%q, %v), want the digest parsed past the binary marker", digest, ok)
	}
	if _, ok := parseSHA256Sums(sums, "missing.tgz"); ok {
		t.Fatal("expected missing asset to be rejected")
	}
}

func TestParseSHA256SumsRejectsBadDigest(t *testing.T) {
	sums := "not-a-digest  airtv-linux-amd64.tar.gz"
	if _, ok := parseSHA256Sums(sums, "airtv-linux-amd64.tar.gz"); ok {
		t.Fatal("expected invalid digest to be rejected")
	}
}

func TestExtractBinaryFromTarGz(t *testing.T) {
	payload := []byte("binary-bytes")
	blob := makeTarGz(t, "airtv", payload)

	got, err := extractBinaryFromTarGz(blob)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("extract = %q, want %q", got, payload)
	}
}

func TestExtractBinaryFromTarGzIgnoresOtherMembersAndTraversal(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, member := range []struct {
		name    string
		content string
	}{
		{"../evil/airtv", "evil"},
		{"docs/README.md", "readme"},
		{"airtv", "good"},
	} {
		_ = tw.WriteHeader(&tar.Header{
			Name:     member.name,
			Mode:     0o755,
			Size:     int64(len(member.content)),
			Typeflag: tar.TypeReg,
		})
		_, _ = tw.Write([]byte(member.content))
	}
	_ = tw.Close()
	_ = gz.Close()

	got, err := extractBinaryFromTarGz(buf.Bytes())
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if string(got) != "good" {
		t.Fatalf("extract = %q, want the top-level airtv member", got)
	}
}

func TestExtractBinaryFromTarGzMissingBinary(t *testing.T) {
	blob := makeTarGz(t, "other", []byte("x"))
	if _, err := extractBinaryFromTarGz(blob); err == nil {
		t.Fatal("expected error when the archive has no airtv member")
	}
}

func TestParseBundleFromVersionOutput(t *testing.T) {
	cases := map[string]string{
		"airtv 0.1.12 (abc123) bundle=deadbeef": "deadbeef",
		"airtv dev (unknown) bundle=dev":        "dev",
		"airtv 0.1.2 (abc)":                     "",
	}
	for output, want := range cases {
		if got := parseBundleFromVersionOutput(output); got != want {
			t.Errorf("parseBundleFromVersionOutput(%q) = %q, want %q", output, got, want)
		}
	}
}

func TestParseVersionFromVersionOutput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		output string
		want   string
	}{
		{name: "normal", output: "airtv 0.1.12 (abc) bundle=deadbeef", want: "0.1.12"},
		{name: "v prefix", output: "airtv v0.1.12 (abc) bundle=deadbeef", want: "0.1.12"},
		{name: "whitespace", output: "  \n\tairtv\tv0.1.12 \t(abc) bundle=deadbeef\n", want: "0.1.12"},
		{name: "trailing content", output: "airtv 0.1.12 (abc) bundle=deadbeef\npost-install diagnostics", want: "0.1.12"},
		{name: "dev rejected", output: "airtv dev (abc) bundle=deadbeef", want: ""},
		{name: "unknown rejected", output: "airtv unknown (abc) bundle=deadbeef", want: ""},
		{name: "blank rejected", output: " \t\n", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseVersionFromVersionOutput(tc.output); got != tc.want {
				t.Fatalf("parseVersionFromVersionOutput(%q) = %q, want %q", tc.output, got, tc.want)
			}
		})
	}
}

func TestSelfUpdateCapabilityUnwritableDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix permission semantics required")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Skipf("cannot drop directory permissions: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if capable, reason := selfUpdateCapability(filepath.Join(dir, "airtv")); capable {
		t.Fatalf("expected unwritable dir to be reported as unsupported, reason=%q", reason)
	}
}

// newSelfUpdateServer serves a release carrying the binary-only package.
func newSelfUpdateServer(t *testing.T, tarball []byte) (*httptest.Server, string, string) {
	return newSelfUpdateServerAtVersion(t, "0.1.12", tarball, nil)
}

func newSelfUpdateServerAtVersion(t *testing.T, version string, tarball []byte, downloads *atomic.Int32) (*httptest.Server, string, string) {
	t.Helper()
	sum := sha256.Sum256(tarball)
	sums := hex.EncodeToString(sum[:]) + "  " + SelfUpdateAssetName + "\n"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if downloads != nil && strings.HasPrefix(r.URL.Path, "/dl/") {
			downloads.Add(1)
		}
		switch r.URL.Path {
		case "/repos/IronManCantFix/air_tv_fn/releases":
			releases := []ghRelease{{
				TagName:    "v" + version,
				Name:       "AIR_TV v" + version,
				HTMLURL:    srv.URL + "/releases/tag/v" + version,
				Prerelease: false,
				Assets: []ghAsset{
					{
						Name:               "airtv-" + version + "-x86_64-unsigned.fpk",
						Size:               100,
						Digest:             "sha256:" + strings.Repeat("c", 64),
						BrowserDownloadURL: srv.URL + "/dl/airtv-" + version + "-x86_64-unsigned.fpk",
					},
					{
						Name:               SelfUpdateAssetName,
						Size:               int64(len(tarball)),
						BrowserDownloadURL: srv.URL + "/dl/" + SelfUpdateAssetName,
					},
					{
						Name:               SelfUpdateSumsName,
						Size:               int64(len(sums)),
						BrowserDownloadURL: srv.URL + "/dl/" + SelfUpdateSumsName,
					},
				},
			}}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(releases)
		case "/dl/" + SelfUpdateSumsName:
			_, _ = w.Write([]byte(sums))
		case "/dl/" + SelfUpdateAssetName:
			_, _ = w.Write(tarball)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, srv.URL, sums
}

func newTestService(t *testing.T, apiBase, exePath, bundle string) *Service {
	t.Helper()
	return NewService(Options{
		CurrentVersion: "0.1.11",
		CacheDir:       t.TempDir(),
		APIBaseURL:     apiBase,
		ExecutablePath: exePath,
		BundleID:       bundle,
		AllowAnyHost:   true,
	})
}

func TestApplyBinarySwapsExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script smoke test requires unix")
	}
	dir := t.TempDir()
	exePath := writeFakeCurrentBinary(t, dir)

	newScript := fakeBinaryScript("0.1.12", "BUNDLE_A")
	tarball := makeTarGz(t, "airtv", newScript)
	_, apiBase, _ := newSelfUpdateServer(t, tarball)

	svc := newTestService(t, apiBase, exePath, "BUNDLE_A")

	res, err := svc.ApplyBinary(context.Background())
	if err != nil {
		t.Fatalf("ApplyBinary: %v", err)
	}
	if res.Version != "0.1.12" || !res.Restarting || !res.CompanionOK {
		t.Fatalf("result = %+v, want version 0.1.12 restarting", res)
	}

	got, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read installed binary: %v", err)
	}
	if !bytes.Equal(got, newScript) {
		t.Fatal("installed binary does not match the downloaded package")
	}
	if info, err := os.Stat(exePath); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("installed binary is not executable: %v", err)
	}
	if _, err := os.Stat(exePath + ".bak"); err != nil {
		t.Fatalf("expected a .bak rollback copy: %v", err)
	}
	if _, err := os.Stat(exePath + ".new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged file should be gone after swap, stat err = %v", err)
	}

	// Snapshot exposes the applied version so the UI can watch the restart.
	if got := svc.Snapshot().SelfUpdate.AppliedVersion; got != "0.1.12" {
		t.Fatalf("snapshot appliedVersion = %q, want 0.1.12", got)
	}
}

func TestApplyBinaryRefusesBundleMismatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script smoke test requires unix")
	}
	dir := t.TempDir()
	exePath := writeFakeCurrentBinary(t, dir)
	original, _ := os.ReadFile(exePath)

	// New binary expects a different companion set (e.g. MediaMTX was upgraded).
	tarball := makeTarGz(t, "airtv", fakeBinaryScript("0.1.12", "BUNDLE_B"))
	_, apiBase, _ := newSelfUpdateServer(t, tarball)
	svc := newTestService(t, apiBase, exePath, "BUNDLE_A")

	_, err := svc.ApplyBinary(context.Background())
	if !errors.Is(err, ErrBundleMismatch) {
		t.Fatalf("err = %v, want ErrBundleMismatch", err)
	}

	now, _ := os.ReadFile(exePath)
	if !bytes.Equal(now, original) {
		t.Fatal("binary must not be replaced when companions changed")
	}
	if _, err := os.Stat(exePath + ".new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged file should be cleaned up, stat err = %v", err)
	}
}

func TestApplyBinaryRejectsChecksumMismatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	dir := t.TempDir()
	exePath := writeFakeCurrentBinary(t, dir)
	original, _ := os.ReadFile(exePath)

	tarball := makeTarGz(t, "airtv", fakeBinaryScript("0.1.12", "BUNDLE_A"))
	// Server advertises a digest that does not match the served bytes.
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/IronManCantFix/air_tv_fn/releases":
			releases := []ghRelease{{
				TagName: "v0.1.12",
				Assets: []ghAsset{
					{
						Name:               "airtv-0.1.12-x86_64-unsigned.fpk",
						BrowserDownloadURL: srv.URL + "/dl/airtv-0.1.12-x86_64-unsigned.fpk",
					},
					{Name: SelfUpdateAssetName, BrowserDownloadURL: srv.URL + "/dl/" + SelfUpdateAssetName},
					{Name: SelfUpdateSumsName, BrowserDownloadURL: srv.URL + "/dl/" + SelfUpdateSumsName},
				},
			}}
			_ = json.NewEncoder(w).Encode(releases)
		case "/dl/" + SelfUpdateSumsName:
			_, _ = w.Write([]byte(strings.Repeat("d", 64) + "  " + SelfUpdateAssetName + "\n"))
		case "/dl/" + SelfUpdateAssetName:
			_, _ = w.Write(tarball)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	svc := newTestService(t, srv.URL, exePath, "BUNDLE_A")
	_, err := svc.ApplyBinary(context.Background())
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("err = %v, want ErrChecksumMismatch", err)
	}
	now, _ := os.ReadFile(exePath)
	if !bytes.Equal(now, original) {
		t.Fatal("binary must not be replaced on checksum failure")
	}
}

func TestApplyBinaryRefusesBrokenNewBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	dir := t.TempDir()
	exePath := writeFakeCurrentBinary(t, dir)
	original, _ := os.ReadFile(exePath)

	// A binary that cannot run must be caught by the smoke test, not installed.
	tarball := makeTarGz(t, "airtv", []byte("#!/bin/sh\nexit 7\n"))
	_, apiBase, _ := newSelfUpdateServer(t, tarball)
	svc := newTestService(t, apiBase, exePath, "BUNDLE_A")

	if _, err := svc.ApplyBinary(context.Background()); !errors.Is(err, ErrSmokeTestFailed) {
		t.Fatalf("err = %v, want ErrSmokeTestFailed", err)
	}
	now, _ := os.ReadFile(exePath)
	if !bytes.Equal(now, original) {
		t.Fatal("binary must not be replaced when the smoke test fails")
	}
}

func TestApplyBinaryWithoutSelfUpdateAsset(t *testing.T) {
	dir := t.TempDir()
	exePath := writeFakeCurrentBinary(t, dir)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		releases := []ghRelease{{
			TagName: "v0.1.12",
			Assets: []ghAsset{{
				Name:               "airtv-0.1.12-x86_64-unsigned.fpk",
				BrowserDownloadURL: srv.URL + "/dl/airtv-0.1.12-x86_64-unsigned.fpk",
			}},
		}}
		_ = json.NewEncoder(w).Encode(releases)
	}))
	defer srv.Close()

	svc := newTestService(t, srv.URL, exePath, "BUNDLE_A")
	if _, err := svc.ApplyBinary(context.Background()); !errors.Is(err, ErrNoSelfUpdateAsset) {
		t.Fatalf("err = %v, want ErrNoSelfUpdateAsset", err)
	}
}

func TestApplyBinaryRejectsConcurrentApply(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script smoke test requires unix")
	}
	dir := t.TempDir()
	exePath := writeFakeCurrentBinary(t, dir)
	original, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read original binary: %v", err)
	}
	newScript := fakeBinaryScript("0.1.12", "BUNDLE_A")
	tarball := makeTarGz(t, "airtv", newScript)
	_, apiBase, _ := newSelfUpdateServer(t, tarball)
	svc := newTestService(t, apiBase, exePath, "BUNDLE_A")

	tarStarted := make(chan struct{})
	releaseTar := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseTar) }) }
	defer release()

	var tarCalls atomic.Int32
	svc.downloadClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/dl/"+SelfUpdateAssetName {
			return http.DefaultTransport.RoundTrip(req)
		}
		if tarCalls.Add(1) != 1 {
			return nil, errors.New("unexpected concurrent package download")
		}
		close(tarStarted)
		select {
		case <-releaseTar:
			return http.DefaultTransport.RoundTrip(req)
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	})

	firstDone := make(chan error, 1)
	go func() {
		_, applyErr := svc.ApplyBinary(context.Background())
		firstDone <- applyErr
	}()
	select {
	case <-tarStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first apply did not reach the package download")
	}

	secondDone := make(chan error, 1)
	go func() {
		_, applyErr := svc.ApplyBinary(context.Background())
		secondDone <- applyErr
	}()
	secondReturned := false
	select {
	case secondErr := <-secondDone:
		secondReturned = true
		if !errors.Is(secondErr, ErrApplyInProgress) {
			t.Errorf("second apply err = %v, want ErrApplyInProgress", secondErr)
		}
	case <-time.After(time.Second):
		t.Error("second apply did not fail immediately while the first was downloading")
	}
	if got := tarCalls.Load(); got != 1 {
		t.Errorf("package download calls = %d, want only the first apply", got)
	}
	now, readErr := os.ReadFile(exePath)
	if readErr != nil {
		t.Fatalf("read binary after second apply: %v", readErr)
	}
	if !bytes.Equal(now, original) {
		t.Fatal("second apply changed the binary while the first was still running")
	}

	release()
	if !secondReturned {
		<-secondDone
	}
	select {
	case firstErr := <-firstDone:
		if firstErr != nil {
			t.Fatalf("first apply: %v", firstErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first apply did not finish after the download was released")
	}
	now, err = os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read binary after first apply: %v", err)
	}
	if !bytes.Equal(now, newScript) {
		t.Fatal("first apply did not install the verified new binary")
	}
}

func TestApplyBinaryRejectsSameOrOlderReleaseBeforeDownload(t *testing.T) {
	for _, tc := range []struct {
		name           string
		currentVersion string
		releaseVersion string
	}{
		{name: "same version", currentVersion: "0.1.12", releaseVersion: "0.1.12"},
		{name: "downgrade", currentVersion: "0.1.13", releaseVersion: "0.1.12"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exePath := writeFakeCurrentBinary(t, dir)
			original, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatalf("read original binary: %v", err)
			}

			var downloads atomic.Int32
			tarball := makeTarGz(t, "airtv", fakeBinaryScript(tc.releaseVersion, "BUNDLE_A"))
			_, apiBase, _ := newSelfUpdateServerAtVersion(t, tc.releaseVersion, tarball, &downloads)
			svc := newTestService(t, apiBase, exePath, "BUNDLE_A")
			svc.currentVersion = tc.currentVersion
			if svc.latest != nil {
				t.Fatal("test must start without a cached release")
			}
			_, err = svc.ApplyBinary(context.Background())
			if !errors.Is(err, ErrNoUpdate) {
				t.Errorf("ApplyBinary err = %v, want ErrNoUpdate", err)
			}
			latest := svc.Snapshot().Latest
			if latest == nil || latest.CurrentVersion != tc.currentVersion || latest.LatestVersion != tc.releaseVersion || latest.HasUpdate {
				t.Errorf("checked release = %+v, want current=%s latest=%s HasUpdate=false", latest, tc.currentVersion, tc.releaseVersion)
			}
			if got := downloads.Load(); got != 0 {
				t.Errorf("/dl/ requests = %d, want rejection before download", got)
			}
			now, readErr := os.ReadFile(exePath)
			if readErr != nil {
				t.Fatalf("read binary: %v", readErr)
			}
			if !bytes.Equal(now, original) {
				t.Fatal("same-version or downgrade apply changed the original binary")
			}
		})
	}
}

func TestApplyBinaryRejectsMissingBundle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script smoke test requires unix")
	}
	for _, tc := range []struct {
		name          string
		currentBundle string
		newBundle     string
	}{
		{name: "current binary", currentBundle: "", newBundle: "BUNDLE_A"},
		{name: "new binary", currentBundle: "BUNDLE_A", newBundle: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			exePath := writeFakeCurrentBinary(t, dir)
			original, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatalf("read original binary: %v", err)
			}
			tarball := makeTarGz(t, "airtv", fakeBinaryScript("0.1.12", tc.newBundle))
			_, apiBase, _ := newSelfUpdateServer(t, tarball)
			svc := newTestService(t, apiBase, exePath, tc.currentBundle)

			_, err = svc.ApplyBinary(context.Background())
			if !errors.Is(err, ErrBundleMismatch) {
				t.Errorf("ApplyBinary err = %v, want ErrBundleMismatch", err)
			}
			now, readErr := os.ReadFile(exePath)
			if readErr != nil {
				t.Fatalf("read binary: %v", readErr)
			}
			if !bytes.Equal(now, original) {
				t.Fatal("apply with a missing bundle changed the original binary")
			}
		})
	}
}

func TestApplyBinaryRejectsVersionOutputMismatch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script smoke test requires unix")
	}
	dir := t.TempDir()
	exePath := writeFakeCurrentBinary(t, dir)
	original, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatalf("read original binary: %v", err)
	}
	tarball := makeTarGz(t, "airtv", fakeBinaryScript("0.1.13", "BUNDLE_A"))
	_, apiBase, _ := newSelfUpdateServer(t, tarball)
	svc := newTestService(t, apiBase, exePath, "BUNDLE_A")

	_, err = svc.ApplyBinary(context.Background())
	if !errors.Is(err, ErrSmokeTestFailed) {
		t.Errorf("ApplyBinary err = %v, want ErrSmokeTestFailed", err)
	}
	now, readErr := os.ReadFile(exePath)
	if readErr != nil {
		t.Fatalf("read binary: %v", readErr)
	}
	if !bytes.Equal(now, original) {
		t.Fatal("version mismatch changed the original binary")
	}
}

func TestSnapshotReportsSelfUpdateCapability(t *testing.T) {
	dir := t.TempDir()
	exePath := writeFakeCurrentBinary(t, dir)
	svc := newTestService(t, "https://api.github.com", exePath, "BUNDLE_A")

	snap := svc.Snapshot()
	if !snap.SelfUpdate.Capable {
		t.Fatalf("expected writable install dir to be capable, reason=%q", snap.SelfUpdate.Reason)
	}
	if snap.SelfUpdate.AppliedVersion != "" {
		t.Fatalf("appliedVersion should start empty, got %q", snap.SelfUpdate.AppliedVersion)
	}
}

func TestRunVersionCheckTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	dir := t.TempDir()
	slow := filepath.Join(dir, "slow")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatalf("write slow binary: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if _, err := runVersionCheck(ctx, slow); err == nil {
		t.Fatal("expected the smoke test to abort on timeout")
	}
}

func TestParseSHA256SumsAcceptsDotSlashPrefix(t *testing.T) {
	digest := strings.Repeat("e", 64)
	// sha256sum prints "./name" when given glob arguments; the app must still match.
	sums := digest + "  ./" + SelfUpdateAssetName + "\n"
	got, ok := parseSHA256Sums(sums, SelfUpdateAssetName)
	if !ok || got != digest {
		t.Fatalf("parse = (%q, %v), want the digest despite the ./ prefix", got, ok)
	}
}
