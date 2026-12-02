package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/androxxe/tracker2json/internal/backend"
)

const mockConfigPrefix = "sha256:mock-v1"

var (
	positionCount atomic.Int64
	eventCount    atomic.Int64
	eventTypes    sync.Map
)

func main() {
	addr := flag.String("addr", ":9000", "listen address")
	secret := flag.String("secret", os.Getenv("GPS_INGEST_SECRET"), "shared HMAC secret")
	imei := flag.String("imei", "864717003283581", "base IMEI to allow")
	devices := flag.Int("devices", 1, "number of consecutive IMEIs to allow")
	radius := flag.Float64("radius", 500, "fence radius in metres")
	centerLat := flag.Float64("center-lat", -6.2297, "fence center latitude")
	centerLon := flag.Float64("center-lon", 106.8290, "fence center longitude")
	flag.Parse()

	if *secret == "" {
		log.Fatal("mockreceiver: GPS_INGEST_SECRET or -secret is required")
	}
	allowed, err := deviceList(*imei, *devices, *centerLat, *centerLon, *radius)
	if err != nil {
		log.Fatalf("mockreceiver: %v", err)
	}
	configVersion := fmt.Sprintf("%s-%d-%g-%g-%g", mockConfigPrefix, len(allowed), *radius, *centerLat, *centerLon)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/gps/v1/positions", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r, *secret) {
			return
		}
		var payload struct {
			IMEI string `json:"imei"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		positionCount.Add(1)
		writeJSON(w, http.StatusOK, map[string]any{"error": false, "data": map[string]any{"duplicate": false}})
	})
	mux.HandleFunc("POST /api/gps/v1/events", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(w, r, *secret) {
			return
		}
		var payload struct {
			Type string `json:"type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		eventCount.Add(1)
		n, _ := eventTypes.LoadOrStore(payload.Type, new(atomic.Int64))
		n.(*atomic.Int64).Add(1)
		writeJSON(w, http.StatusOK, map[string]any{"error": false, "data": map[string]any{}})
	})
	mux.HandleFunc("GET /api/gps/v1/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == configVersion {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"contract_version": "v1",
			"config_version":   configVersion,
			"generated_at":     time.Now().UTC().Format(time.RFC3339),
			"devices":          allowed,
		})
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	srv := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var types []string
				eventTypes.Range(func(k, v any) bool {
					types = append(types, fmt.Sprintf("%s=%d", k, v.(*atomic.Int64).Load()))
					return true
				})
				log.Printf("positions=%d events=%d types=%v", positionCount.Load(), eventCount.Load(), types)
			}
		}
	}()

	go func() {
		log.Printf("mock receiver listening on %s", *addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("mockreceiver: %v", err)
		}
	}()

	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
	log.Printf("final: positions=%d events=%d", positionCount.Load(), eventCount.Load())
}

func authorized(w http.ResponseWriter, r *http.Request, secret string) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": true, "message": "read_body_failed"})
		return false
	}
	if err := backend.VerifyTimestampSignature(
		secret,
		r.Header.Get(backend.HeaderTimestamp),
		r.Header.Get(backend.HeaderSignature),
		body,
		time.Now(),
		backend.MaxClockSkew,
	); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": true, "message": "unauthorized"})
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func deviceList(base string, count int, centerLat, centerLon, radius float64) ([]any, error) {
	if count <= 0 {
		return nil, fmt.Errorf("devices must be positive")
	}
	if len(base) != 15 {
		return nil, fmt.Errorf("base IMEI must be 15 digits")
	}
	n, err := strconv.ParseInt(base, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("base IMEI must be digits")
	}
	out := make([]any, 0, count)
	for i := range count {
		imei := fmt.Sprintf("%015d", n+int64(i))
		if len(imei) != 15 {
			return nil, fmt.Errorf("IMEI range overflow")
		}
		out = append(out, map[string]any{
			"imei":       imei,
			"cluster_id": "mock-cluster",
			"fence": map[string]any{
				"fence_id":   "mock-fence",
				"center_lat": centerLat,
				"center_lon": centerLon,
				"radius_m":   radius,
			},
		})
	}
	return out, nil
}
