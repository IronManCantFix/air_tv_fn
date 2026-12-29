package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRepo is the pinned GitHub repository for AIR_TV releases.
	DefaultRepo = "IronManCantFix/air_tv_fn"
	// DefaultAPIBaseURL is the GitHub REST API base URL.
	DefaultAPIBaseURL = "https://api.github.com"

	defaultCheckTimeout    = 15 * time.Second
	defaultDownloadTimeout = 10 * time.Minute
	maxAPIResponseBytes    = 2 << 20   // 2 MiB
	maxSHAFileBytes        = 4096      // 4 KiB
	maxFPKBytes            = 300 << 20 // 300 MiB safety cap
	maxNotesChars          = 1200
)

var (
	// ErrNoRelease indicates no GitHub release containing an x86_64 .fpk asset was found.
	ErrNoRelease = errors.New("no fpk release found on GitHub")
	// ErrDownloadInProgress indicates a download is already running.
	ErrDownloadInProgress = errors.New("update download already in progress")
	// ErrNotReady indicates no verified .fpk package is ready to download.
	ErrNotReady = errors.New("no verified update package ready")
	// ErrChecksumMismatch indicates the downloaded .fpk failed SHA-256 verification.
	ErrChecksumMismatch = errors.New("downloaded package sha256 mismatch")
	// ErrUntrustedURL indicates a download URL or redirect pointed outside allowed GitHub HTTPS hosts.
	ErrUntrustedURL = errors.New("untrusted update download url")
)

var (
	fpkVersionRe = regexp.MustCompile(`^airtv-(\d+\.\d+\.\d+)-x86_64(?:-[A-Za-z0-9._-]+)?\.fpk$`)
	semverRe     = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)
	hex64Re      = regexp.MustCompile(`\b([0-9a-fA-F]{64})\b`)
	safeAssetRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+\.fpk$`)
)

// ReleaseInfo describes the newest AIR_TV package discovered on GitHub Releases.
type ReleaseInfo struct {
	CurrentVersion string    `json:"currentVersion"`
	LatestVersion  string    `json:"latestVersion"`
	HasUpdate      bool      `json:"hasUpdate"`
	TagName        string    `json:"tagName"`
	ReleaseName    string    `json:"releaseName"`
	Prerelease     bool      `json:"prerelease"`
	PublishedAt    string    `json:"publishedAt"`
	ReleaseURL     string    `json:"releaseUrl"`
	AssetName      string    `json:"assetName"`
	AssetSize      int64     `json:"assetSize"`
	SHA256         string    `json:"sha256"`
	Notes          string    `json:"notes"`
	CheckedAt      time.Time `json:"checkedAt"`

	// SelfUpdate is true when the release also ships the binary-only package used
	// by one-click in-app updates (airtv-linux-amd64.tar.gz + SHA256SUMS.txt).
	SelfUpdate    bool   `json:"selfUpdate"`
	SelfAssetSize int64  `json:"selfAssetSize,omitempty"`
	SelfSHA256    string `json:"selfSha256,omitempty"`

	downloadURL string
	shaURL      string
	selfTarURL  string
	selfSumsURL string
}

// Progress reports the state of downloading and verifying the latest .fpk on the NAS.
type Progress struct {
	State           string `json:"state"` // idle | downloading | verifying | ready | error
	DownloadedBytes int64  `json:"downloadedBytes"`
	TotalBytes      int64  `json:"totalBytes"`
	Percent         int    `json:"percent"`
	ReadyFile       string `json:"readyFile,omitempty"`
	ReadyVersion    string `json:"readyVersion,omitempty"`
	SHA256          string `json:"sha256,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Snapshot is the complete JSON payload returned by /api/v1/update endpoints.
type Snapshot struct {
	CurrentVersion string           `json:"currentVersion"`
	Repo           string           `json:"repo"`
	Latest         *ReleaseInfo     `json:"latest,omitempty"`
	Download       Progress         `json:"download"`
	SelfUpdate     SelfUpdateStatus `json:"selfUpdate"`
}

// Options configures the GitHub update service.
type Options struct {
	Repo           string
	CurrentVersion string
	CacheDir       string
	APIBaseURL     string
	Client         *http.Client
	AllowAnyHost   bool // For unit tests using httptest.Server only.
	// ExecutablePath is the binary one-click updates replace (defaults to os.Executable).
	ExecutablePath string
	// BundleID identifies the companion binary set (adb/ffmpeg/mediamtx/scrcpy) this
	// build expects; a binary-only update is refused when it differs.
	BundleID string
}

