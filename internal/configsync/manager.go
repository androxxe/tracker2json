package configsync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/androxxe/tracker2json/internal/backend"
	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/androxxe/tracker2json/internal/store"
)

const (
	configPath     = "/api/gps/v1/config"
	maxConfigBytes = 8 << 20
	fetchTimeout   = 30 * time.Second
	reloadTimeout  = 5 * time.Second
	cacheFileMode  = 0o640
	cacheDirMode   = 0o750
)

// Result describes the outcome of one refresh attempt.
type Result struct {
	Refreshed   bool
	Reason      string
	Version     string
	Devices     int
	UsingCached bool
}

// ErrVersionConflict means the backend reused a config_version with different
// content, violating the contract's content-hash rule.
var ErrVersionConflict = errors.New("configsync: config_version reused with different content")

// Options configures the config manager.
type Options struct {
	BaseURL      string
	Signer       *backend.Signer
	CachePath    string
	HTTPClient   *http.Client
	Metrics      *metrics.Metrics
	Logger       *slog.Logger
	PollInterval time.Duration
	Jitter       time.Duration
	MaxStale     time.Duration
	Now          func() time.Time
}

// Manager owns the atomically swapped config snapshot.
type Manager struct {
	baseURL      string
	cachePath    string
	signer       *backend.Signer
	http         *http.Client
	metrics      *metrics.Metrics
	log          *slog.Logger
	pollInterval time.Duration
	jitter       time.Duration
	maxStale     time.Duration
	now          func() time.Time

	cur atomic.Pointer[store.Snapshot]
	sem chan struct{}
}

