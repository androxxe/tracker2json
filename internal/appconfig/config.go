package appconfig

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/androxxe/tracker2json/internal/command"
)

// Config is the fully validated runtime configuration.
type Config struct {
	TCPAddr     string
	HTTPAddr    string
	BackendURL  string
	Secret      string
	CachePath   string
	Timezone    *time.Location
	TCPIdle     time.Duration
	HTTPTimeout time.Duration
	MaxConns    int
	DeviceCIDRs []*net.IPNet
	CapturePath string

	PollInterval time.Duration
	PollJitter   time.Duration
	MaxStale     time.Duration
	CommandTTL   time.Duration

	CommandSpec command.Spec
	LogLevel    slog.Level
}

// Load reads environment variables and applies defaults. It fails fast on
// values that would be unsafe to run with (missing secret, malformed URL).
func Load(getenv func(string) string) (*Config, error) {
	cfg := &Config{
		TCPAddr:     value(getenv, "GPS_TCP_ADDR", ":5023"),
		HTTPAddr:    value(getenv, "GPS_HTTP_ADDR", ":8080"),
		BackendURL:  strings.TrimSpace(getenv("GPS_BACKEND_URL")),
		Secret:      getenv("GPS_INGEST_SECRET"),
		CachePath:   value(getenv, "GPS_CONFIG_CACHE", "/var/lib/tracker2json/config.json"),
		CommandSpec: command.DefaultSpec(),
	}

	if cfg.BackendURL == "" {
		return nil, fmt.Errorf("appconfig: GPS_BACKEND_URL is required")
	}
	u, err := url.Parse(cfg.BackendURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("appconfig: GPS_BACKEND_URL must be an absolute http(s) URL")
	}
	if cfg.Secret == "" {
		return nil, fmt.Errorf("appconfig: GPS_INGEST_SECRET is required")
	}

	tzName := value(getenv, "GPS_DEVICE_TZ", "UTC")
	tz, err := time.LoadLocation(tzName)
	if err != nil {
		return nil, fmt.Errorf("appconfig: GPS_DEVICE_TZ %q: %w", tzName, err)
	}
	cfg.Timezone = tz

	durations := []struct {
		key     string
		def     time.Duration
		target  *time.Duration
		allowed func(time.Duration) bool
	}{
		{"GPS_TCP_IDLE_TIMEOUT", 10 * time.Minute, &cfg.TCPIdle, positive},
		{"GPS_HTTP_TIMEOUT", 10 * time.Second, &cfg.HTTPTimeout, positive},
		{"GPS_CONFIG_POLL", 5 * time.Minute, &cfg.PollInterval, positive},
		{"GPS_CONFIG_JITTER", 30 * time.Second, &cfg.PollJitter, nonNegative},
		{"GPS_CONFIG_MAX_STALE", 30 * time.Minute, &cfg.MaxStale, positive},
		{"GPS_COMMAND_TTL", 10 * time.Minute, &cfg.CommandTTL, positive},
	}
	for _, d := range durations {
		parsed, err := time.ParseDuration(value(getenv, d.key, d.def.String()))
		if err != nil {
			return nil, fmt.Errorf("appconfig: %s: %w", d.key, err)
		}
		if !d.allowed(parsed) {
			return nil, fmt.Errorf("appconfig: %s must be positive", d.key)
		}
		*d.target = parsed
	}

	maxConns, err := strconv.Atoi(value(getenv, "GPS_MAX_CONNECTIONS", "10000"))
	if err != nil || maxConns <= 0 {
		return nil, fmt.Errorf("appconfig: GPS_MAX_CONNECTIONS must be a positive integer")
	}
	cfg.MaxConns = maxConns

	cidrs, err := parseCIDRs(getenv("GPS_DEVICE_CIDRS"))
	if err != nil {
		return nil, err
	}
	cfg.DeviceCIDRs = cidrs
	cfg.CapturePath = strings.TrimSpace(getenv("GPS_CAPTURE_HEX"))

	spec := cfg.CommandSpec
	spec.SetInterval = value(getenv, "GPS_CMD_SET_INTERVAL", spec.SetInterval)
	spec.Sleep = value(getenv, "GPS_CMD_SLEEP", spec.Sleep)
	spec.Wake = value(getenv, "GPS_CMD_WAKE", spec.Wake)
	spec.LocateNow = value(getenv, "GPS_CMD_LOCATE_NOW", spec.LocateNow)
	spec.Reboot = value(getenv, "GPS_CMD_REBOOT", spec.Reboot)
	spec.Password = value(getenv, "GPS_DEVICE_PASSWORD", spec.Password)
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("appconfig: %w", err)
	}
	cfg.CommandSpec = spec

	level, err := parseLevel(value(getenv, "GPS_LOG_LEVEL", "info"))
	if err != nil {
		return nil, err
	}
	cfg.LogLevel = level
	return cfg, nil
}

func value(getenv func(string) string, key, def string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return def
}

func positive(d time.Duration) bool    { return d > 0 }
func nonNegative(d time.Duration) bool { return d >= 0 }

func parseCIDRs(raw string) ([]*net.IPNet, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]*net.IPNet, 0, len(parts))
	for _, part := range parts {
		_, network, err := net.ParseCIDR(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("appconfig: GPS_DEVICE_CIDRS %q: %w", part, err)
		}
		out = append(out, network)
	}
	return out, nil
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("appconfig: GPS_LOG_LEVEL %q is invalid", s)
	}
}