// Service checks GitHub Releases for newer AIR_TV packages, fetches and SHA-256
// verifies the .fpk onto the NAS, and streams the verified package to the browser.
type Service struct {
	repo           string
	currentVersion string
	cacheDir       string
	apiBaseURL     string
	allowAnyHost   bool
	apiClient      *http.Client
	downloadClient *http.Client

	exePath  string
	bundleID string

	mu         sync.RWMutex
	latest     *ReleaseInfo
	progress   Progress
	readyPath  string
	selfUpdate SelfUpdateStatus
}

// NewService constructs a GitHub release updater service.
func NewService(opts Options) *Service {
	repo := strings.TrimSpace(opts.Repo)
	if repo == "" {
		repo = DefaultRepo
	}
	apiBase := strings.TrimRight(strings.TrimSpace(opts.APIBaseURL), "/")
	if apiBase == "" {
		apiBase = DefaultAPIBaseURL
	}
	curVer := strings.TrimPrefix(strings.TrimSpace(opts.CurrentVersion), "v")
	if curVer == "" {
		curVer = "dev"
	}

	exePath := strings.TrimSpace(opts.ExecutablePath)
	if exePath == "" {
		if exe, exeErr := os.Executable(); exeErr == nil {
			if resolved, resolveErr := filepath.EvalSymlinks(exe); resolveErr == nil {
				exePath = resolved
			} else {
				exePath = exe
			}
		}
	}

	s := &Service{
		repo:           repo,
		currentVersion: curVer,
		cacheDir:       strings.TrimSpace(opts.CacheDir),
		apiBaseURL:     apiBase,
		allowAnyHost:   opts.AllowAnyHost,
		exePath:        exePath,
		bundleID:       strings.TrimSpace(opts.BundleID),
		progress: Progress{
			State: "idle",
		},
	}
	s.selfUpdate.Capable, s.selfUpdate.Reason = selfUpdateCapability(exePath)

	s.apiClient = s.buildClient(opts.Client, defaultCheckTimeout)
	s.downloadClient = s.buildClient(opts.Client, defaultDownloadTimeout)
	return s
}

func (s *Service) buildClient(base *http.Client, timeout time.Duration) *http.Client {
	var c http.Client
	if base != nil {
		c = *base
		if c.Timeout <= 0 {
			c.Timeout = timeout
		}
	} else {
		var tr http.RoundTripper
		if dt, ok := http.DefaultTransport.(*http.Transport); ok {
			tr = dt.Clone()
		} else {
			tr = &http.Transport{}
		}
		c = http.Client{
			Transport: tr,
			Timeout:   timeout,
		}
	}

	prevRedirect := c.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if !s.allowAnyHost {
			if err := validateGitHubHTTPSURL(req.URL.String()); err != nil {
				return err
			}
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}
	return &c
}

// Snapshot returns a thread-safe copy of the latest check and download state.
func (s *Service) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var latestCopy *ReleaseInfo
	if s.latest != nil {
		cp := *s.latest
		latestCopy = &cp
	}
	return Snapshot{
		CurrentVersion: s.currentVersion,
		Repo:           s.repo,
		Latest:         latestCopy,
		Download:       s.progress,
		SelfUpdate:     s.selfUpdate,
	}
}

