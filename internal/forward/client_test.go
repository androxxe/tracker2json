package forward

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/androxxe/tracker2json/internal/backend"
	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func newTestClient(t *testing.T, url string, attempts *[]time.Time) *Client {
	t.Helper()
	signer, err := backend.NewSigner("test-secret")
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(Options{
		BaseURL:     url,
		Signer:      signer,
		Metrics:     metrics.New(),
		RetryDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		Now:         func() time.Time { return time.Unix(1700000000, 0) },
		HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if attempts != nil {
				*attempts = append(*attempts, time.Now())
			}
			return http.DefaultTransport.RoundTrip(r)
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSendPositionSignsRequest(t *testing.T) {
	var gotSignature, gotTimestamp string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathPositions {
			t.Errorf("path = %s", r.URL.Path)
		}
		gotSignature = r.Header.Get(backend.HeaderSignature)
		gotTimestamp = r.Header.Get(backend.HeaderTimestamp)
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"error":false,"data":{}}`))
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, nil)
	lat, lon := -6.229745, 106.829034
	err := client.SendPosition(context.Background(), Position{
		ContractVersion: ContractVersion,
		IMEI:            "864789012345678",
		MsgSerial:       1234,
		DeviceAt:        "2026-12-01T02:14:30Z",
		ReceivedAt:      "2026-12-01T02:14:33Z",
		Lat:             &lat,
		Lon:             &lon,
		SpeedKMH:        0,
		Ignition:        false,
		GPSFix:          true,
		Satellites:      8,
		Motion:          "parked",
	})
	if err != nil {
		t.Fatalf("SendPosition: %v", err)
	}
	if gotTimestamp != "1700000000" {
		t.Fatalf("timestamp = %q", gotTimestamp)
	}
	signer, _ := backend.NewSigner("test-secret")
	if want := signer.Signature(1700000000, gotBody); gotSignature != want {
		t.Fatalf("signature = %s, want %s", gotSignature, want)
	}

	var decoded map[string]any
	if err := json.Unmarshal(gotBody, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["contract_version"] != "v1" || decoded["imei"] != "864789012345678" {
		t.Fatalf("payload = %v", decoded)
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	var calls atomic.Int32
	var attempts []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Write([]byte(`{"error":false}`))
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, &attempts)
	err := client.SendEvent(context.Background(), Event{
		ContractVersion: ContractVersion,
		EventID:         "evt-1",
		IMEI:            "864789012345678",
		Type:            "sos_button",
		OccurredAt:      "2026-12-01T02:14:35Z",
	})
	if err != nil {
		t.Fatalf("SendEvent: %v", err)
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want 3", calls.Load())
	}
	if got := testutil.ToFloat64(client.metrics.EventsTotal.WithLabelValues("sos_button")); got != 1 {
		t.Fatalf("events_total = %v", got)
	}
}

func TestNoRetryOn400(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, nil)
	err := client.SendEvent(context.Background(), Event{
		EventID:    "evt-2",
		IMEI:       "864789012345678",
		Type:       "tamper",
		OccurredAt: "2026-12-01T02:14:35Z",
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	if got := testutil.ToFloat64(client.metrics.ForwardFailed); got != 1 {
		t.Fatalf("forward_failed_total = %v", got)
	}
}

func TestBackendErrorEnvelopeIsFailure(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"error":true,"message":"nope"}`))
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL, nil)
	if err := client.SendPosition(context.Background(), Position{IMEI: "864789012345678"}); err == nil {
		t.Fatal("expected failure")
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestPositionFenceJSON(t *testing.T) {
	payload := Position{
		ContractVersion: ContractVersion,
		IMEI:            "864789012345678",
		Fence:           &Fence{FenceID: "poly-1", Inside: true},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	fence, ok := decoded["fence"].(map[string]any)
	if !ok {
		t.Fatalf("fence = %v", decoded["fence"])
	}
	if fence["inside"] != true || fence["fence_id"] != "poly-1" {
		t.Fatalf("fence = %v", fence)
	}
	if _, exists := fence["distance_m"]; exists {
		t.Fatalf("polygon distance should be omitted: %v", fence)
	}

	distance := 42.5
	payload.Fence = &Fence{FenceID: "circle-1", Inside: false, DistanceM: &distance}
	body, _ = json.Marshal(payload)
	if !strings.Contains(string(body), `"distance_m":42.5`) {
		t.Fatalf("circle distance missing: %s", body)
	}
}

func TestHMACBodyHexEncoding(t *testing.T) {
	// A short sanity check that the signed body is hex, not base64.
	signer, _ := backend.NewSigner("x")
	body := []byte{0x00, 0xFF}
	headers := signer.Headers(time.Unix(1, 0), body)
	if len(headers[backend.HeaderSignature]) != 64 {
		t.Fatalf("unexpected signature %q", headers[backend.HeaderSignature])
	}
	if hex.EncodeToString(body) != "00ff" {
		t.Fatal("test assumption broken")
	}
}
