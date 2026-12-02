package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/androxxe/tracker2json/internal/backend"
	"github.com/androxxe/tracker2json/internal/capture"
	"github.com/androxxe/tracker2json/internal/command"
	"github.com/androxxe/tracker2json/internal/configsync"
	"github.com/androxxe/tracker2json/internal/gt06"
	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/androxxe/tracker2json/internal/session"
)

const (
	maxReloadBody     = 64 << 10
	maxCommandBody    = 64 << 10
	maxLimiterEntries = 100_000
)

// Options configures the internal HTTP API.
type Options struct {
	Addr        string
	Config      *configsync.Manager
	Commands    *command.Manager
	CommandSpec command.Spec
	Registry    *session.Registry
	Metrics     *metrics.Metrics
	Secret      string
	Logger      *slog.Logger
	Health      func() bool
	Now         func() time.Time
	Capture     *capture.Writer
}

// Server exposes /health, /metrics, config reload, and commands.
type Server struct {
	addr       string
	cfg        *configsync.Manager
	commands   *command.Manager
	spec       command.Spec
	registry   *session.Registry
	metrics    *metrics.Metrics
	secret     string
	log        *slog.Logger
	health     func() bool
	now        func() time.Time
	limiter    *ipLimiter
	cmdsLimit  *ipLimiter
	capture    *capture.Writer
	httpServer *http.Server
	handler    http.Handler
}

