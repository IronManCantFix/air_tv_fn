package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/config"
)

const (
	providerHomeAssistant = "home_assistant"
	defaultHATimeout      = 8 * time.Second
	minNumberValue        = 1
	maxNumberValue        = 20
	maxDrainBytes         = 4096
)

var (
	errCrossHostRedirect = errors.New("cross-host redirect rejected")
	tokenSaveMu          sync.Mutex
)

// HAConfig configures a Home Assistant REST IR remote controller.
type HAConfig struct {
	Enabled       bool
	BaseURL       string
	Actions       map[string]config.RemoteActionConfig
	TokenPath     string
	Client        *http.Client
	Timeout       time.Duration
	AllowLoopback bool
}

// HAController dispatches whitelisted IR remote commands through Home Assistant's REST API.
// It never stores the Bearer token in struct fields so formatting cannot leak credentials.
type HAController struct {
	enabled   bool
	baseURL   string
	baseHost  string
	tokenPath string
	actions   map[Action]config.RemoteActionConfig
	client    *http.Client

	inFlight atomic.Bool

	mu   sync.RWMutex
	last *LastCommand
}

var _ Controller = (*HAController)(nil)

// NewHAController validates cfg and constructs a Home Assistant remote controller.
// An empty BaseURL or missing token file is permitted so the service can start in an
// unconfigured state; Send and Test return ErrRemoteNotConfigured until configured.
func NewHAController(cfg HAConfig) (*HAController, error) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultHATimeout
	}

	var baseURL, baseHost string
	if cfg.BaseURL != "" {
		u, err := parseAndValidateBaseURL(cfg.BaseURL, cfg.AllowLoopback)
		if err != nil {
			return nil, fmt.Errorf("invalid home assistant base url: %w", err)
		}
		baseURL = strings.TrimRight(u.String(), "/")
		baseHost = u.Host
	}

	srcActions := cfg.Actions
	if srcActions == nil {
		srcActions = config.DefaultRemoteActions()
	}

	actions := make(map[Action]config.RemoteActionConfig, len(srcActions))
	for rawKey, act := range srcActions {
		if strings.TrimSpace(rawKey) == "" {
			return nil, errors.New("invalid remote action: empty key")
		}
		if err := validateActionConfig(rawKey, act); err != nil {
			return nil, err
		}
		cloned := act
		if act.Value != nil {
			v := *act.Value
			cloned.Value = &v
		}
		actions[Action(rawKey)] = cloned
	}

	client := buildHTTPClient(cfg.Client, timeout, cfg.Timeout > 0, baseHost)

	return &HAController{
		enabled:   cfg.Enabled,
		baseURL:   baseURL,
		baseHost:  baseHost,
		tokenPath: cfg.TokenPath,
		actions:   actions,
		client:    client,
	}, nil
}

// String returns a safe summary without leaking credentials or entity mappings.
func (c *HAController) String() string {
	return fmt.Sprintf("HAController{provider:%s, enabled:%t, configured:%t}",
		providerHomeAssistant, c.enabled, c.Configured())
}

// Provider returns the controller provider identifier.
func (c *HAController) Provider() string {
	return providerHomeAssistant
}

// Configured reports whether the remote is enabled with a base URL and non-empty token file.
func (c *HAController) Configured() bool {
	if !c.enabled || c.baseURL == "" {
		return false
	}
	_, ok := c.readToken()
	return ok
}

// Capabilities returns the deterministic list of configured Action IDs.
func (c *HAController) Capabilities() []Action {
	out := make([]Action, 0, len(c.actions))
	seen := make(map[Action]struct{}, len(c.actions))
	for _, spec := range coreActionSpecs {
		if _, ok := c.actions[spec.Action]; ok {
			out = append(out, spec.Action)
			seen[spec.Action] = struct{}{}
		}
	}
	if len(seen) < len(c.actions) {
		extras := make([]string, 0, len(c.actions)-len(seen))
		for act := range c.actions {
			if _, ok := seen[act]; !ok {
				extras = append(extras, string(act))
			}
		}
		sort.Strings(extras)
		for _, k := range extras {
			out = append(out, Action(k))
		}
	}
	return out
}

