package configsync

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/androxxe/tracker2json/internal/backend"
	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/androxxe/tracker2json/internal/store"
)

func configJSON(version string, devices int) string {
	device := `{"imei":"864789012345678","cluster_id":"c1","fence":{"fence_id":"f1","center_lat":-6.2297,"center_lon":106.829,"radius_m":500}}`
	if devices == 0 {
		device = ""
	}
	return `{"contract_version":"v1","config_version":"` + version + `","generated_at":"2026-12-01T10:00:00Z","devices":[` + device + `]}`
}

const polygonConfigJSON = `{"contract_version":"v1","config_version":"poly-v1","generated_at":"2026-12-01T10:00:00Z","devices":[{"imei":"864789012345678","cluster_id":"c1","fence":{"fence_id":"poly-1","type":"polygon","points":[{"lat":-6.228,"lon":106.827},{"lat":-6.228,"lon":106.831},{"lat":-6.232,"lon":106.831}]}}]}`

type harness struct {
	m      *Manager
	srv    *httptest.Server
	now    time.Time
	secret string
}

func newHarness(t *testing.T, handler http.HandlerFunc) *harness {
	t.Helper()
	secret := "test-secret"
	signer, err := backend.NewSigner(secret)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	h := &harness{now: time.Now(), secret: secret}
	m, err := New(Options{
		BaseURL:   srv.URL,
		Signer:    signer,
		CachePath: filepath.Join(t.TempDir(), "config.json"),
		Metrics:   metrics.New(),
		Now:       func() time.Time { return h.now },
		MaxStale:  30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.m, h.srv = m, srv
	return h
}

func (h *harness) verify(header http.Header, body []byte) bool {
	return backend.VerifyTimestampSignature(
		h.secret,
		header.Get(backend.HeaderTimestamp),
		header.Get(backend.HeaderSignature),
		body,
		h.now,
		time.Minute,
	) == nil
}

func TestRefreshETagAndCache(t *testing.T) {
	var requests int
	var h *harness
	h = newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if !h.verify(r.Header, nil) {
			t.Errorf("bad HMAC")
		}
		switch requests {
		case 1:
			if r.Header.Get("If-None-Match") != "" {
				t.Errorf("first request must not send ETag")
			}
			w.Write([]byte(configJSON("v1", 1)))
		case 2:
			if r.Header.Get("If-None-Match") != "v1" {
				t.Errorf("ETag = %q", r.Header.Get("If-None-Match"))
			}
			w.WriteHeader(http.StatusNotModified)
		case 3:
			w.Write([]byte(configJSON("v2", 1)))
		}
	})

	res, err := h.m.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !res.Refreshed || res.Version != "v1" || res.Devices != 1 {
		t.Fatalf("result = %+v", res)
	}
	if !h.m.Snapshot().Allowed("864789012345678") {
		t.Fatal("snapshot not swapped")
	}
	cached, err := os.ReadFile(h.m.cachePath)
	if err != nil {
		t.Fatalf("cache: %v", err)
	}
	if string(cached) != configJSON("v1", 1) {
		t.Fatalf("cache content = %s", cached)
	}

	// 304 must refresh LoadedAt without swapping config.
	h.now = h.now.Add(10 * time.Minute)
	res, err = h.m.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh 304: %v", err)
	}
	if res.Refreshed || res.Reason != "up_to_date" {
		t.Fatalf("304 result = %+v", res)
	}
	if !h.m.Snapshot().LoadedAt.Equal(h.now) {
		t.Fatalf("LoadedAt = %s, want %s", h.m.Snapshot().LoadedAt, h.now)
	}

	// v2 must swap and rewrite cache.
	res, err = h.m.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh v2: %v", err)
	}
	if !res.Refreshed || h.m.Snapshot().ConfigVersion != "v2" {
		t.Fatalf("v2 result = %+v", res)
	}
	cached, _ = os.ReadFile(h.m.cachePath)
	if string(cached) != configJSON("v2", 1) {
		t.Fatalf("cache v2 = %s", cached)
	}
}

