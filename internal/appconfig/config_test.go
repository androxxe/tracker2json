package appconfig

import (
	"testing"
	"time"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func baseEnv() map[string]string {
	return map[string]string{
		"GPS_BACKEND_URL":   "http://backend.example",
		"GPS_INGEST_SECRET": "secret",
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(baseEnv()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TCPAddr != ":5023" || cfg.HTTPAddr != ":8080" {
		t.Errorf("addrs = %s/%s", cfg.TCPAddr, cfg.HTTPAddr)
	}
	if cfg.CachePath != "/var/lib/tracker2json/config.json" {
		t.Errorf("cache = %s", cfg.CachePath)
	}
	if cfg.PollInterval != 5*time.Minute || cfg.MaxStale != 30*time.Minute {
		t.Errorf("poll=%s stale=%s", cfg.PollInterval, cfg.MaxStale)
	}
	if cfg.CommandSpec.LocateNow != "DWXX#" {
		t.Errorf("locate template = %s", cfg.CommandSpec.LocateNow)
	}
}

func TestLoadRequired(t *testing.T) {
	e := baseEnv()
	delete(e, "GPS_BACKEND_URL")
	if _, err := Load(env(e)); err == nil {
		t.Fatal("missing backend URL accepted")
	}
	e = baseEnv()
	delete(e, "GPS_INGEST_SECRET")
	if _, err := Load(env(e)); err == nil {
		t.Fatal("missing secret accepted")
	}
	e = baseEnv()
	e["GPS_BACKEND_URL"] = "ftp://example"
	if _, err := Load(env(e)); err == nil {
		t.Fatal("non-http backend accepted")
	}
}

func TestLoadOverrides(t *testing.T) {
	e := baseEnv()
	e["GPS_TCP_ADDR"] = ":6000"
	e["GPS_HTTP_ADDR"] = "127.0.0.1:9000"
	e["GPS_DEVICE_TZ"] = "Asia/Jakarta"
	e["GPS_CONFIG_POLL"] = "1m"
	e["GPS_CONFIG_JITTER"] = "5s"
	e["GPS_CMD_LOCATE_NOW"] = "DWXX,{{password}}#"
	e["GPS_DEVICE_PASSWORD"] = "123456"
	e["GPS_LOG_LEVEL"] = "debug"

	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.TCPAddr != ":6000" || cfg.HTTPAddr != "127.0.0.1:9000" {
		t.Errorf("addrs = %s/%s", cfg.TCPAddr, cfg.HTTPAddr)
	}
	if cfg.Timezone.String() != "Asia/Jakarta" {
		t.Errorf("tz = %s", cfg.Timezone)
	}
	if cfg.PollInterval != time.Minute || cfg.PollJitter != 5*time.Second {
		t.Errorf("poll = %s/%s", cfg.PollInterval, cfg.PollJitter)
	}
	if cfg.LogLevel.String() != "DEBUG" {
		t.Errorf("level = %s", cfg.LogLevel)
	}
	text, err := cfg.CommandSpec.Build("locate_now", 0)
	if err != nil || text != "DWXX,123456#" {
		t.Fatalf("locate = %q err=%v", text, err)
	}
}

func TestLoadCIDRsAndMaxConnections(t *testing.T) {
	e := baseEnv()
	e["GPS_DEVICE_CIDRS"] = "10.0.0.0/8, 192.168.0.0/16"
	e["GPS_MAX_CONNECTIONS"] = "500"
	e["GPS_CAPTURE_HEX"] = "/tmp/device.hexcap"
	cfg, err := Load(env(e))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.DeviceCIDRs) != 2 || cfg.MaxConns != 500 {
		t.Fatalf("cidrs=%d max=%d", len(cfg.DeviceCIDRs), cfg.MaxConns)
	}
	if cfg.CapturePath != "/tmp/device.hexcap" {
		t.Fatalf("capture = %q", cfg.CapturePath)
	}
}

func TestLoadRejectsBadCIDRAndMaxConnections(t *testing.T) {
	e := baseEnv()
	e["GPS_DEVICE_CIDRS"] = "not-a-cidr"
	if _, err := Load(env(e)); err == nil {
		t.Fatal("invalid CIDR accepted")
	}
	e = baseEnv()
	e["GPS_MAX_CONNECTIONS"] = "0"
	if _, err := Load(env(e)); err == nil {
		t.Fatal("zero max connections accepted")
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	tests := map[string]string{
		"GPS_DEVICE_TZ":     "Mars/Olympus",
		"GPS_CONFIG_POLL":   "soon",
		"GPS_LOG_LEVEL":     "verbose",
		"GPS_CONFIG_JITTER": "-1s",
	}
	for key, val := range tests {
		t.Run(key, func(t *testing.T) {
			e := baseEnv()
			e[key] = val
			if _, err := Load(env(e)); err == nil {
				t.Fatalf("%s=%q accepted", key, val)
			}
		})
	}
}