type ghRelease struct {
	TagName     string    `json:"tag_name"`
	Name        string    `json:"name"`
	HTMLURL     string    `json:"html_url"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt string    `json:"published_at"`
	Assets      []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	Digest             string `json:"digest"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// Check queries GitHub Releases and picks the highest-versioned x86_64 .fpk package.
func (s *Service) Check(ctx context.Context) (ReleaseInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	reqURL := fmt.Sprintf("%s/repos/%s/releases?per_page=10", s.apiBaseURL, s.repo)
	if !s.allowAnyHost {
		if err := validateGitHubHTTPSURL(reqURL); err != nil {
			return ReleaseInfo{}, err
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return ReleaseInfo{}, fmt.Errorf("create github request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "AIR_TV/"+s.currentVersion)

	resp, err := s.apiClient.Do(req)
	if err != nil {
		return ReleaseInfo{}, fmt.Errorf("query github releases: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return ReleaseInfo{}, fmt.Errorf("github api returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return ReleaseInfo{}, fmt.Errorf("read github releases response: %w", err)
	}

	var releases []ghRelease
	if err := json.Unmarshal(body, &releases); err != nil {
		return ReleaseInfo{}, fmt.Errorf("decode github releases: %w", err)
	}

	best, ok := selectBestRelease(releases, s.currentVersion, s.allowAnyHost)
	if !ok {
		return ReleaseInfo{}, ErrNoRelease
	}

	// If GitHub didn't populate asset.digest, fetch the companion .sha256 file when present.
	if best.SHA256 == "" && best.shaURL != "" {
		if sha, shaErr := s.fetchSHA256File(ctx, best.shaURL); shaErr == nil {
			best.SHA256 = sha
		}
	}

	best.CheckedAt = time.Now().UTC()

	s.mu.Lock()
	s.latest = &best
	s.mu.Unlock()

	return best, nil
}

// StartFetch checks for the latest release (if not yet checked) and begins downloading
// and verifying the .fpk onto the NAS in the background.
func (s *Service) StartFetch(ctx context.Context) (Progress, error) {
	if s.cacheDir == "" {
		return Progress{}, errors.New("update cache directory is not configured")
	}

	s.mu.RLock()
	curProgress := s.progress
	latest := s.latest
	s.mu.RUnlock()

	if curProgress.State == "downloading" || curProgress.State == "verifying" {
		return curProgress, ErrDownloadInProgress
	}

	var info ReleaseInfo
	if latest == nil {
		checked, err := s.Check(ctx)
		if err != nil {
			return Progress{}, err
		}
		info = checked
	} else {
		info = *latest
	}

	if !safeAssetRe.MatchString(info.AssetName) || info.downloadURL == "" {
		return Progress{}, ErrNoRelease
	}
	if !s.allowAnyHost {
		if err := validateGitHubHTTPSURL(info.downloadURL); err != nil {
			return Progress{}, err
		}
	}

	// If the exact verified file is already cached on disk, return ready immediately.
	targetPath := filepath.Join(s.cacheDir, info.AssetName)
	if info.SHA256 != "" {
		if ok, _ := verifyFileSHA256(targetPath, info.SHA256); ok {
			s.mu.Lock()
			s.readyPath = targetPath
			s.progress = Progress{
				State:           "ready",
				DownloadedBytes: info.AssetSize,
				TotalBytes:      info.AssetSize,
				Percent:         100,
				ReadyFile:       info.AssetName,
				ReadyVersion:    info.LatestVersion,
				SHA256:          info.SHA256,
			}
			prog := s.progress
			s.mu.Unlock()
			return prog, nil
		}
	}

	s.mu.Lock()
	if s.progress.State == "downloading" || s.progress.State == "verifying" {
		prog := s.progress
		s.mu.Unlock()
		return prog, ErrDownloadInProgress
	}
	s.progress = Progress{
		State:      "downloading",
		TotalBytes: info.AssetSize,
	}
	prog := s.progress
	s.mu.Unlock()

	go s.runDownload(info)
	return prog, nil
}

func (s *Service) runDownload(info ReleaseInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), defaultDownloadTimeout)
	defer cancel()

	setErr := func(msg string) {
		s.mu.Lock()
		s.progress = Progress{
			State: "error",
			Error: msg,
		}
		s.mu.Unlock()
	}

	expectedSHA := strings.ToLower(strings.TrimSpace(info.SHA256))
	if expectedSHA == "" && info.shaURL != "" {
		sha, err := s.fetchSHA256File(ctx, info.shaURL)
		if err != nil {
			setErr("获取安装包 SHA-256 校验文件失败")
			return
		}
		expectedSHA = sha
	}
	if !isValidSHA256(expectedSHA) {
		setErr("该版本缺少有效的 SHA-256 校验值，已拒绝下载")
		return
	}

	if err := os.MkdirAll(s.cacheDir, 0o700); err != nil {
		setErr("无法创建更新缓存目录")
		return
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.downloadURL, nil)
	if err != nil {
		setErr("构造下载请求失败")
		return
	}
	req.Header.Set("User-Agent", "AIR_TV/"+s.currentVersion)

	resp, err := s.downloadClient.Do(req)
	if err != nil {
		if errors.Is(err, ErrUntrustedURL) {
			setErr("拒绝非 GitHub 官方下载地址")
			return
		}
		setErr("从 GitHub 下载安装包失败，请检查 NAS 网络连接")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		setErr(fmt.Sprintf("GitHub 下载返回异常（HTTP %d）", resp.StatusCode))
		return
	}

	total := resp.ContentLength
	if total <= 0 {
		total = info.AssetSize
	}
	if total > maxFPKBytes {
		setErr("安装包体积超出安全限制")
		return
	}

	tmp, err := os.CreateTemp(s.cacheDir, ".airtv-update-*.tmp")
	if err != nil {
		setErr("创建临时更新文件失败")
		return
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		setErr("设置临时文件权限失败")
		return
	}

	hasher := sha256.New()
	buf := make([]byte, 64*1024)
	var downloaded int64
	lastUpdate := time.Now()

	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > maxFPKBytes {
				setErr("下载体积超出安全限制，已中止")
				return
			}
			if _, wErr := tmp.Write(buf[:n]); wErr != nil {
				setErr("写入磁盘失败，请检查 NAS 临时目录空间")
				return
			}
			_, _ = hasher.Write(buf[:n])

			if time.Since(lastUpdate) >= 150*time.Millisecond {
				lastUpdate = time.Now()
				s.updateProgressBytes(downloaded, total)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			setErr("下载中断，请重试")
			return
		}
	}

	s.mu.Lock()
	s.progress.State = "verifying"
	s.progress.DownloadedBytes = downloaded
	s.progress.TotalBytes = total
	if total > 0 {
		s.progress.Percent = 99
	}
	s.mu.Unlock()

	if err := tmp.Sync(); err != nil {
		setErr("同步更新文件失败")
		return
	}
	if err := tmp.Close(); err != nil {
		setErr("关闭更新文件失败")
		return
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if actualSHA != expectedSHA {
		setErr("安装包 SHA-256 校验不匹配，已自动删除损坏文件")
		return
	}

	// Remove older cached .fpk files so cacheDir stays bounded to a single verified package.
	if entries, err := os.ReadDir(s.cacheDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() && strings.HasSuffix(ent.Name(), ".fpk") && ent.Name() != info.AssetName {
				_ = os.Remove(filepath.Join(s.cacheDir, ent.Name()))
			}
		}
	}

	targetPath := filepath.Join(s.cacheDir, info.AssetName)
	if err := os.Rename(tmpPath, targetPath); err != nil {
		setErr("保存已校验的安装包失败")
		return
	}
	cleanup = false

	s.mu.Lock()
	s.readyPath = targetPath
	s.progress = Progress{
		State:           "ready",
		DownloadedBytes: downloaded,
		TotalBytes:      downloaded,
		Percent:         100,
		ReadyFile:       info.AssetName,
		ReadyVersion:    info.LatestVersion,
		SHA256:          actualSHA,
	}
	s.mu.Unlock()
}

func (s *Service) updateProgressBytes(downloaded, total int64) {
	pct := 0
	if total > 0 {
		pct = int((downloaded * 100) / total)
		if pct > 99 {
			pct = 99
		}
	}
	s.mu.Lock()
	if s.progress.State == "downloading" {
		s.progress.DownloadedBytes = downloaded
		s.progress.TotalBytes = total
		s.progress.Percent = pct
	}
	s.mu.Unlock()
}

// OpenReady opens the currently verified .fpk package for streaming to the user's browser.
func (s *Service) OpenReady() (name string, rc io.ReadCloser, size int64, err error) {
	s.mu.RLock()
	path := s.readyPath
	prog := s.progress
	s.mu.RUnlock()

	if prog.State != "ready" || path == "" || !safeAssetRe.MatchString(prog.ReadyFile) {
		return "", nil, 0, ErrNotReady
	}
	f, err := os.Open(path)
	if err != nil {
		return "", nil, 0, ErrNotReady
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return "", nil, 0, ErrNotReady
	}
	return prog.ReadyFile, f, st.Size(), nil
}

func (s *Service) fetchSHA256File(ctx context.Context, rawURL string) (string, error) {
	if !s.allowAnyHost {
		if err := validateGitHubHTTPSURL(rawURL); err != nil {
			return "", err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "AIR_TV/"+s.currentVersion)

	resp, err := s.apiClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("sha256 fetch HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSHAFileBytes))
	if err != nil {
		return "", err
	}
	m := hex64Re.FindStringSubmatch(string(data))
	if len(m) < 2 {
		return "", errors.New("sha256 digest not found in file")
	}
	return strings.ToLower(m[1]), nil
}

func selectBestRelease(releases []ghRelease, currentVersion string, allowAnyHost bool) (ReleaseInfo, bool) {
	var best ReleaseInfo
	found := false

	for _, rel := range releases {
		if rel.Draft {
			continue
		}
		shaMap := make(map[string]string, len(rel.Assets))
		var selfTarURL, selfSumsURL string
		var selfSize int64
		for _, a := range rel.Assets {
			if strings.HasSuffix(a.Name, ".sha256") {
				shaMap[strings.TrimSuffix(a.Name, ".sha256")] = a.BrowserDownloadURL
			}
			switch a.Name {
			case SelfUpdateAssetName:
				selfTarURL = a.BrowserDownloadURL
				selfSize = a.Size
			case SelfUpdateSumsName:
				selfSumsURL = a.BrowserDownloadURL
			}
		}
		if !allowAnyHost && (selfTarURL != "" || selfSumsURL != "") {
			if validateGitHubHTTPSURL(selfTarURL) != nil || validateGitHubHTTPSURL(selfSumsURL) != nil {
				selfTarURL, selfSumsURL = "", ""
			}
		}

		for _, a := range rel.Assets {
			ver, ok := ParseFPKVersion(a.Name)
			if !ok || !safeAssetRe.MatchString(a.Name) {
				continue
			}
			if !allowAnyHost {
				if err := validateGitHubHTTPSURL(a.BrowserDownloadURL); err != nil {
					continue
				}
			}

			digest := extractDigestSHA256(a.Digest)
			notes := strings.TrimSpace(rel.Body)
			if len(notes) > maxNotesChars {
				notes = notes[:maxNotesChars] + "..."
			}

			cand := ReleaseInfo{
				CurrentVersion: currentVersion,
				LatestVersion:  ver,
				HasUpdate:      CompareVersions(ver, currentVersion) > 0,
				TagName:        rel.TagName,
				ReleaseName:    rel.Name,
				Prerelease:     rel.Prerelease,
				PublishedAt:    rel.PublishedAt,
				ReleaseURL:     rel.HTMLURL,
				AssetName:      a.Name,
				AssetSize:      a.Size,
				SHA256:         digest,
				Notes:          notes,
				SelfUpdate:     selfTarURL != "" && selfSumsURL != "",
				SelfAssetSize:  selfSize,
				downloadURL:    a.BrowserDownloadURL,
				shaURL:         shaMap[a.Name],
				selfTarURL:     selfTarURL,
				selfSumsURL:    selfSumsURL,
			}
			if cand.ReleaseName == "" {
				cand.ReleaseName = rel.TagName
			}

			if !found {
				best = cand
				found = true
				continue
			}
			cmp := CompareVersions(cand.LatestVersion, best.LatestVersion)
			if cmp > 0 || (cmp == 0 && best.Prerelease && !cand.Prerelease) {
				best = cand
			}
		}
	}

	return best, found
}

// ParseFPKVersion extracts the MAJOR.MINOR.PATCH version from an AIR_TV x86_64 .fpk filename.
func ParseFPKVersion(assetName string) (string, bool) {
	m := fpkVersionRe.FindStringSubmatch(strings.TrimSpace(assetName))
	if len(m) < 2 {
		return "", false
	}
	return m[1], true
}

// CompareVersions compares two MAJOR.MINOR.PATCH version strings numerically.
// Returns >0 if a > b, <0 if a < b, 0 if equal. Non-semver versions (such as "dev")
// sort lower than any valid numeric semver.
func CompareVersions(a, b string) int {
	va, okA := parseSemverTuple(a)
	vb, okB := parseSemverTuple(b)
	switch {
	case okA && !okB:
		return 1
	case !okA && okB:
		return -1
	case !okA && !okB:
		return 0
	}
	for i := 0; i < 3; i++ {
		if va[i] > vb[i] {
			return 1
		}
		if va[i] < vb[i] {
			return -1
		}
	}
	return 0
}

func parseSemverTuple(raw string) ([3]int, bool) {
	m := semverRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 4 {
		return [3]int{}, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	pat, err3 := strconv.Atoi(m[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return [3]int{}, false
	}
	return [3]int{maj, min, pat}, true
}

func extractDigestSHA256(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.ToLower(s), "sha256:")
	if isValidSHA256(s) {
		return s
	}
	return ""
}

func isValidSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func verifyFileSHA256(path, expected string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == strings.ToLower(expected), nil
}

func validateGitHubHTTPSURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("%w: parse error", ErrUntrustedURL)
	}
	if u.Scheme != "https" || u.User != nil {
		return fmt.Errorf("%w: https required", ErrUntrustedURL)
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "api.github.com",
		"github.com",
		"objects.githubusercontent.com",
		"release-assets.githubusercontent.com":
		return nil
	default:
		return fmt.Errorf("%w: host %q not allowed", ErrUntrustedURL, host)
	}
}