func TestReloadSameVersionSkipsFetch(t *testing.T) {
	var requests int
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Write([]byte(configJSON("v1", 1)))
	})
	if _, err := h.m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := requests
	res, err := h.m.Reload(context.Background(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Refreshed || res.Reason != "up_to_date" {
		t.Fatalf("result = %+v", res)
	}
	if requests != before {
		t.Fatalf("reload performed an HTTP fetch")
	}
}

func TestPolygonConfigRefresh(t *testing.T) {
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(polygonConfigJSON))
	})
	res, err := h.m.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !res.Refreshed || res.Version != "poly-v1" {
		t.Fatalf("result = %+v", res)
	}
	device, ok := h.m.Snapshot().Device("864789012345678")
	if !ok || device.Fence == nil || device.Fence.Type != store.FencePolygon {
		t.Fatalf("device = %+v", device)
	}
	if len(device.Fence.Points) != 3 {
		t.Fatalf("points = %d", len(device.Fence.Points))
	}
}

func TestFailureKeepsOldSnapshot(t *testing.T) {
	var fail bool
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(configJSON("v1", 1)))
	})
	if _, err := h.m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	fail = true
	res, err := h.m.Refresh(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if !res.UsingCached || h.m.Snapshot() == nil || h.m.Snapshot().ConfigVersion != "v1" {
		t.Fatalf("snapshot lost: result=%+v snap=%+v", res, h.m.Snapshot())
	}
}

func TestInvalidConfigKeepsOldSnapshot(t *testing.T) {
	var invalid bool
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if invalid {
			w.Write([]byte(`{"contract_version":"v1","config_version":"v2","devices":[{"imei":"bad"}]}`))
			return
		}
		w.Write([]byte(configJSON("v1", 1)))
	})
	if _, err := h.m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	invalid = true
	_, err := h.m.Refresh(context.Background())
	if !errors.Is(err, store.ErrInvalidConfig) {
		t.Fatalf("err = %v", err)
	}
	if h.m.Snapshot().ConfigVersion != "v1" {
		t.Fatalf("invalid config was swapped")
	}
}

func TestSameVersionDifferentContentRejected(t *testing.T) {
	var requests int
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			w.Write([]byte(configJSON("v1", 1)))
			return
		}
		// Same version, different content: must be treated as a backend bug.
		w.Write([]byte(strings.Replace(configJSON("v1", 1), `"radius_m":500`, `"radius_m":600`, 1)))
	})
	if _, err := h.m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := h.m.Refresh(context.Background())
	if err == nil {
		t.Fatal("version conflict accepted")
	}
	device, _ := h.m.Snapshot().Device("864789012345678")
	if device.Fence == nil || device.Fence.RadiusM != 500 {
		t.Fatalf("snapshot was replaced: %+v", device.Fence)
	}
}

func TestLoadCacheRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real.json")
	if err := os.WriteFile(realPath, []byte(configJSON("v1", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "config.json")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	signer, _ := backend.NewSigner("test-secret")
	m, err := New(Options{
		BaseURL:   "http://127.0.0.1:1",
		Signer:    signer,
		CachePath: linkPath,
		Metrics:   metrics.New(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.LoadCache(); err == nil {
		t.Fatal("symlink cache accepted")
	}
}

func TestLoadCacheAndFailClosed(t *testing.T) {
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(configJSON("v1", 1)))
	})
	if h.m.Snapshot() != nil {
		t.Fatal("new manager must start fail-closed")
	}

	if _, err := h.m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	signer, _ := backend.NewSigner(h.secret)
	restored, err := New(Options{
		BaseURL:   h.srv.URL,
		Signer:    signer,
		CachePath: h.m.cachePath,
		Metrics:   metrics.New(),
		MaxStale:  30 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := restored.LoadCache(); err != nil {
		t.Fatalf("LoadCache: %v", err)
	}
	if !restored.Snapshot().Allowed("864789012345678") {
		t.Fatal("cache not restored")
	}
}

func TestIsStale(t *testing.T) {
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(configJSON("v1", 1)))
	})
	if _, err := h.m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.m.IsStale() {
		t.Fatal("fresh config reported stale")
	}
	h.now = h.now.Add(31 * time.Minute)
	if !h.m.IsStale() {
		t.Fatal("stale config not detected")
	}
}

func TestCacheWriteIsAtomicFile(t *testing.T) {
	h := newHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(configJSON("v1", 1)))
	})
	if _, err := h.m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(h.m.cachePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %o, want 640", info.Mode().Perm())
	}
	entries, err := os.ReadDir(filepath.Dir(h.m.cachePath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("leftover temp files: %v", entries)
	}
}
