package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/androxxe/tracker2json/internal/appconfig"
	"github.com/androxxe/tracker2json/internal/backend"
	"github.com/androxxe/tracker2json/internal/capture"
	"github.com/androxxe/tracker2json/internal/command"
	"github.com/androxxe/tracker2json/internal/configsync"
	"github.com/androxxe/tracker2json/internal/forward"
	"github.com/androxxe/tracker2json/internal/httpapi"
	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/androxxe/tracker2json/internal/queue"
	"github.com/androxxe/tracker2json/internal/server"
	"github.com/androxxe/tracker2json/internal/session"
)

// version is injected by GoReleaser/Docker with -X main.version.
var version = "dev"

const contractVersion = "v1"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-version", "--version", "version":
			fmt.Printf("tracker2json %s (contract %s)\n", version, contractVersion)
			return
		case "healthcheck":
			os.Exit(healthcheck())
		}
	}
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "tracker2json: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := appconfig.Load(os.Getenv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)
	logger.Info("starting", "version", version, "contract_version", contractVersion)
	if len(cfg.Secret) < 32 {
		logger.Warn("GPS_INGEST_SECRET is shorter than 32 characters")
	}
	if strings.HasPrefix(cfg.BackendURL, "http://") {
		logger.Warn("GPS_BACKEND_URL uses plaintext HTTP; use HTTPS or a private network")
	}

	var captureWriter *capture.Writer
	if cfg.CapturePath != "" {
		captureWriter, err = capture.Open(cfg.CapturePath, func(err error) {
			logger.Warn("hex capture write failed", "error", err)
		})
		if err != nil {
			return err
		}
		defer captureWriter.Close()
		logger.Warn("hex capture enabled; file contains device identifiers and coordinates",
			"path", cfg.CapturePath)
	}

	m := metrics.New()
	m.BuildInfo.WithLabelValues(version, contractVersion).Set(1)

	signer, err := backend.NewSigner(cfg.Secret)
	if err != nil {
		return err
	}
	forwarder, err := forward.NewClient(forward.Options{
		BaseURL:    cfg.BackendURL,
		Signer:     signer,
		HTTPClient: &http.Client{Timeout: cfg.HTTPTimeout},
		Metrics:    m,
		Logger:     logger,
	})
	if err != nil {
		return err
	}

	positions := queue.New(2048, 4, func(ctx context.Context, p forward.Position) {
		if err := forwarder.SendPosition(ctx, p); err != nil {
			logger.Debug("position forward failed", "error", err)
		}
	}, func() {
		m.QueueDropped.WithLabelValues("positions").Inc()
		m.ForwardFailed.Inc()
	})
	events := queue.New(2048, 8, func(ctx context.Context, e forward.Event) {
		if err := forwarder.SendEvent(ctx, e); err != nil {
			logger.Warn("event forward failed", "type", e.Type, "error", err)
		}
	}, func() {
		m.QueueDropped.WithLabelValues("events").Inc()
		m.ForwardFailed.Inc()
		logger.Warn("event queue full; event dropped")
	})

	configMgr, err := configsync.New(configsync.Options{
		BaseURL:      cfg.BackendURL,
		Signer:       signer,
		CachePath:    cfg.CachePath,
		HTTPClient:   &http.Client{Timeout: cfg.HTTPTimeout},
		Metrics:      m,
		Logger:       logger,
		PollInterval: cfg.PollInterval,
		Jitter:       cfg.PollJitter,
		MaxStale:     cfg.MaxStale,
	})
	if err != nil {
		return err
	}
	if err := configMgr.LoadCache(); err != nil {
		logger.Warn("config cache unusable", "error", err)
	}

	initial, fetchErr := initialRefresh(configMgr)
	switch {
	case fetchErr != nil && configMgr.Snapshot() == nil:
		logger.Warn("no config available; starting fail-closed", "error", fetchErr)
	case fetchErr != nil:
		logger.Warn("initial config fetch failed; using cached config", "error", fetchErr)
	default:
		logger.Info("config ready", "config_version", initial.Version, "devices", initial.Devices)
	}
	if configMgr.IsStale() {
		m.ConfigStale.Inc()
	}
	if configMgr.Snapshot() == nil {
		m.ConfigMissing.Inc()
	}

	registry := session.NewRegistry()
	commands := command.NewManager(cfg.CommandTTL, 32, m, time.Now)

	tcpSrv, err := server.New(server.Options{
		Addr:         cfg.TCPAddr,
		Config:       configMgr,
		Registry:     registry,
		Commands:     commands,
		Positions:    positions,
		Events:       events,
		Metrics:      m,
		Logger:       logger,
		Timezone:     cfg.Timezone,
		IdleTimeout:  cfg.TCPIdle,
		MaxConns:     cfg.MaxConns,
		AllowedCIDRs: cfg.DeviceCIDRs,
		Capture:      captureWriter,
	})
	if err != nil {
		return err
	}
	if err := tcpSrv.Listen(); err != nil {
		return err
	}

	api, err := httpapi.New(httpapi.Options{
		Addr:        cfg.HTTPAddr,
		Config:      configMgr,
		Commands:    commands,
		CommandSpec: cfg.CommandSpec,
		Registry:    registry,
		Metrics:     m,
		Secret:      cfg.Secret,
		Logger:      logger,
		Health:      tcpSrv.Ready,
		Capture:     captureWriter,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	positions.Start(runCtx)
	events.Start(runCtx)
	go configMgr.Run(runCtx)
	go sweepCommands(runCtx, commands, logger)

	errCh := make(chan error, 2)
	go func() {
		if err := api.ListenAndServe(); err != nil {
			errCh <- fmt.Errorf("http api: %w", err)
		}
	}()
	go func() {
		if err := tcpSrv.Serve(runCtx); err != nil {
			errCh <- fmt.Errorf("tcp listener: %w", err)
		}
	}()

	var fatalErr error
	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		logger.Error("server failed", "error", err)
		fatalErr = err
	}

	// Stop accepting new work first, then let already-queued jobs drain for a
	// bounded time before cancelling the workers.
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelShutdown()
	if err := api.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Warn("http shutdown", "error", err)
	}
	if err := tcpSrv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("tcp shutdown", "error", err)
	}

	drainUntil := time.Now().Add(10 * time.Second)
	for (positions.Len() > 0 || events.Len() > 0) && time.Now().Before(drainUntil) {
		time.Sleep(50 * time.Millisecond)
	}

	cancel()
	positions.Wait()
	events.Wait()
	logger.Info("stopped")
	return fatalErr
}

func initialRefresh(mgr *configsync.Manager) (configsync.Result, error) {
	delays := []time.Duration{0, time.Second, 2 * time.Second}
	var lastErr error
	for _, delay := range delays {
		if delay > 0 {
			timer := time.NewTimer(delay)
			<-timer.C
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, err := mgr.Refresh(ctx)
		cancel()
		if err == nil {
			return res, nil
		}
		lastErr = err
	}
	return configsync.Result{}, lastErr
}

func sweepCommands(ctx context.Context, commands *command.Manager, logger *slog.Logger) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if removed := commands.Sweep(); removed > 0 {
				logger.Debug("expired pending commands", "count", removed)
			}
		}
	}
}

func healthcheck() int {
	addr := strings.TrimSpace(os.Getenv("GPS_HTTP_ADDR"))
	if addr == "" {
		addr = ":8080"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = "", "8080"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	url := "http://" + net.JoinHostPort(host, port) + "/health"

	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