// New validates the manager's options.
func New(opts Options) (*Manager, error) {
	u, err := url.Parse(opts.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("configsync: invalid backend URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("configsync: backend URL must be an absolute http(s) URL")
	}
	if opts.Signer == nil {
		return nil, errors.New("configsync: signer is required")
	}
	if opts.Metrics == nil {
		return nil, errors.New("configsync: metrics is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	if client.CheckRedirect == nil {
		clone := *client
		clone.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		client = &clone
	}

	return &Manager{
		baseURL:      strings.TrimRight(opts.BaseURL, "/"),
		cachePath:    opts.CachePath,
		signer:       opts.Signer,
		http:         client,
		metrics:      opts.Metrics,
		log:          logger,
		pollInterval: opts.PollInterval,
		jitter:       opts.Jitter,
		maxStale:     opts.MaxStale,
		now:          now,
		sem:          make(chan struct{}, 1),
	}, nil
}

// Snapshot returns the current immutable config, or nil when fail-closed.
func (m *Manager) Snapshot() *store.Snapshot {
	return m.cur.Load()
}

// IsStale reports whether the current snapshot is older than MaxStale.
func (m *Manager) IsStale() bool {
	s := m.Snapshot()
	if s == nil || m.maxStale <= 0 {
		return false
	}
	return m.now().Sub(s.LoadedAt) > m.maxStale
}

// LoadCache restores the last validated config from disk. A missing file is
// not an error: the gateway simply starts fail-closed until the first fetch.
func (m *Manager) LoadCache() error {
	if m.cachePath == "" {
		return nil
	}
	info, err := os.Lstat(m.cachePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("configsync: stat cache: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("configsync: cache is not a regular file")
	}
	raw, err := os.ReadFile(m.cachePath)
	if err != nil {
		return fmt.Errorf("configsync: read cache: %w", err)
	}
	snap, err := store.Parse(raw)
	if err != nil {
		return fmt.Errorf("configsync: parse cache: %w", err)
	}
	snap.LoadedAt = info.ModTime()
	if snap.LoadedAt.IsZero() {
		snap.LoadedAt = m.now()
	}
	m.cur.Store(snap)

	m.log.Info("config cache loaded", "config_version", snap.ConfigVersion, "devices", snap.Count())
	return nil
}

// Reload handles POST /api/v1/config/reload. If the caller's version matches
// the current snapshot, it returns without a fetch.
func (m *Manager) Reload(ctx context.Context, requestedVersion string) (Result, error) {
	if requestedVersion != "" {
		if cur := m.Snapshot(); cur != nil && cur.ConfigVersion == requestedVersion {
			return Result{Refreshed: false, Reason: "up_to_date", Version: cur.ConfigVersion,
				Devices: cur.Count(), UsingCached: true}, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, reloadTimeout)
	defer cancel()
	return m.Refresh(ctx)
}

// Refresh fetches and conditionally swaps the config. The old snapshot stays
// active on every error path.
func (m *Manager) Refresh(ctx context.Context) (Result, error) {
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		m.metrics.ConfigReloads.WithLabelValues("timeout").Inc()
		return Result{UsingCached: m.Snapshot() != nil}, ctx.Err()
	}

	cur := m.cur.Load()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+configPath, nil)
	if err != nil {
		m.metrics.ConfigReloads.WithLabelValues("error").Inc()
		return Result{UsingCached: cur != nil}, fmt.Errorf("configsync: request: %w", err)
	}
	for k, v := range m.signer.Headers(m.now(), nil) {
		req.Header.Set(k, v)
	}
	if cur != nil && cur.ConfigVersion != "" {
		req.Header.Set("If-None-Match", cur.ConfigVersion)
	}

	resp, err := m.http.Do(req)
	if err != nil {
		m.metrics.ConfigReloads.WithLabelValues("error").Inc()
		return Result{UsingCached: cur != nil}, fmt.Errorf("configsync: fetch: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		m.metrics.ConfigReloads.WithLabelValues("not_modified").Inc()
		if cur == nil {
			// A 304 without a snapshot is a backend bug; keep fail-closed.
			return Result{UsingCached: false}, fmt.Errorf("configsync: 304 without config")
		}
		m.swapFresh(cur)
		return Result{Refreshed: false, Reason: "up_to_date", Version: cur.ConfigVersion,
			Devices: cur.Count(), UsingCached: true}, nil
	}
	if resp.StatusCode != http.StatusOK {
		m.metrics.ConfigReloads.WithLabelValues("error").Inc()
		return Result{UsingCached: cur != nil},
			fmt.Errorf("configsync: backend returned %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxConfigBytes+1))
	if err != nil {
		m.metrics.ConfigReloads.WithLabelValues("error").Inc()
		return Result{UsingCached: cur != nil}, fmt.Errorf("configsync: read body: %w", err)
	}
	if len(raw) > maxConfigBytes {
		m.metrics.ConfigReloads.WithLabelValues("error").Inc()
		return Result{UsingCached: cur != nil}, fmt.Errorf("configsync: config exceeds %d bytes", maxConfigBytes)
	}

	snap, err := store.Parse(raw)
	if err != nil {
		m.metrics.ConfigReloads.WithLabelValues("invalid").Inc()
		return Result{UsingCached: cur != nil}, err
	}
	snap.LoadedAt = m.now()

	if cur != nil && cur.ConfigVersion == snap.ConfigVersion {
		if cur.ContentHash != snap.ContentHash {
			m.metrics.ConfigReloads.WithLabelValues("version_conflict").Inc()
			return Result{UsingCached: true, Version: cur.ConfigVersion, Devices: cur.Count()},
				ErrVersionConflict
		}
		m.swapFresh(snap)
		m.metrics.ConfigReloads.WithLabelValues("not_modified").Inc()
		return Result{Refreshed: false, Reason: "up_to_date", Version: snap.ConfigVersion,
			Devices: snap.Count(), UsingCached: true}, nil
	}

	m.cur.Store(snap)
	if err := m.writeCache(raw); err != nil {
		m.log.Warn("config cache write failed", "error", err)
	}
	m.metrics.ConfigReloads.WithLabelValues("success").Inc()
	m.log.Info("config refreshed", "config_version", snap.ConfigVersion, "devices", snap.Count())
	return Result{Refreshed: true, Version: snap.ConfigVersion, Devices: snap.Count()}, nil
}

// Run polls the backend until the context is cancelled. It uses a timer, not
// time.After, to avoid timer churn in a long-lived loop.
func (m *Manager) Run(ctx context.Context) {
	if m.pollInterval <= 0 {
		return
	}
	timer := time.NewTimer(m.nextDelay())
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if m.IsStale() {
				m.metrics.ConfigStale.Inc()
			}
			fetchCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
			_, err := m.Refresh(fetchCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				m.log.Warn("config poll failed", "error", err)
			}
			timer.Reset(m.nextDelay())
		}
	}
}

func (m *Manager) nextDelay() time.Duration {
	d := m.pollInterval
	if m.jitter > 0 {
		// ±jitter, per the contract's anti-thundering-herd rule.
		d += time.Duration(rand.Int64N(int64(2*m.jitter)+1)) - m.jitter
	}
	if d < 0 {
		return 0
	}
	return d
}

func (m *Manager) swapFresh(snap *store.Snapshot) {
	fresh := *snap
	fresh.LoadedAt = m.now()
	m.cur.Store(&fresh)
}

func (m *Manager) writeCache(raw []byte) error {
	if m.cachePath == "" {
		return nil
	}
	dir := filepath.Dir(m.cachePath)
	if err := os.MkdirAll(dir, cacheDirMode); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if err := tmp.Chmod(cacheFileMode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, m.cachePath); err != nil {
		return err
	}
	// Persist the rename itself. Failure here is not fatal: the data is
	// already visible and the next poll will rewrite it.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