// ActionInfos returns the ordered 15 core actions with Chinese labels and UI groups.
// It never exposes backend entity IDs or raw option strings.
func (c *HAController) ActionInfos() []ActionInfo {
	infos := make([]ActionInfo, len(coreActionSpecs))
	for i, spec := range coreActionSpecs {
		_, ok := c.actions[spec.Action]
		infos[i] = ActionInfo{
			Action:  spec.Action,
			Label:   spec.Label,
			Group:   spec.Group,
			Enabled: ok,
		}
	}
	return infos
}

// LastCommand returns a copy of the most recently dispatched command, or nil if none yet.
func (c *HAController) LastCommand() *LastCommand {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.last == nil {
		return nil
	}
	cp := *c.last
	return &cp
}

// Send dispatches a single whitelisted remote command to Home Assistant without retries.
// Only one command may be in flight at a time; concurrent calls fail immediately with ErrRemoteBusy.
func (c *HAController) Send(ctx context.Context, cmd Command) error {
	token, ok := c.configuredToken()
	if !ok {
		return ErrRemoteNotConfigured
	}

	act, exists := c.actions[cmd.Action]
	if !exists {
		return ErrInvalidAction
	}

	endpoint, payload, err := buildServiceRequest(c.baseURL, act, cmd.Value)
	if err != nil {
		return err
	}

	// Single in-flight guard: IR commands are non-idempotent, so never queue duplicates.
	if !c.inFlight.CompareAndSwap(false, true) {
		return ErrRemoteBusy
	}
	defer c.inFlight.Store(false)

	sendErr := c.doServicePost(ctx, endpoint, token, payload)
	c.recordLast(cmd.Action, sendErr == nil)
	return sendErr
}

// Test verifies Home Assistant reachability and Bearer token validity via GET /api/.
// It never transmits any infrared command.
func (c *HAController) Test(ctx context.Context) error {
	token, ok := c.configuredToken()
	if !ok {
		return ErrRemoteNotConfigured
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/", nil)
	if err != nil {
		return fmt.Errorf("%w: build request", ErrHAError)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.client.Do(req)
	if err != nil {
		return mapTransportError(ctx, err)
	}
	drainAndClose(resp.Body)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: status %d", ErrHAUnauthorized, resp.StatusCode)
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return fmt.Errorf("%w: status %d", ErrHATimeout, resp.StatusCode)
	default:
		return fmt.Errorf("%w: status %d", ErrHAError, resp.StatusCode)
	}
}

// SaveToken atomically persists a Home Assistant Bearer token to path with mode 0600.
// Whitespace is trimmed and empty or multi-line tokens are rejected.
func SaveToken(path, token string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("token path is required")
	}
	trimmed := strings.TrimSpace(token)
	if trimmed == "" {
		return errors.New("token must not be empty")
	}
	if strings.ContainsAny(trimmed, "\r\n") {
		return errors.New("token must not contain newlines")
	}

	tokenSaveMu.Lock()
	defer tokenSaveMu.Unlock()

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".ha-token-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp token file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp token file: %w", err)
	}
	if _, err := tmp.WriteString(trimmed + "\n"); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp token file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp token file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp token file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename temp token file: %w", err)
	}
	cleanup = false
	return nil
}

func (c *HAController) configuredToken() (string, bool) {
	if !c.enabled || c.baseURL == "" {
		return "", false
	}
	return c.readToken()
}

func (c *HAController) readToken() (string, bool) {
	if strings.TrimSpace(c.tokenPath) == "" {
		return "", false
	}
	data, err := os.ReadFile(c.tokenPath)
	if err != nil {
		return "", false
	}
	tok := strings.TrimSpace(string(data))
	if tok == "" || strings.ContainsAny(tok, "\r\n") {
		return "", false
	}
	return tok, true
}

