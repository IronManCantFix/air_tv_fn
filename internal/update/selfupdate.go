package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// SelfUpdateAssetName is the release asset carrying the standalone Go binary.
	SelfUpdateAssetName = "airtv-linux-amd64.tar.gz"
	// SelfUpdateSumsName is the release asset listing SHA-256 digests for it.
	SelfUpdateSumsName = "SHA256SUMS.txt"

	maxSelfUpdateTarballBytes = 96 << 20  // 96 MiB
	maxSelfUpdateBinaryBytes  = 128 << 20 // 128 MiB extracted
	maxSumsBytes              = 64 << 10  // 64 KiB
	smokeTestTimeout          = 10 * time.Second
)

var (
	// ErrApplyInProgress means another binary apply already owns the update latch.
	ErrApplyInProgress = errors.New("binary apply already in progress")
	// ErrNoUpdate means the selected release is not newer than the running version.
	ErrNoUpdate = errors.New("no newer binary update available")
	// ErrSelfUpdateUnavailable means the process cannot replace its own executable.
	ErrSelfUpdateUnavailable = errors.New("self update is not available in this installation")
	// ErrNoSelfUpdateAsset means the release ships no binary tarball.
	ErrNoSelfUpdateAsset = errors.New("release does not provide a self-update package")
	// ErrBundleMismatch means the new binary expects different companion binaries,
	// so a full .fpk installation is required instead of a binary-only swap.
	ErrBundleMismatch = errors.New("bundle version mismatch: full fpk installation required")
	// ErrSmokeTestFailed means the downloaded binary did not run correctly.
	ErrSmokeTestFailed = errors.New("downloaded binary failed its smoke test")
)

var (
	versionBundleRe = regexp.MustCompile(`\bbundle=([0-9a-zA-Z._-]+)`)
	versionNumberRe = regexp.MustCompile(`(?m)^[ \t]*airtv[ \t]+v?([0-9]+\.[0-9]+\.[0-9]+)(?:[ \t]|$)`)
	// A process has one running executable, so all Service instances share the apply latch.
	binaryApplyMu sync.Mutex
)

// SelfUpdateStatus tells the UI whether a one-click binary update is possible here.
type SelfUpdateStatus struct {
	Capable bool   `json:"capable"`
	Reason  string `json:"reason,omitempty"`
	// AppliedVersion is set after a successful swap, before the process restarts.
	AppliedVersion string `json:"appliedVersion,omitempty"`
}

// SelfUpdateResult reports a completed binary swap that still needs a restart.
type SelfUpdateResult struct {
	Version     string `json:"version"`
	ExePath     string `json:"exePath"`
	Restarting  bool   `json:"restarting"`
	CompanionOK bool   `json:"companionOk"`
}

// parseSHA256Sums reads "<hex>  <name>" lines and returns the digest for name.
func parseSHA256Sums(text, name string) (string, bool) {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		digest := strings.ToLower(fields[0])
		// Accept both "name" and the "./name" form sha256sum emits for glob arguments.
		fileName := strings.TrimPrefix(fields[len(fields)-1], "*")
		fileName = strings.TrimPrefix(fileName, "./")
		if fileName == name && isValidSHA256(digest) {
			return digest, true
		}
	}
	return "", false
}

// extractBinaryFromTarGz returns the "airtv" member of a .tar.gz release asset.
func extractBinaryFromTarGz(blob []byte) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(blob))
	if err != nil {
		return nil, fmt.Errorf("open update archive: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read update archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		if strings.Contains(hdr.Name, "..") || filepath.Base(hdr.Name) != "airtv" {
			continue
		}
		bin, err := io.ReadAll(io.LimitReader(tr, maxSelfUpdateBinaryBytes+1))
		if err != nil {
			return nil, err
		}
		if len(bin) == 0 {
			return nil, errors.New("update archive contains an empty airtv binary")
		}
		if int64(len(bin)) > maxSelfUpdateBinaryBytes {
			return nil, errors.New("update archive airtv binary exceeds size limit")
		}
		return bin, nil
	}
	return nil, errors.New("update archive does not contain an airtv binary")
}

// selfUpdateCapability reports whether the running executable can be replaced.
func selfUpdateCapability(exePath string) (bool, string) {
	if strings.TrimSpace(exePath) == "" {
		return false, "无法定位当前程序文件"
	}
	dir := filepath.Dir(exePath)
	probe, err := os.CreateTemp(dir, ".airtv-write-probe-*")
	if err != nil {
		return false, "当前安装目录不可写（飞牛需以 root 权限运行应用才能一键更新）"
	}
	name := probe.Name()
	_ = probe.Close()
	_ = os.Remove(name)
	return true, ""
}

// runVersionCheck executes "<binary> --version" and returns its combined output.
func runVersionCheck(ctx context.Context, path string) (string, error) {
	checkCtx, cancel := context.WithTimeout(ctx, smokeTestTimeout)
	defer cancel()

	cmd := exec.CommandContext(checkCtx, path, "--version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return strings.TrimSpace(string(out)), err
	}
	return strings.TrimSpace(string(out)), nil
}

