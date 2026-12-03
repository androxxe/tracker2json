package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"
)

// ContractVersion is the only config schema this gateway understands.
const ContractVersion = "v1"

// ErrInvalidConfig marks a config snapshot that must not be swapped in.
var ErrInvalidConfig = errors.New("config: invalid snapshot")

// Fence kinds supported by config v1.
const (
	FenceCircle  = "circle"
	FencePolygon = "polygon"
)

// Point is one polygon vertex.
type Point struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// Fence is the effective fence the backend resolved for a device.
// The gateway treats it as read-only geometry.
type Fence struct {
	FenceID   string  `json:"fence_id"`
	Type      string  `json:"type,omitempty"`
	CenterLat float64 `json:"center_lat,omitempty"`
	CenterLon float64 `json:"center_lon,omitempty"`
	RadiusM   float64 `json:"radius_m,omitempty"`
	Points    []Point `json:"points,omitempty"`
}

// Device is one allowlisted tracker.
type Device struct {
	IMEI      string `json:"imei"`
	ClusterID string `json:"cluster_id"`
	Fence     *Fence `json:"fence"`
}

// Config mirrors GET /api/gps/v1/config.
type Config struct {
	ContractVersion string    `json:"contract_version"`
	ConfigVersion   string    `json:"config_version"`
	GeneratedAt     time.Time `json:"generated_at"`
	Devices         []Device  `json:"devices"`
}

// Snapshot is the immutable runtime view of a validated config.
type Snapshot struct {
	ConfigVersion string
	ContentHash   string
	GeneratedAt   time.Time
	LoadedAt      time.Time
	devices       map[string]Device
}

// Parse validates and indexes a config payload.
func Parse(data []byte) (*Snapshot, error) {
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	if cfg.ContractVersion != ContractVersion {
		return nil, fmt.Errorf("%w: contract_version %q", ErrInvalidConfig, cfg.ContractVersion)
	}
	if cfg.ConfigVersion == "" || len(cfg.ConfigVersion) > 200 {
		return nil, fmt.Errorf("%w: config_version missing or too long", ErrInvalidConfig)
	}
	if len(cfg.Devices) > 200_000 {
		return nil, fmt.Errorf("%w: too many devices", ErrInvalidConfig)
	}

	devices := make(map[string]Device, len(cfg.Devices))
	for i, d := range cfg.Devices {
		if !validIMEI(d.IMEI) {
			return nil, fmt.Errorf("%w: devices[%d] has invalid IMEI", ErrInvalidConfig, i)
		}
		if _, exists := devices[d.IMEI]; exists {
			return nil, fmt.Errorf("%w: duplicate IMEI %s", ErrInvalidConfig, d.IMEI)
		}
		if len(d.ClusterID) > 128 {
			return nil, fmt.Errorf("%w: devices[%d] cluster_id too long", ErrInvalidConfig, i)
		}
		if d.Fence != nil {
			if err := validateFence(d.Fence); err != nil {
				return nil, fmt.Errorf("%w: IMEI %s: %v", ErrInvalidConfig, d.IMEI, err)
			}
		}
		devices[d.IMEI] = d
	}

	sum := sha256.Sum256(canonicalDevices(devices))
	return &Snapshot{
		ConfigVersion: cfg.ConfigVersion,
		ContentHash:   hex.EncodeToString(sum[:]),
		GeneratedAt:   cfg.GeneratedAt,
		devices:       devices,
	}, nil
}

// canonicalDevices hashes only the policy content the gateway acts on:
// IMEIs, cluster IDs, and fence geometry. Formatting and generated_at are
// metadata and must not make an unchanged config look like a conflict.
func canonicalDevices(devices map[string]Device) []byte {
	list := make([]Device, 0, len(devices))
	for _, d := range devices {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].IMEI < list[j].IMEI })
	data, _ := json.Marshal(list)
	return data
}

// Allowed reports whether the IMEI is in the allowlist.
func (s *Snapshot) Allowed(imei string) bool {
	if s == nil {
		return false
	}
	_, ok := s.devices[imei]
	return ok
}

// Device returns the allowlisted device.
func (s *Snapshot) Device(imei string) (Device, bool) {
	if s == nil {
		return Device{}, false
	}
	d, ok := s.devices[imei]
	return d, ok
}

// Count returns the number of allowlisted devices.
func (s *Snapshot) Count() int {
	if s == nil {
		return 0
	}
	return len(s.devices)
}

func validateFence(f *Fence) error {
	if f.FenceID == "" || len(f.FenceID) > 128 {
		return errors.New("fence_id missing or too long")
	}
	if f.Type == "" {
		// Compatibility with configs produced before fence type existed.
		f.Type = FenceCircle
	}

	switch f.Type {
	case FenceCircle:
		if len(f.Points) > 0 {
			return errors.New("circle fence must not carry points")
		}
		if math.IsNaN(f.CenterLat) || f.CenterLat < -90 || f.CenterLat > 90 {
			return errors.New("center_lat out of range")
		}
		if math.IsNaN(f.CenterLon) || f.CenterLon < -180 || f.CenterLon > 180 {
			return errors.New("center_lon out of range")
		}
		if math.IsNaN(f.RadiusM) || f.RadiusM <= 0 {
			return errors.New("radius_m must be positive")
		}
	case FencePolygon:
		if f.RadiusM != 0 || f.CenterLat != 0 || f.CenterLon != 0 {
			return errors.New("polygon fence must not carry circle fields")
		}
		if len(f.Points) < 3 || len(f.Points) > 200 {
			return fmt.Errorf("polygon needs 3-200 points, got %d", len(f.Points))
		}
		for i, p := range f.Points {
			if math.IsNaN(p.Lat) || p.Lat < -90 || p.Lat > 90 {
				return fmt.Errorf("points[%d].lat out of range", i)
			}
			if math.IsNaN(p.Lon) || p.Lon < -180 || p.Lon > 180 {
				return fmt.Errorf("points[%d].lon out of range", i)
			}
		}
	default:
		return fmt.Errorf("unknown fence type %q", f.Type)
	}
	return nil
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