func (c *HAController) recordLast(action Action, ok bool) {
	c.mu.Lock()
	c.last = &LastCommand{
		Action: action,
		At:     time.Now().UTC(),
		OK:     ok,
	}
	c.mu.Unlock()
}

func (c *HAController) doServicePost(ctx context.Context, endpoint, token string, payload []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("%w: build request", ErrHAError)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return mapTransportError(ctx, err)
	}
	drainAndClose(resp.Body)

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	switch resp.StatusCode {
	case http.StatusBadRequest:
		return fmt.Errorf("%w: status %d", ErrHABadRequest, resp.StatusCode)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: status %d", ErrHAUnauthorized, resp.StatusCode)
	case http.StatusNotFound:
		return fmt.Errorf("%w: status %d", ErrHAEntityNotFound, resp.StatusCode)
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return fmt.Errorf("%w: status %d", ErrHATimeout, resp.StatusCode)
	default:
		return fmt.Errorf("%w: status %d", ErrHAError, resp.StatusCode)
	}
}

func buildServiceRequest(baseURL string, act config.RemoteActionConfig, cmdValue int) (string, []byte, error) {
	switch {
	case act.Domain == "select" && act.Service == "select_option":
		if strings.TrimSpace(act.Option) == "" {
			return "", nil, ErrInvalidAction
		}
		body, err := json.Marshal(struct {
			EntityID string `json:"entity_id"`
			Option   string `json:"option"`
		}{
			EntityID: act.EntityID,
			Option:   act.Option,
		})
		if err != nil {
			return "", nil, fmt.Errorf("%w: marshal payload", ErrHAError)
		}
		return baseURL + "/api/services/select/select_option", body, nil

	case act.Domain == "button" && act.Service == "press":
		body, err := json.Marshal(struct {
			EntityID string `json:"entity_id"`
		}{
			EntityID: act.EntityID,
		})
		if err != nil {
			return "", nil, fmt.Errorf("%w: marshal payload", ErrHAError)
		}
		return baseURL + "/api/services/button/press", body, nil

	case act.Domain == "number" && act.Service == "set_value":
		val := cmdValue
		if val == 0 && act.Value != nil {
			val = *act.Value
		}
		if val < minNumberValue || val > maxNumberValue {
			return "", nil, ErrInvalidAction
		}
		body, err := json.Marshal(struct {
			EntityID string `json:"entity_id"`
			Value    int    `json:"value"`
		}{
			EntityID: act.EntityID,
			Value:    val,
		})
		if err != nil {
			return "", nil, fmt.Errorf("%w: marshal payload", ErrHAError)
		}
		return baseURL + "/api/services/number/set_value", body, nil

	default:
		return "", nil, ErrInvalidAction
	}
}

// mapTransportError intentionally omits raw transport/URL error text so callers never
// accidentally surface tokens, redirect targets, or internal endpoint details.
func mapTransportError(ctx context.Context, err error) error {
	if errors.Is(err, errCrossHostRedirect) {
		return fmt.Errorf("%w: cross-host redirect rejected", ErrHAError)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: request timed out", ErrHATimeout)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("%w: request timed out", ErrHATimeout)
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("%w: request canceled", ErrHAError)
	}
	return fmt.Errorf("%w: connection failed", ErrHAUnreachable)
}

func drainAndClose(body io.ReadCloser) {
	if body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxDrainBytes))
	_ = body.Close()
}