// parseBundleFromVersionOutput extracts the bundle marker from "--version" output.
func parseBundleFromVersionOutput(output string) string {
	m := versionBundleRe.FindStringSubmatch(output)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// parseVersionFromVersionOutput extracts the semantic version from "--version" output.
func parseVersionFromVersionOutput(output string) string {
	m := versionNumberRe.FindStringSubmatch(output)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// ApplyBinary downloads, verifies and atomically swaps the Go binary in place.
// The caller owns the restart: the new executable is already on disk when this returns.
func (s *Service) ApplyBinary(ctx context.Context) (SelfUpdateResult, error) {
	if !binaryApplyMu.TryLock() {
		return SelfUpdateResult{}, ErrApplyInProgress
	}
	defer binaryApplyMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	if s.exePath == "" {
		return SelfUpdateResult{}, ErrSelfUpdateUnavailable
	}
	if capable, reason := selfUpdateCapability(s.exePath); !capable {
		return SelfUpdateResult{}, fmt.Errorf("%w: %s", ErrSelfUpdateUnavailable, reason)
	}

	s.mu.RLock()
	latest := s.latest
	s.mu.RUnlock()

	var info ReleaseInfo
	if latest == nil {
		checked, err := s.Check(ctx)
		if err != nil {
			return SelfUpdateResult{}, err
		}
		info = checked
	} else {
		info = *latest
	}

	if !info.HasUpdate {
		return SelfUpdateResult{}, ErrNoUpdate
	}
	if !info.SelfUpdate || info.selfTarURL == "" || info.selfSumsURL == "" {
		return SelfUpdateResult{}, ErrNoSelfUpdateAsset
	}

	if !s.allowAnyHost {
		for _, candidate := range []string{info.selfTarURL, info.selfSumsURL} {
			if err := validateGitHubHTTPSURL(candidate); err != nil {
				return SelfUpdateResult{}, err
			}
		}
	}

	// 1. Fetch the digest list and pick the digest for our architecture.
	sums, err := s.fetchSmallFile(ctx, info.selfSumsURL, maxSumsBytes)
	if err != nil {
		return SelfUpdateResult{}, fmt.Errorf("download checksum list: %w", err)
	}
	wantSHA, ok := parseSHA256Sums(string(sums), SelfUpdateAssetName)
	if !ok {
		return SelfUpdateResult{}, ErrNoSelfUpdateAsset
	}

	// 2. Download the archive and verify it before touching anything on disk.
	tarBlob, err := s.fetchSmallFile(ctx, info.selfTarURL, maxSelfUpdateTarballBytes)
	if err != nil {
		return SelfUpdateResult{}, fmt.Errorf("download update package: %w", err)
	}
	sum := sha256.Sum256(tarBlob)
	if got := hex.EncodeToString(sum[:]); got != wantSHA {
		return SelfUpdateResult{}, fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, wantSHA[:12], got[:12])
	}

	newBinary, err := extractBinaryFromTarGz(tarBlob)
	if err != nil {
		return SelfUpdateResult{}, err
	}

	// 3. Stage, smoke test, then swap. The smoke test also reveals the new binary's
	// companion-binary bundle, so a Go-only swap cannot silently pair new code with
	// old ffmpeg/mediamtx/adb.
	stagedPath := s.exePath + ".new"
	if err := os.WriteFile(stagedPath, newBinary, 0o755); err != nil {
		return SelfUpdateResult{}, fmt.Errorf("stage new binary: %w", err)
	}
	stagedCleanup := true
	defer func() {
		if stagedCleanup {
			_ = os.Remove(stagedPath)
		}
	}()

	versionOut, err := runVersionCheck(ctx, stagedPath)
	if err != nil {
		return SelfUpdateResult{}, fmt.Errorf("%w: %v (%s)", ErrSmokeTestFailed, err, versionOut)
	}
	newVersion := parseVersionFromVersionOutput(versionOut)
	if newVersion == "" || newVersion != info.LatestVersion {
		return SelfUpdateResult{}, fmt.Errorf(
			"%w: 程序版本输出 %q 与发布版本 %q 不一致", ErrSmokeTestFailed, newVersion, info.LatestVersion)
	}
	newBundle := parseBundleFromVersionOutput(versionOut)
	if s.bundleID == "" || newBundle == "" || newBundle != s.bundleID {
		return SelfUpdateResult{}, fmt.Errorf(
			"%w: 当前 %q，新版 %q", ErrBundleMismatch, s.bundleID, newBundle)
	}

	// 4. Keep the previous binary for a manual rollback, then swap atomically.
	if current, readErr := os.ReadFile(s.exePath); readErr == nil && len(current) > 0 {
		_ = os.WriteFile(s.exePath+".bak", current, 0o755)
	}
	if err := os.Rename(stagedPath, s.exePath); err != nil {
		return SelfUpdateResult{}, fmt.Errorf("replace binary: %w", err)
	}
	stagedCleanup = false

	s.mu.Lock()
	s.selfUpdate.AppliedVersion = info.LatestVersion
	s.mu.Unlock()

	return SelfUpdateResult{
		Version:     info.LatestVersion,
		ExePath:     s.exePath,
		Restarting:  true,
		CompanionOK: true,
	}, nil
}

// fetchSmallFile downloads url into memory with an explicit byte cap.
func (s *Service) fetchSmallFile(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "AIR_TV/"+s.currentVersion)

	resp, err := s.downloadClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > limit {
		return nil, errors.New("response exceeds size limit")
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("response exceeds size limit")
	}
	return data, nil
}
