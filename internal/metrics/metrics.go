package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics owns the gateway's Prometheus registry. Names required by
// docs/contract-v1.md keep their exact wire names.
type Metrics struct {
	Registry *prometheus.Registry

	ConnectionsActive prometheus.Gauge
	PositionsTotal    prometheus.Counter
	EventsTotal       *prometheus.CounterVec
	ForwardFailed     prometheus.Counter
	UnknownIMEI       prometheus.Counter
	DuplicateIMEI     prometheus.Counter
	UnknownPacket     prometheus.Counter
	DeviceCIDRReject  prometheus.Counter
	ConnectionsReject prometheus.Counter
	ConfigStale       prometheus.Counter
	ConfigMissing     prometheus.Counter
	CommandPending    prometheus.Gauge
	CommandExpired    prometheus.Counter
	CommandDropped    prometheus.Counter

	FramesTotal       *prometheus.CounterVec
	DecodeErrors      prometheus.Counter
	QueueDropped      *prometheus.CounterVec
	BackendRequests   *prometheus.CounterVec
	BackendDuration   *prometheus.HistogramVec
	BackendAuthFailed prometheus.Counter
	ConfigReloads     *prometheus.CounterVec
	CommandsReceived  prometheus.Counter
	CommandsSent      prometheus.Counter
	BuildInfo         *prometheus.GaugeVec
}

// New builds an isolated registry so tests do not touch global state.
func New() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	m := &Metrics{
		Registry: reg,
		ConnectionsActive: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "connections_active",
			Help: "Active device connections.",
		}),
		PositionsTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "positions_total",
			Help: "Positions successfully forwarded to the backend.",
		}),
		EventsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "events_total",
			Help: "Events successfully forwarded to the backend, by type.",
		}, []string{"type"}),
		ForwardFailed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "forward_failed_total",
			Help: "Positions or events that could not be forwarded after retries.",
		}),
		UnknownIMEI: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "unknown_imei_total",
			Help: "Frames rejected because the IMEI is not allowlisted.",
		}),
		UnknownPacket: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "unknown_packet_total",
			Help: "Frames with an unsupported protocol number.",
		}),
		DuplicateIMEI: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "duplicate_imei_total",
			Help: "Logins that replaced an existing session for the same IMEI.",
		}),
		DeviceCIDRReject: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "device_cidr_rejected_total",
			Help: "Device logins rejected by the configured source CIDR allowlist.",
		}),
		ConnectionsReject: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "connections_rejected_total",
			Help: "TCP connections rejected because the connection limit was reached.",
		}),
		ConfigStale: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "config_stale_total",
			Help: "Poll cycles where the active config was older than the stale threshold.",
		}),
		ConfigMissing: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "config_missing_total",
			Help: "Frames rejected because no config is available (fail-closed).",
		}),
		CommandPending: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "command_pending",
			Help: "Commands waiting for a device reconnect.",
		}),
		CommandExpired: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "command_expired_total",
			Help: "Commands dropped after their time-to-live elapsed.",
		}),
		CommandDropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "command_dropped_total",
			Help: "Commands dropped because the per-device pending bound was exceeded.",
		}),
		FramesTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "frames_total",
			Help: "Valid frames received, by protocol number.",
		}, []string{"protocol"}),
		DecodeErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "decode_errors_total",
			Help: "Frames with a valid checksum that failed payload decoding.",
		}),
		QueueDropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "queue_dropped_total",
			Help: "Jobs dropped because a bounded worker queue was full.",
		}, []string{"queue"}),
		BackendRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "backend_requests_total",
			Help: "Backend requests by path and result.",
		}, []string{"path", "result"}),
		BackendDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "backend_request_duration_seconds",
			Help:    "Backend request latency by path.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
		}, []string{"path"}),
		BackendAuthFailed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "backend_auth_failed_total",
			Help: "Backend requests rejected with 401 or 403.",
		}),
		ConfigReloads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "config_reload_total",
			Help: "Config reload attempts by result.",
		}, []string{"result"}),
		CommandsReceived: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "commands_received_total",
			Help: "Command API requests accepted.",
		}),
		CommandsSent: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "commands_sent_total",
			Help: "Command frames written to a device.",
		}),
		BuildInfo: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "tracker2json_build_info",
			Help: "Build and contract version information.",
		}, []string{"version", "contract_version"}),
	}

	reg.MustRegister(
		m.ConnectionsActive,
		m.PositionsTotal,
		m.EventsTotal,
		m.ForwardFailed,
		m.UnknownIMEI,
		m.DuplicateIMEI,
		m.UnknownPacket,
		m.DeviceCIDRReject,
		m.ConnectionsReject,
		m.ConfigStale,
		m.ConfigMissing,
		m.CommandPending,
		m.CommandExpired,
		m.CommandDropped,
		m.FramesTotal,
		m.DecodeErrors,
		m.QueueDropped,
		m.BackendRequests,
		m.BackendDuration,
		m.BackendAuthFailed,
		m.ConfigReloads,
		m.CommandsReceived,
		m.CommandsSent,
		m.BuildInfo,
	)
	return m
}

// Handler serves the registry in Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}
