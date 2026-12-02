package httpapi

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/androxxe/tracker2json/internal/backend"
	"github.com/androxxe/tracker2json/internal/command"
	"github.com/androxxe/tracker2json/internal/configsync"
	"github.com/androxxe/tracker2json/internal/gt06"
	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/androxxe/tracker2json/internal/session"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

const (
	testIMEI   = "864717003283581"
	testSecret = "test-secret"
)

const configBody = `{"contract_version":"v1","config_version":"v1","generated_at":"2026-12-01T10:00:00Z","devices":[{"imei":"864717003283581","cluster_id":"c1","fence":{"fence_id":"f1","center_lat":-6.2297,"center_lon":106.829,"radius_m":500}}]}`

type harness struct {
	api       *Server
	cfg       *configsync.Manager
	cmds      *command.Manager
	registry  *session.Registry
	metrics   *metrics.Metrics
	secret    string
	now       time.Time
	backendN  atomic.Int32
	backendFn func(http.ResponseWriter, *http.Request)
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	secret := testSecret
	signer, err := backend.NewSigner(secret)
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		secret:   secret,
		now:      time.Now(),
		registry: session.NewRegistry(),
		metrics:  metrics.New(),
	}
	h.backendFn = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(configBody))
	}
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.backendN.Add(1)
		h.backendFn(w, r)
	}))
	t.Cleanup(backendSrv.Close)

	cfg, err := configsync.New(configsync.Options{
		BaseURL:   backendSrv.URL,
		Signer:    signer,
		CachePath: filepath.Join(t.TempDir(), "config.json"),
		Metrics:   h.metrics,
		Now:       func() time.Time { return h.now },
		MaxStale:  30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.cfg = cfg
	h.cmds = command.NewManager(10*time.Minute, 8, h.metrics, func() time.Time { return h.now })
	api, err := New(Options{
		Config:      cfg,
		Commands:    h.cmds,
		CommandSpec: command.DefaultSpec(),
		Registry:    h.registry,
		Metrics:     h.metrics,
		Secret:      secret,
		Now:         func() time.Time { return h.now },
		Health:      func() bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	h.api = api
	return h
}

func (h *harness) signedRequest(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	signer, _ := backend.NewSigner(h.secret)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range signer.Headers(h.now, []byte(body)) {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	return req
}

func do(t *testing.T, handler http.Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

func (h *harness) loadConfig(t *testing.T) {
	t.Helper()
	if _, err := h.cfg.Refresh(t.Context()); err != nil {
		t.Fatalf("load config: %v", err)
	}
}

func TestReloadFlow(t *testing.T) {
	h := newHarness(t)
	handler := h.api.Handler()

	rec := do(t, handler, h.signedRequest(t, http.MethodPost, "/api/v1/config/reload", `{"config_version":"v1"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	body := decodeResponse(t, rec)
	data := body["data"].(map[string]any)
	if data["refreshed"] != true || data["config_version"] != "v1" || data["devices"].(float64) != 1 {
		t.Fatalf("data = %v", data)
	}

	// Same version: no extra backend fetch.
	rec = do(t, handler, h.signedRequest(t, http.MethodPost, "/api/v1/config/reload", `{"config_version":"v1"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	data = decodeResponse(t, rec)["data"].(map[string]any)
	if data["refreshed"] != false || data["reason"] != "up_to_date" {
		t.Fatalf("data = %v", data)
	}
	if got := h.backendN.Load(); got != 1 {
		t.Fatalf("backend requests = %d, want 1", got)
	}
}

func TestReloadRejectsBadSignature(t *testing.T) {
	h := newHarness(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/config/reload", strings.NewReader(`{}`))
	req.Header.Set(backend.HeaderTimestamp, "1700000000")
	req.Header.Set(backend.HeaderSignature, "deadbeef")
	rec := do(t, h.api.Handler(), req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestReloadBackendFailureUsesCache(t *testing.T) {
	h := newHarness(t)
	if _, err := h.cfg.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}

	h.backendFn = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	rec := do(t, h.api.Handler(), h.signedRequest(t, http.MethodPost, "/api/v1/config/reload", `{"config_version":"v2"}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", rec.Code)
	}
	body := decodeResponse(t, rec)
	if body["message"] != "backend_unreachable" {
		t.Fatalf("body = %v", body)
	}
	data := body["data"].(map[string]any)
	if data["using_cached"] != true {
		t.Fatalf("data = %v", data)
	}
}

func TestReloadRejectsVersionConflict(t *testing.T) {
	h := newHarness(t)
	h.loadConfig(t)
	h.backendFn = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Replace(configBody, `"radius_m":500`, `"radius_m":600`, 1)))
	}
	rec := do(t, h.api.Handler(), h.signedRequest(t, http.MethodPost,
		"/api/v1/config/reload", `{"config_version":"v2"}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	if msg := decodeResponse(t, rec)["message"]; msg != "config_version_conflict" {
		t.Fatalf("message = %v", msg)
	}
}

func TestReloadRateLimit(t *testing.T) {
	h := newHarness(t)
	handler := h.api.Handler()
	if _, err := h.cfg.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}

	last := 0
	for range 11 {
		rec := do(t, handler, h.signedRequest(t, http.MethodPost, "/api/v1/config/reload", `{"config_version":"v1"}`))
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("11th status = %d, want 429", last)
	}
}

func TestCommandOnline(t *testing.T) {
	h := newHarness(t)
	h.loadConfig(t)
	serverSide, clientSide := net.Pipe()
	defer clientSide.Close()
	peer := session.NewPeer(testIMEI, serverSide)
	h.registry.Register(peer)
	t.Cleanup(func() { h.registry.Remove(peer); serverSide.Close() })

	// The command write to net.Pipe blocks until a reader is present, so read
	// concurrently with the HTTP request.
	type readResult struct {
		frame gt06.Frame
		err   error
	}
	readCh := make(chan readResult, 1)
	go func() {
		clientSide.SetReadDeadline(time.Now().Add(2 * time.Second))
		frame, err := gt06.NewReader(clientSide).ReadFrame()
		readCh <- readResult{frame: frame, err: err}
	}()

	rec := do(t, h.api.Handler(), h.signedRequest(t, http.MethodPost,
		"/api/v1/commands/"+testIMEI, `{"command":"set_interval","params":{"seconds":30},"request_id":"r1"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	data := decodeResponse(t, rec)["data"].(map[string]any)
	if data["delivered"] != true {
		t.Fatalf("data = %v", data)
	}

	result := <-readCh
	if result.err != nil {
		t.Fatalf("read command: %v", result.err)
	}
	frame := result.frame
	if frame.Protocol != 0x80 || frame.Serial != 1 {
		t.Fatalf("frame = %+v", frame)
	}
	if got := string(frame.Content[5 : 5+len("D0,0,0000,00.30,0")]); got != "D0,0,0000,00.30,0" {
		t.Fatalf("command = %q", got)
	}
	if got := testutil.ToFloat64(h.metrics.CommandsSent); got != 1 {
		t.Fatalf("commands_sent_total = %v", got)
	}
}

func TestCommandOfflineQueues(t *testing.T) {
	h := newHarness(t)
	h.loadConfig(t)
	rec := do(t, h.api.Handler(), h.signedRequest(t, http.MethodPost,
		"/api/v1/commands/"+testIMEI, `{"command":"locate_now","params":{},"request_id":"r2"}`))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
	data := decodeResponse(t, rec)["data"].(map[string]any)
	if data["delivered"] != false || data["expires_at"] == "" {
		t.Fatalf("data = %v", data)
	}
	if h.cmds.Len() != 1 {
		t.Fatalf("pending = %d", h.cmds.Len())
	}
}

func TestCommandRequiresHMAC(t *testing.T) {
	h := newHarness(t)
	h.loadConfig(t)
	req := httptest.NewRequest(http.MethodPost,
		"/api/v1/commands/"+testIMEI, strings.NewReader(`{"command":"locate_now","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	rec := do(t, h.api.Handler(), req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
}

func TestCommandRejectsUnknownIMEI(t *testing.T) {
	h := newHarness(t)
	h.loadConfig(t)
	rec := do(t, h.api.Handler(), h.signedRequest(t, http.MethodPost,
		"/api/v1/commands/123456789012345", `{"command":"locate_now","params":{}}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}
}

func TestCommandRejectsBadInput(t *testing.T) {
	h := newHarness(t)
	h.loadConfig(t)
	tests := []struct {
		name string
		imei string
		body string
	}{
		{"bad imei", "123", `{"command":"locate_now"}`},
		{"bad interval", testIMEI, `{"command":"set_interval","params":{"seconds":60}}`},
		{"unknown command", testIMEI, `{"command":"engine_stop"}`},
		{"bad json", testIMEI, `{`},
		{"bad params", testIMEI, `{"command":"set_interval","params":{"seconds":"30"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h.api.Handler(), h.signedRequest(t, http.MethodPost, "/api/v1/commands/"+tt.imei, tt.body))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
			}
		})
	}
}

func TestHealth(t *testing.T) {
	h := newHarness(t)
	rec := do(t, h.api.Handler(), httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}

	api, err := New(Options{
		Config:      h.cfg,
		Commands:    h.cmds,
		CommandSpec: command.DefaultSpec(),
		Registry:    h.registry,
		Metrics:     h.metrics,
		Secret:      h.secret,
		Health:      func() bool { return false },
	})
	if err != nil {
		t.Fatal(err)
	}
	rec = do(t, api.Handler(), httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unhealthy status = %d", rec.Code)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	h := newHarness(t)
	rec := do(t, h.api.Handler(), httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "connections_active") {
		t.Fatalf("metrics body missing connections_active")
	}
}
