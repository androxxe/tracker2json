package store

import (
	"errors"
	"strings"
	"testing"
)

const validConfig = `{
  "contract_version": "v1",
  "config_version": "sha256:ab12",
  "generated_at": "2026-12-01T10:00:00Z",
  "devices": [
    {
      "imei": "864789012345678",
      "cluster_id": "cluster-1",
      "fence": {
        "fence_id": "fence-1",
        "center_lat": -6.2297,
        "center_lon": 106.8290,
        "radius_m": 500
      }
    }
  ]
}`

func TestParseValidConfig(t *testing.T) {
	s, err := Parse([]byte(validConfig))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if s.ConfigVersion != "sha256:ab12" || s.Count() != 1 {
		t.Fatalf("snapshot = %+v", s)
	}
	if !s.Allowed("864789012345678") {
		t.Error("device should be allowed")
	}
	d, ok := s.Device("864789012345678")
	if !ok || d.Fence == nil || d.Fence.RadiusM != 500 || d.ClusterID != "cluster-1" {
		t.Errorf("device = %+v", d)
	}
}

func TestParseRejects(t *testing.T) {
	tests := map[string]string{
		"wrong contract": `{"contract_version":"v2","config_version":"x","devices":[]}`,
		"no version":     `{"contract_version":"v1","config_version":"","devices":[]}`,
		"bad imei":       `{"contract_version":"v1","config_version":"x","devices":[{"imei":"123"}]}`,
		"duplicate imei": `{"contract_version":"v1","config_version":"x","devices":[{"imei":"864789012345678"},{"imei":"864789012345678"}]}`,
		"bad fence":      `{"contract_version":"v1","config_version":"x","devices":[{"imei":"864789012345678","fence":{"fence_id":"f","center_lat":91,"center_lon":0,"radius_m":5}}]}`,
		"zero radius":    `{"contract_version":"v1","config_version":"x","devices":[{"imei":"864789012345678","fence":{"fence_id":"f","center_lat":0,"center_lon":0,"radius_m":0}}]}`,
		"not json":       `{`,
	}
	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(payload)); !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("err = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestContentHashIgnoresMetadata(t *testing.T) {
	a := strings.Replace(validConfig, `"generated_at": "2026-12-01T10:00:00Z"`, `"generated_at": "2026-12-01T11:00:00Z"`, 1)
	b := validConfig
	sa, err := Parse([]byte(a))
	if err != nil {
		t.Fatal(err)
	}
	sb, err := Parse([]byte(b))
	if err != nil {
		t.Fatal(err)
	}
	if sa.ContentHash != sb.ContentHash {
		t.Fatal("generated_at changed the canonical content hash")
	}

	changed := strings.Replace(validConfig, `"radius_m": 500`, `"radius_m": 600`, 1)
	sc, err := Parse([]byte(changed))
	if err != nil {
		t.Fatal(err)
	}
	if sa.ContentHash == sc.ContentHash {
		t.Fatal("fence change did not alter the content hash")
	}
}

func TestNilSnapshotIsFailClosed(t *testing.T) {
	var s *Snapshot
	if s.Allowed("864789012345678") {
		t.Fatal("nil snapshot must reject")
	}
	if s.Count() != 0 {
		t.Fatal("nil snapshot count")
	}
}
