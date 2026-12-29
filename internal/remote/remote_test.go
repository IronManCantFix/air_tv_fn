package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/IronManCantFix/air_tv_fn/internal/config"
)

const testSecretToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.super-secret-ha-token-98765"

func writeTestToken(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ha-token")
	if err := SaveToken(path, token); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}
	return path
}

func newTestController(t *testing.T, baseURL, tokenPath string, actions map[string]config.RemoteActionConfig, timeout time.Duration) *HAController {
	t.Helper()
	ctrl, err := NewHAController(HAConfig{
		Enabled:       true,
		BaseURL:       baseURL,
		Actions:       actions,
		TokenPath:     tokenPath,
		Timeout:       timeout,
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("NewHAController failed: %v", err)
	}
	return ctrl
}

func TestHASendSelectOption(t *testing.T) {
	type capturedReq struct {
		Method string
		Path   string
		Auth   string
		CType  string
		Body   map[string]any
	}

	var (
		mu   sync.Mutex
		reqs []capturedReq
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("unmarshal body %q: %v", string(raw), err)
		}
		mu.Lock()
		reqs = append(reqs, capturedReq{
			Method: r.Method,
			Path:   r.URL.Path,
			Auth:   r.Header.Get("Authorization"),
			CType:  r.Header.Get("Content-Type"),
			Body:   body,
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	tokenPath := writeTestToken(t, testSecretToken)
	ctrl := newTestController(t, srv.URL, tokenPath, config.DefaultRemoteActions(), 0)

	cases := []struct {
		action Action
		option string
	}{
		{ActionLeft, "NAVIGATE_LEFT"},
		{ActionHome, "HOMEPAGE"},
		{ActionUp, "上"},
	}

	for _, tc := range cases {
		if err := ctrl.Send(context.Background(), Command{Action: tc.action}); err != nil {
			t.Fatalf("Send(%s) unexpected error: %v", tc.action, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != len(cases) {
		t.Fatalf("expected %d requests, got %d", len(cases), len(reqs))
	}
	for i, tc := range cases {
		got := reqs[i]
		if got.Method != http.MethodPost {
			t.Errorf("[%d] method = %q, want POST", i, got.Method)
		}
		if got.Path != "/api/services/select/select_option" {
			t.Errorf("[%d] path = %q, want /api/services/select/select_option", i, got.Path)
		}
		if got.Auth != "Bearer "+testSecretToken {
			t.Errorf("[%d] Authorization header mismatch", i)
		}
		if !strings.HasPrefix(got.CType, "application/json") {
			t.Errorf("[%d] Content-Type = %q, want application/json", i, got.CType)
		}
		if len(got.Body) != 2 {
			t.Errorf("[%d] body keys = %v, want exact 2 keys", i, got.Body)
		}
		if got.Body["entity_id"] != config.DefaultTVSelectEntity {
			t.Errorf("[%d] entity_id = %v, want %s", i, got.Body["entity_id"], config.DefaultTVSelectEntity)
		}
		if got.Body["option"] != tc.option {
			t.Errorf("[%d] option = %v, want %q", i, got.Body["option"], tc.option)
		}
	}

	last := ctrl.LastCommand()
	if last == nil || last.Action != ActionUp || !last.OK || last.At.IsZero() {
		t.Fatalf("unexpected LastCommand: %+v", last)
	}
}

func TestHASendButtonPress(t *testing.T) {
	const entityID = "button.miir_cn_ir_1936366888175165441_ir01_power"

	var (
		gotPath string
		gotBody map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tokenPath := writeTestToken(t, testSecretToken)
	actions := map[string]config.RemoteActionConfig{
		string(ActionPower): {
			Domain:   "button",
			Service:  "press",
			EntityID: entityID,
		},
	}
	ctrl := newTestController(t, srv.URL, tokenPath, actions, 0)

	if err := ctrl.Send(context.Background(), Command{Action: ActionPower}); err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if gotPath != "/api/services/button/press" {
		t.Fatalf("path = %q, want /api/services/button/press", gotPath)
	}
	if len(gotBody) != 1 || gotBody["entity_id"] != entityID {
		t.Fatalf("unexpected body: %v", gotBody)
	}
}

func TestHASendNumberSetValue(t *testing.T) {
	const entityID = "number.miir_cn_ir_1936366888175165441_ir01_volume"

	var (
		calls   atomic.Int32
		mu      sync.Mutex
		gotPath string
		gotVals []float64
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		mu.Lock()
		gotPath = r.URL.Path
		if len(body) != 2 || body["entity_id"] != entityID {
			t.Errorf("unexpected body: %v", body)
		}
		if v, ok := body["value"].(float64); ok {
			gotVals = append(gotVals, v)
		} else {
			t.Errorf("missing numeric value in body: %v", body)
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	defaultVal := 3
	tokenPath := writeTestToken(t, testSecretToken)
	actions := map[string]config.RemoteActionConfig{
		"volume_step_default": {
			Domain:   "number",
			Service:  "set_value",
			EntityID: entityID,
			Value:    &defaultVal,
		},
		"volume_step_explicit": {
			Domain:   "number",
			Service:  "set_value",
			EntityID: entityID,
		},
	}
	ctrl := newTestController(t, srv.URL, tokenPath, actions, 0)

	// Valid: explicit 1, explicit 20, and config default 3 when Value==0.
	if err := ctrl.Send(context.Background(), Command{Action: "volume_step_explicit", Value: 1}); err != nil {
		t.Fatalf("Send(1) failed: %v", err)
	}
	if err := ctrl.Send(context.Background(), Command{Action: "volume_step_explicit", Value: 20}); err != nil {
		t.Fatalf("Send(20) failed: %v", err)
	}
	if err := ctrl.Send(context.Background(), Command{Action: "volume_step_default"}); err != nil {
		t.Fatalf("Send(default) failed: %v", err)
	}

	// Out-of-range values must be rejected without sending any HTTP request.
	beforeRejected := calls.Load()
	for _, cmd := range []Command{
		{Action: "volume_step_explicit", Value: 0},
		{Action: "volume_step_explicit", Value: -1},
		{Action: "volume_step_explicit", Value: 21},
		{Action: "volume_step_default", Value: -5},
		{Action: "volume_step_default", Value: 25},
	} {
		err := ctrl.Send(context.Background(), cmd)
		if !errors.Is(err, ErrInvalidAction) {
			t.Fatalf("Send(%+v) error = %v, want ErrInvalidAction", cmd, err)
		}
	}
	if calls.Load() != beforeRejected {
		t.Fatalf("expected no HTTP calls for out-of-range values, got %d extra", calls.Load()-beforeRejected)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/api/services/number/set_value" {
		t.Fatalf("path = %q, want /api/services/number/set_value", gotPath)
	}
	wantVals := []float64{1, 20, 3}
	if len(gotVals) != len(wantVals) {
		t.Fatalf("values = %v, want %v", gotVals, wantVals)
	}
	for i := range wantVals {
		if gotVals[i] != wantVals[i] {
			t.Fatalf("values[%d] = %v, want %v", i, gotVals[i], wantVals[i])
		}
	}
}

func TestHAInvalidActionNoRequest(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tokenPath := writeTestToken(t, testSecretToken)
	ctrl := newTestController(t, srv.URL, tokenPath, config.DefaultRemoteActions(), 0)

	for _, bad := range []Action{"", "reboot_tv", "select.select_option", "../power"} {
		err := ctrl.Send(context.Background(), Command{Action: bad})
		if !errors.Is(err, ErrInvalidAction) {
			t.Fatalf("Send(%q) = %v, want ErrInvalidAction", bad, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 HA requests for invalid actions, got %d", calls.Load())
	}
}

func TestHA400MapsBadRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"Option not found"}`))
	}))
	defer srv.Close()

	ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 0)
	err := ctrl.Send(context.Background(), Command{Action: ActionLeft})
	if !errors.Is(err, ErrHABadRequest) {
		t.Fatalf("got %v, want ErrHABadRequest", err)
	}
	_, code, _ := ErrorCode(err)
	if code != "ha_bad_request" {
		t.Fatalf("code = %q, want ha_bad_request", code)
	}
}

func TestHA401MapsUnauthorized(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
		}))
		ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 0)
		err := ctrl.Send(context.Background(), Command{Action: ActionPower})
		srv.Close()
		if !errors.Is(err, ErrHAUnauthorized) {
			t.Fatalf("status %d: got %v, want ErrHAUnauthorized", status, err)
		}
		_, code, _ := ErrorCode(err)
		if code != "ha_unauthorized" {
			t.Fatalf("status %d: code = %q, want ha_unauthorized", status, code)
		}
	}
}

func TestHA404MapsEntityNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 0)
	err := ctrl.Send(context.Background(), Command{Action: ActionPower})
	if !errors.Is(err, ErrHAEntityNotFound) {
		t.Fatalf("got %v, want ErrHAEntityNotFound", err)
	}
	_, code, _ := ErrorCode(err)
	if code != "ha_entity_not_found" {
		t.Fatalf("code = %q, want ha_entity_not_found", code)
	}
}

func TestHATimeout(t *testing.T) {
	unblock := make(chan struct{})
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(unblock)
		srv.Close()
	}()

	ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 100*time.Millisecond)
	err := ctrl.Send(context.Background(), Command{Action: ActionPower})
	if !errors.Is(err, ErrHATimeout) {
		t.Fatalf("got %v, want ErrHATimeout", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected exactly 1 attempt on timeout, got %d", calls.Load())
	}
}

func TestHASingleAttempt(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(status)
		}))
		ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 0)
		err := ctrl.Send(context.Background(), Command{Action: ActionOK})
		srv.Close()
		if err == nil {
			t.Fatalf("status %d: expected error", status)
		}
		if calls.Load() != 1 {
			t.Fatalf("status %d: expected 1 attempt (zero retries), got %d", status, calls.Load())
		}
	}
}

func TestHABadRedirectRejected(t *testing.T) {
	var evilHits atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer evil.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()

	ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 0)
	if err := ctrl.Send(context.Background(), Command{Action: ActionPower}); err == nil {
		t.Fatal("expected error on cross-host redirect during Send")
	}
	if err := ctrl.Test(context.Background()); err == nil {
		t.Fatal("expected error on cross-host redirect during Test")
	}
	if evilHits.Load() != 0 {
		t.Fatalf("cross-host redirect target must never be contacted, got %d hits", evilHits.Load())
	}
}

func TestHANoTokenInErrors(t *testing.T) {
	tokenPath := writeTestToken(t, testSecretToken)

	// Case 1: HTTP error response echoing token back in body.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("rejected token: " + testSecretToken))
	}))
	defer srv.Close()

	ctrl := newTestController(t, srv.URL, tokenPath, config.DefaultRemoteActions(), 0)

	// Check struct formatting does not contain the token.
	for _, formatted := range []string{
		fmt.Sprintf("%v", ctrl),
		fmt.Sprintf("%+v", ctrl),
		fmt.Sprintf("%#v", ctrl),
	} {
		if strings.Contains(formatted, testSecretToken) {
			t.Fatalf("formatted controller leaked token: %s", formatted)
		}
	}

	checkErr := func(label string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error", label)
		}
		if strings.Contains(err.Error(), testSecretToken) {
			t.Fatalf("%s: error string leaked token: %q", label, err.Error())
		}
		_, _, msg := ErrorCode(err)
		if strings.Contains(msg, testSecretToken) {
			t.Fatalf("%s: ErrorCode message leaked token: %q", label, msg)
		}
		if strings.Contains(msg, config.DefaultTVSelectEntity) {
			t.Fatalf("%s: ErrorCode message leaked entity_id: %q", label, msg)
		}
	}

	checkErr("Send 401", ctrl.Send(context.Background(), Command{Action: ActionPower}))
	checkErr("Test 401", ctrl.Test(context.Background()))

	// Case 2: Unreachable closed port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	unreachCtrl := newTestController(t, "http://"+closedAddr, tokenPath, config.DefaultRemoteActions(), time.Second)
	errSend := unreachCtrl.Send(context.Background(), Command{Action: ActionPower})
	if !errors.Is(errSend, ErrHAUnreachable) {
		t.Fatalf("expected ErrHAUnreachable, got %v", errSend)
	}
	checkErr("Send unreachable", errSend)
	errTest := unreachCtrl.Test(context.Background())
	if !errors.Is(errTest, ErrHAUnreachable) {
		t.Fatalf("expected ErrHAUnreachable from Test, got %v", errTest)
	}
	checkErr("Test unreachable", errTest)
}

func TestRemoteBusy(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 2*time.Second)

	firstDone := make(chan error, 1)
	go func() {
		firstDone <- ctrl.Send(context.Background(), Command{Action: ActionPower})
	}()

	<-started

	// Second concurrent command must fail immediately with ErrRemoteBusy.
	start := time.Now()
	err2 := ctrl.Send(context.Background(), Command{Action: ActionMute})
	if !errors.Is(err2, ErrRemoteBusy) {
		t.Fatalf("second concurrent Send = %v, want ErrRemoteBusy", err2)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("second Send blocked for %v instead of failing immediately", elapsed)
	}

	close(release)
	if err1 := <-firstDone; err1 != nil {
		t.Fatalf("first Send failed: %v", err1)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 HA request total, got %d", calls.Load())
	}
}

func TestCapabilityFifteen(t *testing.T) {
	ctrl := newTestController(t, "", "", nil, 0)

	caps := ctrl.Capabilities()
	want := []Action{
		ActionPower, ActionInputSwitch, ActionMute,
		ActionUp, ActionDown, ActionLeft, ActionRight, ActionOK,
		ActionBack, ActionHome, ActionMenu,
		ActionVolumeUp, ActionVolumeDown,
		ActionChannelUp, ActionChannelDown,
	}
	if len(caps) != 15 {
		t.Fatalf("len(Capabilities) = %d, want 15", len(caps))
	}
	for i := range want {
		if caps[i] != want[i] {
			t.Fatalf("Capabilities[%d] = %q, want %q", i, caps[i], want[i])
		}
	}

	infos := ctrl.ActionInfos()
	if len(infos) != 15 {
		t.Fatalf("len(ActionInfos) = %d, want 15", len(infos))
	}
	validGroups := map[string]bool{
		"top": true, "dpad": true, "nav": true, "volume": true, "channel": true,
	}
	for i, info := range infos {
		if info.Action != want[i] {
			t.Fatalf("ActionInfos[%d].Action = %q, want %q", i, info.Action, want[i])
		}
		if info.Label == "" {
			t.Fatalf("ActionInfos[%d] has empty label", i)
		}
		if !validGroups[info.Group] {
			t.Fatalf("ActionInfos[%d] has invalid group %q", i, info.Group)
		}
		if !info.Enabled {
			t.Fatalf("ActionInfos[%d] should be enabled", i)
		}
	}

	// Ensure serialized ActionInfos never leaks entity_id or raw HA options.
	encoded, err := json.Marshal(infos)
	if err != nil {
		t.Fatalf("marshal ActionInfos: %v", err)
	}
	s := string(encoded)
	for _, forbidden := range []string{config.DefaultTVSelectEntity, "NAVIGATE_LEFT", "HOMEPAGE", "select_option"} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("ActionInfos JSON leaked %q: %s", forbidden, s)
		}
	}
}

func TestHATestConnection(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		var gotMethod, gotPath, gotAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"message":"API running."}`))
		}))
		defer srv.Close()

		ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 0)
		if err := ctrl.Test(context.Background()); err != nil {
			t.Fatalf("Test failed: %v", err)
		}
		if gotMethod != http.MethodGet || gotPath != "/api/" {
			t.Fatalf("got %s %s, want GET /api/", gotMethod, gotPath)
		}
		if gotAuth != "Bearer "+testSecretToken {
			t.Fatalf("Authorization header mismatch")
		}
	})

	t.Run("unauthorized", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()

		ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 0)
		if err := ctrl.Test(context.Background()); !errors.Is(err, ErrHAUnauthorized) {
			t.Fatalf("got %v, want ErrHAUnauthorized", err)
		}
	})

	t.Run("non-2xx maps ErrHAError", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 0)
		if err := ctrl.Test(context.Background()); !errors.Is(err, ErrHAError) {
			t.Fatalf("got %v, want ErrHAError", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		unblock := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-unblock:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(unblock)
			srv.Close()
		}()

		ctrl := newTestController(t, srv.URL, writeTestToken(t, testSecretToken), config.DefaultRemoteActions(), 80*time.Millisecond)
		if err := ctrl.Test(context.Background()); !errors.Is(err, ErrHATimeout) {
			t.Fatalf("got %v, want ErrHATimeout", err)
		}
	})
}

