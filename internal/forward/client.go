package forward

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/androxxe/tracker2json/internal/backend"
	"github.com/androxxe/tracker2json/internal/metrics"
)

// ContractVersion is sent on every payload.
const ContractVersion = "v1"

const (
	pathPositions = "/api/gps/v1/positions"
	pathEvents    = "/api/gps/v1/events"

	maxResponseBytes = 64 << 10
)

// Fence is the geometry fact attached to a position. Distance is omitted for
// polygons because v1 only requires the inside fact.
type Fence struct {
	FenceID   string   `json:"fence_id"`
	Inside    bool     `json:"inside"`
	DistanceM *float64 `json:"distance_m,omitempty"`
}

// Position mirrors POST /api/gps/v1/positions.
type Position struct {
	ContractVersion string   `json:"contract_version"`
	IMEI            string   `json:"imei"`
	MsgSerial       uint16   `json:"msg_serial"`
	DeviceAt        string   `json:"device_at"`
	ReceivedAt      string   `json:"received_at"`
	Lat             *float64 `json:"lat"`
	Lon             *float64 `json:"lon"`
	SpeedKMH        int      `json:"speed_kmh"`
	Heading         *int     `json:"heading"`
	Ignition        bool     `json:"ignition"`
	BatteryV        *float64 `json:"battery_v,omitempty"`
	GPSFix          bool     `json:"gps_fix"`
	Satellites      int      `json:"satellites"`
	TripID          *string  `json:"trip_id"`
	Motion          string   `json:"motion"`
	Fence           *Fence   `json:"fence"`
	ConfigVersion   string   `json:"config_version,omitempty"`
}

// Event mirrors POST /api/gps/v1/events.
type Event struct {
	ContractVersion string         `json:"contract_version"`
	EventID         string         `json:"event_id"`
	IMEI            string         `json:"imei"`
	Type            string         `json:"type"`
	OccurredAt      string         `json:"occurred_at"`
	Lat             *float64       `json:"lat"`
	Lon             *float64       `json:"lon"`
	FenceID         *string        `json:"fence_id"`
	Payload         map[string]any `json:"payload,omitempty"`
}

type envelope struct {
	Error   bool            `json:"error"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type requestError struct {
	status    int
	retryable bool
	err       error
}

func (e *requestError) Error() string { return e.err.Error() }
func (e *requestError) Unwrap() error { return e.err }

// Options configures the backend client.
type Options struct {
	BaseURL     string
	Signer      *backend.Signer
	HTTPClient  *http.Client
	Metrics     *metrics.Metrics
	Logger      *slog.Logger
	Now         func() time.Time
	RetryDelays []time.Duration
}

// Client posts positions and events one payload per request (ADR 002).
type Client struct {
	baseURL     string
	signer      *backend.Signer
	http        *http.Client
	metrics     *metrics.Metrics
	log         *slog.Logger
	now         func() time.Time
	retryDelays []time.Duration
}

// NewClient validates the backend base URL and defaults.
func NewClient(opts Options) (*Client, error) {
	u, err := url.Parse(opts.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("forward: invalid backend URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("forward: backend URL must be http(s)")
	}
	if u.Host == "" {
		return nil, fmt.Errorf("forward: backend URL has no host")
	}
	if opts.Signer == nil {
		return nil, errors.New("forward: signer is required")
	}
	if opts.Metrics == nil {
		return nil, errors.New("forward: metrics is required")
	}

	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	// Never follow redirects: a 30x from a misconfigured or compromised
	// backend must not receive the HMAC headers and body at another host.
	if httpClient.CheckRedirect == nil {
		clone := *httpClient
		clone.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		httpClient = &clone
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	delays := opts.RetryDelays
	if delays == nil {
		delays = []time.Duration{time.Second, 5 * time.Second, 30 * time.Second}
	}

	return &Client{
		baseURL:     strings.TrimRight(opts.BaseURL, "/"),
		signer:      opts.Signer,
		http:        httpClient,
		metrics:     opts.Metrics,
		log:         logger,
		now:         now,
		retryDelays: delays,
	}, nil
}

// SendPosition forwards one position, retrying the contract's three times.
func (c *Client) SendPosition(ctx context.Context, p Position) error {
	if err := c.post(ctx, pathPositions, p); err != nil {
		if ctx.Err() == nil {
			c.metrics.ForwardFailed.Inc()
		}
		return err
	}
	c.metrics.PositionsTotal.Inc()
	return nil
}

// SendEvent forwards one event, retrying the contract's three times.
func (c *Client) SendEvent(ctx context.Context, e Event) error {
	if e.Type == "" {
		return errors.New("forward: empty event type")
	}
	if err := c.post(ctx, pathEvents, e); err != nil {
		if ctx.Err() == nil {
			c.metrics.ForwardFailed.Inc()
		}
		return err
	}
	c.metrics.EventsTotal.WithLabelValues(e.Type).Inc()
	return nil
}

func (c *Client) post(ctx context.Context, path string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("forward: marshal: %w", err)
	}

	var lastErr error
	// The first pass is the initial attempt; each retry delay adds one retry,
	// so the default slice means three retries after the first failure.
	for attempt := 0; attempt <= len(c.retryDelays); attempt++ {
		if attempt > 0 {
			if err := sleep(ctx, c.retryDelays[attempt-1]); err != nil {
				return err
			}
		}
		lastErr = c.once(ctx, path, body)
		if lastErr == nil {
			return nil
		}
		var re *requestError
		if errors.As(lastErr, &re) && !re.retryable {
			break
		}
		if ctx.Err() != nil {
			break
		}
	}
	return lastErr
}

func (c *Client) once(ctx context.Context, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("forward: request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range c.signer.Headers(c.now(), body) {
		req.Header.Set(k, v)
	}

	start := time.Now()
	resp, err := c.http.Do(req)
	c.metrics.BackendDuration.WithLabelValues(path).Observe(time.Since(start).Seconds())
	if err != nil {
		c.metrics.BackendRequests.WithLabelValues(path, "network_error").Inc()
		return &requestError{retryable: true, err: fmt.Errorf("forward: post %s: %w", path, err)}
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if readErr != nil {
		c.metrics.BackendRequests.WithLabelValues(path, "body_error").Inc()
		return &requestError{retryable: true, err: fmt.Errorf("forward: read %s response: %w", path, readErr)}
	}

	result := fmt.Sprintf("http_%d", resp.StatusCode)
	c.metrics.BackendRequests.WithLabelValues(path, result).Inc()

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		var env envelope
		if len(respBody) > 0 && json.Unmarshal(respBody, &env) == nil && env.Error {
			return &requestError{
				status:    resp.StatusCode,
				retryable: false,
				err:       fmt.Errorf("forward: backend error: %s", env.Message),
			}
		}
		return nil
	case resp.StatusCode == http.StatusNotFound:
		c.metrics.UnknownIMEI.Inc()
		return &requestError{status: resp.StatusCode, retryable: false,
			err: fmt.Errorf("forward: backend returned 404")}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		c.metrics.BackendAuthFailed.Inc()
		return &requestError{status: resp.StatusCode, retryable: false,
			err: fmt.Errorf("forward: backend rejected HMAC with %d", resp.StatusCode)}
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout ||
		resp.StatusCode >= 500:
		return &requestError{status: resp.StatusCode, retryable: true,
			err: fmt.Errorf("forward: backend returned %d", resp.StatusCode)}
	default:
		return &requestError{status: resp.StatusCode, retryable: false,
			err: fmt.Errorf("forward: backend returned %d", resp.StatusCode)}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