func buildHTTPClient(custom *http.Client, timeout time.Duration, explicitTimeout bool, baseHost string) *http.Client {
	var client http.Client
	if custom != nil {
		client = *custom
		if explicitTimeout || client.Timeout <= 0 {
			client.Timeout = timeout
		}
	} else {
		var tr http.RoundTripper
		if dt, ok := http.DefaultTransport.(*http.Transport); ok {
			tr = dt.Clone()
		} else {
			tr = &http.Transport{}
		}
		client = http.Client{
			Transport: tr,
			Timeout:   timeout,
		}
	}

	prevCheck := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if baseHost != "" && !strings.EqualFold(req.URL.Host, baseHost) {
			return errCrossHostRedirect
		}
		if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
			return errCrossHostRedirect
		}
		if len(via) > 0 && via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return errCrossHostRedirect
		}
		if prevCheck != nil {
			return prevCheck(req, via)
		}
		return nil
	}
	return &client
}

func parseAndValidateBaseURL(raw string, _ bool) (*url.URL, error) {
	if strings.TrimSpace(raw) != raw {
		return nil, errors.New("must not contain leading or trailing whitespace")
	}
	normalized := config.NormalizeHAURL(raw)
	u, err := url.Parse(normalized)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("userinfo is not allowed")
	}
	if u.Opaque != "" {
		return nil, errors.New("opaque URL is not allowed")
	}
	if u.Host == "" {
		return nil, errors.New("host is required")
	}
	if u.Path != "" && u.Path != "/" {
		return nil, fmt.Errorf("path %q is not allowed", u.Path)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("query and fragment are not allowed")
	}
	if portStr := u.Port(); portStr != "" {
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("invalid port %q", portStr)
		}
	}

	host := u.Hostname()
	if host == "" {
		return nil, errors.New("host is required")
	}
	// Permit same-host loopback (127.0.0.1 / ::1 / localhost) and private/link-local LAN IPs.
	if strings.EqualFold(host, "localhost") {
		return u, nil
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return nil, fmt.Errorf("host must be a valid local or LAN IP address: %w", err)
	}
	if addr.Zone() != "" || addr.Is4In6() || addr.IsUnspecified() || addr.IsMulticast() {
		return nil, errors.New("host must be a unicast IP address")
	}
	if addr.IsLoopback() {
		return u, nil
	}
	if !addr.IsPrivate() && !addr.IsLinkLocalUnicast() {
		return nil, errors.New("host must be a local or private LAN address")
	}
	return u, nil
}

func validateActionConfig(id string, act config.RemoteActionConfig) error {
	switch {
	case act.Domain == "select" && act.Service == "select_option":
		if err := validateEntityID("select", act.EntityID); err != nil {
			return fmt.Errorf("invalid action %q: %w", id, err)
		}
		if strings.TrimSpace(act.Option) == "" {
			return fmt.Errorf("invalid action %q: option is required for select.select_option", id)
		}
		if act.Value != nil {
			return fmt.Errorf("invalid action %q: value is not allowed for select.select_option", id)
		}
	case act.Domain == "button" && act.Service == "press":
		if err := validateEntityID("button", act.EntityID); err != nil {
			return fmt.Errorf("invalid action %q: %w", id, err)
		}
		if act.Value != nil {
			return fmt.Errorf("invalid action %q: value is not allowed for button.press", id)
		}
	case act.Domain == "number" && act.Service == "set_value":
		if err := validateEntityID("number", act.EntityID); err != nil {
			return fmt.Errorf("invalid action %q: %w", id, err)
		}
		if act.Value != nil && (*act.Value < minNumberValue || *act.Value > maxNumberValue) {
			return fmt.Errorf("invalid action %q: value %d must be in 1..20", id, *act.Value)
		}
	default:
		return fmt.Errorf("invalid action %q: unsupported service %s.%s", id, act.Domain, act.Service)
	}
	return nil
}

func validateEntityID(domain, entityID string) error {
	prefix := domain + "."
	if !strings.HasPrefix(entityID, prefix) || len(entityID) == len(prefix) {
		return fmt.Errorf("entity_id %q must start with %q", entityID, prefix)
	}
	if strings.ContainsAny(entityID, " \t\r\n/?#\\") {
		return fmt.Errorf("entity_id %q contains illegal characters", entityID)
	}
	return nil
}