// New builds the HTTP server.
func New(opts Options) (*Server, error) {
	if opts.Config == nil {
		return nil, errors.New("httpapi: config manager is required")
	}
	if opts.Commands == nil {
		return nil, errors.New("httpapi: command manager is required")
	}
	if opts.Registry == nil {
		return nil, errors.New("httpapi: registry is required")
	}
	if opts.Metrics == nil {
		return nil, errors.New("httpapi: metrics is required")
	}
	if opts.Secret == "" {
		return nil, errors.New("httpapi: HMAC secret is required")
	}
	if err := opts.CommandSpec.Validate(); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	health := opts.Health
	if health == nil {
		health = func() bool { return true }
	}
	addr := opts.Addr
	if addr == "" {
		addr = ":8080"
	}

	s := &Server{
		addr:      addr,
		cfg:       opts.Config,
		commands:  opts.Commands,
		spec:      opts.CommandSpec,
		registry:  opts.Registry,
		metrics:   opts.Metrics,
		secret:    opts.Secret,
		log:       logger,
		health:    health,
		now:       now,
		limiter:   newIPLimiter(10.0/60.0, 10),
		cmdsLimit: newIPLimiter(10.0, 100),
		capture:   opts.Capture,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.Handle("GET /metrics", opts.Metrics.Handler())
	mux.HandleFunc("POST /api/v1/config/reload", s.handleReload)
	mux.HandleFunc("POST /api/v1/commands/{imei}", s.handleCommand)
	s.handler = mux

	s.httpServer = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	return s, nil
}

// Handler exposes the mux for tests and embedding.
func (s *Server) Handler() http.Handler { return s.handler }

// ListenAndServe binds the configured address and serves until Shutdown.
func (s *Server) ListenAndServe() error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	s.log.Info("http api started", "addr", ln.Addr().String())
	err = s.httpServer.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown drains the HTTP server.
func (s *Server) Shutdown(ctx context.Context) error {
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !s.health() {
		writeJSON(w, http.StatusServiceUnavailable, response{Error: true, Message: "listener_not_ready"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReload(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)
	if !s.limiter.allow(ip, s.now()) {
		s.metrics.ConfigReloads.WithLabelValues("rate_limited").Inc()
		writeJSON(w, http.StatusTooManyRequests, response{Error: true, Message: "rate_limited"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxReloadBody+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, response{Error: true, Message: "read_body_failed"})
		return
	}
	if len(body) > maxReloadBody {
		writeJSON(w, http.StatusRequestEntityTooLarge, response{Error: true, Message: "body_too_large"})
		return
	}
	if err := backend.VerifyTimestampSignature(
		s.secret,
		r.Header.Get(backend.HeaderTimestamp),
		r.Header.Get(backend.HeaderSignature),
		body,
		s.now(),
		backend.MaxClockSkew,
	); err != nil {
		s.metrics.ConfigReloads.WithLabelValues("unauthorized").Inc()
		s.log.Warn("config reload rejected", "error", err)
		writeJSON(w, http.StatusUnauthorized, response{Error: true, Message: "unauthorized"})
		return
	}

	requested := ""
	if len(body) > 0 {
		var payload struct {
			ConfigVersion string `json:"config_version"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			writeJSON(w, http.StatusBadRequest, response{Error: true, Message: "invalid_json"})
			return
		}
		requested = payload.ConfigVersion
	}

	result, err := s.cfg.Reload(r.Context(), requested)
	if err != nil {
		if errors.Is(err, configsync.ErrVersionConflict) {
			writeJSON(w, http.StatusServiceUnavailable, response{
				Error:   true,
				Message: "config_version_conflict",
				Data:    map[string]any{"using_cached": true},
			})
			return
		}
		s.log.Warn("config reload failed", "error", err)
		writeJSON(w, http.StatusServiceUnavailable, response{
			Error:   true,
			Message: "backend_unreachable",
			Data:    map[string]any{"using_cached": result.UsingCached},
		})
		return
	}

	if result.Refreshed {
		writeJSON(w, http.StatusOK, response{Data: map[string]any{
			"refreshed":      true,
			"config_version": result.Version,
			"devices":        result.Devices,
		}})
		return
	}
	writeJSON(w, http.StatusOK, response{Data: map[string]any{
		"refreshed": false,
		"reason":    result.Reason,
	}})
}

func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	if !s.cmdsLimit.allow(remoteIP(r), s.now()) {
		writeJSON(w, http.StatusTooManyRequests, response{Error: true, Message: "rate_limited"})
		return
	}

	imei := r.PathValue("imei")
	if !validIMEI(imei) {
		writeJSON(w, http.StatusBadRequest, response{Error: true, Message: "invalid_imei"})
		return
	}
	snap := s.cfg.Snapshot()
	if snap == nil {
		writeJSON(w, http.StatusServiceUnavailable, response{Error: true, Message: "config_unavailable"})
		return
	}
	if !snap.Allowed(imei) {
		writeJSON(w, http.StatusNotFound, response{Error: true, Message: "unknown_imei"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, maxCommandBody+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, response{Error: true, Message: "read_body_failed"})
		return
	}
	if len(body) > maxCommandBody {
		writeJSON(w, http.StatusRequestEntityTooLarge, response{Error: true, Message: "body_too_large"})
		return
	}
	if err := backend.VerifyTimestampSignature(
		s.secret,
		r.Header.Get(backend.HeaderTimestamp),
		r.Header.Get(backend.HeaderSignature),
		body,
		s.now(),
		backend.MaxClockSkew,
	); err != nil {
		s.log.Warn("command rejected", "error", err)
		writeJSON(w, http.StatusUnauthorized, response{Error: true, Message: "unauthorized"})
		return
	}

	var req struct {
		Command   string          `json:"command"`
		Params    json.RawMessage `json:"params"`
		RequestID string          `json:"request_id"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, response{Error: true, Message: "invalid_json"})
		return
	}
	if len(req.RequestID) > 64 || !printableASCII(req.RequestID) {
		writeJSON(w, http.StatusBadRequest, response{Error: true, Message: "invalid_request_id"})
		return
	}

	seconds := 0
	if len(req.Params) > 0 && string(req.Params) != "null" {
		var params struct {
			Seconds int `json:"seconds"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			writeJSON(w, http.StatusBadRequest, response{Error: true, Message: "invalid_params"})
			return
		}
		seconds = params.Seconds
	}

	text, err := s.spec.Build(req.Command, seconds)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, response{Error: true, Message: err.Error()})
		return
	}
	s.metrics.CommandsReceived.Inc()

	if peer := s.registry.Get(imei); peer != nil {
		frame, buildErr := gt06.BuildCommand(peer.NextSerial(), text)
		if buildErr == nil {
			if sendErr := peer.Send(frame); sendErr == nil {
				if s.capture != nil {
					s.capture.Record("TX", frame)
				}
				s.metrics.CommandsSent.Inc()
				s.log.Debug("command sent", "imei", imei, "command", req.Command)
				writeJSON(w, http.StatusOK, response{Data: map[string]any{
					"delivered": true,
					"imei":      imei,
					"command":   req.Command,
				}})
				return
			} else {
				s.log.Debug("command send failed; queueing", "imei", imei, "error", sendErr)
			}
		} else {
			s.log.Debug("command build failed; queueing", "imei", imei, "error", buildErr)
		}
	}

	expiresAt, err := s.commands.Enqueue(imei, text, req.RequestID)
	if err != nil {
		if errors.Is(err, command.ErrQueueFull) {
			writeJSON(w, http.StatusTooManyRequests, response{Error: true, Message: "command_queue_full"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, response{Error: true, Message: "enqueue_failed"})
		return
	}
	s.log.Debug("command queued", "imei", imei, "command", req.Command)
	writeJSON(w, http.StatusAccepted, response{Data: map[string]any{
		"delivered":  false,
		"imei":       imei,
		"command":    req.Command,
		"expires_at": expiresAt.UTC().Format(time.RFC3339),
	}})
}

type response struct {
	Error   bool   `json:"error"`
	Message string `json:"message,omitempty"`
	Data    any    `json:"data,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func validIMEI(s string) bool {
	if len(s) != 15 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7E {
			return false
		}
	}
	return true
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// limiterKey collapses IPv6 sources to /64 so a single client cannot rotate
// through addresses inside its allocation to bypass the limit.
func limiterKey(ip string) string {
	parsed := net.ParseIP(ip)
	if parsed == nil || parsed.To4() != nil {
		return ip
	}
	return parsed.Mask(net.CIDRMask(64, 128)).String()
}

// ipLimiter is a small token bucket keyed by source IP.
type ipLimiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	gcAt    time.Time
	entries map[string]*ipBucket
}

type ipBucket struct {
	tokens float64
	last   time.Time
}

func newIPLimiter(perSecond, burst float64) *ipLimiter {
	return &ipLimiter{entries: make(map[string]*ipBucket), rate: perSecond, burst: burst}
}

func (l *ipLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	ip = limiterKey(ip)

	if now.Sub(l.gcAt) > 10*time.Minute {
		for k, b := range l.entries {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.entries, k)
			}
		}
		l.gcAt = now
	}

	b, ok := l.entries[ip]
	if !ok {
		if len(l.entries) >= maxLimiterEntries {
			return false
		}
		b = &ipBucket{tokens: l.burst, last: now}
		l.entries[ip] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.rate
		if b.tokens > l.burst {
			b.tokens = l.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