func TestNotConfigured(t *testing.T) {
	validToken := writeTestToken(t, testSecretToken)
	emptyToken := filepath.Join(t.TempDir(), "empty-token")
	if err := os.WriteFile(emptyToken, []byte("   \n\t "), 0o600); err != nil {
		t.Fatal(err)
	}
	missingToken := filepath.Join(t.TempDir(), "does-not-exist")

	cases := []struct {
		name string
		cfg  HAConfig
	}{
		{
			name: "disabled",
			cfg: HAConfig{
				Enabled:       false,
				BaseURL:       "http://192.168.5.100:8123",
				TokenPath:     validToken,
				Actions:       config.DefaultRemoteActions(),
				AllowLoopback: true,
			},
		},
		{
			name: "empty base url",
			cfg: HAConfig{
				Enabled:   true,
				BaseURL:   "",
				TokenPath: validToken,
				Actions:   config.DefaultRemoteActions(),
			},
		},
		{
			name: "missing token file",
			cfg: HAConfig{
				Enabled:   true,
				BaseURL:   "http://192.168.5.100:8123",
				TokenPath: missingToken,
				Actions:   config.DefaultRemoteActions(),
			},
		},
		{
			name: "empty token file",
			cfg: HAConfig{
				Enabled:   true,
				BaseURL:   "http://192.168.5.100:8123",
				TokenPath: emptyToken,
				Actions:   config.DefaultRemoteActions(),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctrl, err := NewHAController(tc.cfg)
			if err != nil {
				t.Fatalf("NewHAController: %v", err)
			}
			if ctrl.Provider() != "home_assistant" {
				t.Fatalf("Provider() = %q, want home_assistant", ctrl.Provider())
			}
			if ctrl.Configured() {
				t.Fatal("Configured() = true, want false")
			}
			if err := ctrl.Send(context.Background(), Command{Action: ActionPower}); !errors.Is(err, ErrRemoteNotConfigured) {
				t.Fatalf("Send = %v, want ErrRemoteNotConfigured", err)
			}
			if err := ctrl.Test(context.Background()); !errors.Is(err, ErrRemoteNotConfigured) {
				t.Fatalf("Test = %v, want ErrRemoteNotConfigured", err)
			}
		})
	}
}

func TestSaveTokenAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ha-token")

	if err := SaveToken(path, "   "); err == nil {
		t.Fatal("expected error for blank token")
	}
	if err := SaveToken(path, "line1\nline2"); err == nil {
		t.Fatal("expected error for multiline token")
	}
	if err := SaveToken("", "abc"); err == nil {
		t.Fatal("expected error for empty path")
	}

	if err := SaveToken(path, "  "+testSecretToken+" \n"); err != nil {
		t.Fatalf("SaveToken failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("token perm = %o, want 0600", info.Mode().Perm())
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	if strings.TrimSpace(string(raw)) != testSecretToken {
		t.Fatalf("saved token mismatch")
	}

	// Ensure no leftover temp files.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 file in dir, got %d", len(entries))
	}
}

func TestErrorCodeMappings(t *testing.T) {
	cases := []struct {
		err      error
		wantCode string
	}{
		{ErrRemoteNotConfigured, "remote_not_configured"},
		{ErrInvalidAction, "remote_invalid_action"},
		{ErrRemoteBusy, "remote_busy"},
		{ErrHAUnreachable, "ha_unreachable"},
		{ErrHATimeout, "ha_timeout"},
		{ErrHAUnauthorized, "ha_unauthorized"},
		{ErrHAEntityNotFound, "ha_entity_not_found"},
		{ErrHABadRequest, "ha_bad_request"},
		{ErrHAError, "ha_error"},
	}
	for _, tc := range cases {
		status, code, msg := ErrorCode(fmt.Errorf("wrapped: %w", tc.err))
		if status < 400 || status >= 600 {
			t.Errorf("%v: unexpected status %d", tc.err, status)
		}
		if code != tc.wantCode {
			t.Errorf("%v: code = %q, want %q", tc.err, code, tc.wantCode)
		}
		if msg == "" {
			t.Errorf("%v: empty message", tc.err)
		}
	}
}

func TestHAConfigValidationRejectsUnsafeURLAndService(t *testing.T) {
	// Same-host loopback (with or without http://) is allowed for local NAS HA.
	for _, localURL := range []string{"http://127.0.0.1:8123", "127.0.0.1:8123", "http://localhost:8123"} {
		if _, err := NewHAController(HAConfig{
			Enabled: true,
			BaseURL: localURL,
		}); err != nil {
			t.Fatalf("expected local HA URL %q to succeed, got: %v", localURL, err)
		}
	}

	if _, err := NewHAController(HAConfig{
		Enabled: true,
		BaseURL: "http://8.8.8.8:8123",
	}); err == nil {
		t.Fatal("expected error for public IP HA URL")
	}

	if _, err := NewHAController(HAConfig{
		Enabled: true,
		BaseURL: "http://192.168.5.100:8123",
		Actions: map[string]config.RemoteActionConfig{
			"evil": {
				Domain:   "shell_command",
				Service:  "run",
				EntityID: "shell_command.pwn",
			},
		},
	}); err == nil {
		t.Fatal("expected error for non-whitelisted HA service")
	}
}
