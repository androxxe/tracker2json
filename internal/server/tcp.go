package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/androxxe/tracker2json/internal/capture"
	"github.com/androxxe/tracker2json/internal/command"
	"github.com/androxxe/tracker2json/internal/forward"
	"github.com/androxxe/tracker2json/internal/geo"
	"github.com/androxxe/tracker2json/internal/gt06"
	"github.com/androxxe/tracker2json/internal/id"
	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/androxxe/tracker2json/internal/queue"
	"github.com/androxxe/tracker2json/internal/session"
	"github.com/androxxe/tracker2json/internal/store"
)

// ConfigProvider is the read-only config surface the listener needs.
type ConfigProvider interface {
	Snapshot() *store.Snapshot
}

// Options configures the GT06 TCP listener.
type Options struct {
	Addr         string
	Config       ConfigProvider
	Registry     *session.Registry
	Commands     *command.Manager
	Positions    *queue.Queue[forward.Position]
	Events       *queue.Queue[forward.Event]
	Metrics      *metrics.Metrics
	Logger       *slog.Logger
	Timezone     *time.Location
	IdleTimeout  time.Duration
	MaxConns     int
	AllowedCIDRs []*net.IPNet
	Capture      *capture.Writer
}

const loginTimeout = 60 * time.Second

// Server terminates device TCP connections.
type Server struct {
	addr         string
	cfg          ConfigProvider
	registry     *session.Registry
	commands     *command.Manager
	positions    *queue.Queue[forward.Position]
	events       *queue.Queue[forward.Event]
	metrics      *metrics.Metrics
	log          *slog.Logger
	tz           *time.Location
	idleTimeout  time.Duration
	allowedCIDRs []*net.IPNet
	capture      *capture.Writer

	ln    net.Listener
	ready atomic.Bool
	wg    sync.WaitGroup
	once  sync.Once
	slots chan struct{}

	connMu  sync.Mutex
	conns   map[net.Conn]struct{}
	closing bool
}

// New validates and builds the listener.
func New(opts Options) (*Server, error) {
	if opts.Config == nil {
		return nil, errors.New("server: config provider is required")
	}
	if opts.Registry == nil {
		return nil, errors.New("server: registry is required")
	}
	if opts.Commands == nil {
		return nil, errors.New("server: command manager is required")
	}
	if opts.Positions == nil || opts.Events == nil {
		return nil, errors.New("server: position and event queues are required")
	}
	if opts.Metrics == nil {
		return nil, errors.New("server: metrics is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	tz := opts.Timezone
	if tz == nil {
		tz = time.UTC
	}
	idle := opts.IdleTimeout
	if idle <= 0 {
		idle = 10 * time.Minute
	}
	maxConns := opts.MaxConns
	if maxConns <= 0 {
		maxConns = 10_000
	}
	addr := opts.Addr
	if addr == "" {
		addr = ":5023"
	}
	return &Server{
		addr:         addr,
		cfg:          opts.Config,
		registry:     opts.Registry,
		commands:     opts.Commands,
		positions:    opts.Positions,
		events:       opts.Events,
		metrics:      opts.Metrics,
		log:          logger,
		tz:           tz,
		idleTimeout:  idle,
		allowedCIDRs: opts.AllowedCIDRs,
		capture:      opts.Capture,
		conns:        make(map[net.Conn]struct{}),
		slots:        make(chan struct{}, maxConns),
	}, nil
}

// Listen binds the TCP port. Call Serve afterwards.
func (s *Server) Listen() error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("server: listen: %w", err)
	}
	s.ln = ln
	s.ready.Store(true)
	s.log.Info("gt06 listener started", "addr", ln.Addr().String())
	return nil
}

// Addr returns the bound address, useful when port 0 was requested.
func (s *Server) Addr() string {
	if s.ln == nil {
		return s.addr
	}
	return s.ln.Addr().String()
}

// Ready reports whether the listener is accepting connections.
func (s *Server) Ready() bool { return s.ready.Load() }

// Serve accepts connections until the context is cancelled or the listener
// fails.
func (s *Server) Serve(ctx context.Context) error {
	if s.ln == nil {
		return errors.New("server: Listen must be called first")
	}
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Temporary() {
				s.log.Warn("temporary accept error", "error", err)
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return fmt.Errorf("server: accept: %w", err)
		}
		select {
		case s.slots <- struct{}{}:
		default:
			s.metrics.ConnectionsReject.Inc()
			s.log.Warn("connection rejected: limit reached", "remote", conn.RemoteAddr().String())
			_ = conn.Close()
			continue
		}
		if !s.trackConn(conn) {
			<-s.slots
			_ = conn.Close()
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() { <-s.slots }()
			defer s.untrackConn(conn)
			s.handleConn(ctx, conn)
		}()
	}
}

// Shutdown stops accepting, closes device sockets, and waits for handlers.
func (s *Server) Shutdown(ctx context.Context) error {
	s.once.Do(func() {
		s.ready.Store(false)
		if s.ln != nil {
			_ = s.ln.Close()
		}
		_ = s.registry.CloseAll()
		s.closeAllConns()
		s.metrics.ConnectionsActive.Set(0)
	})

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	reader := gt06.NewReader(conn)
	var peer *session.Peer

	defer func() {
		if peer != nil {
			if s.registry.Remove(peer) && s.ready.Load() {
				s.metrics.ConnectionsActive.Set(float64(s.registry.Len()))
			}
		}
	}()

	for {
		timeout := s.idleTimeout
		if peer == nil {
			// An unauthenticated socket must not hold a slot for the full
			// idle timeout.
			timeout = loginTimeout
		}
		if err := conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return
		}
		frame, err := reader.ReadFrame()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && ctx.Err() == nil {
				s.log.Debug("frame read failed", "remote", conn.RemoteAddr().String(), "error", err)
			}
			return
		}

		s.metrics.FramesTotal.WithLabelValues(fmt.Sprintf("%02x", frame.Protocol)).Inc()
		s.captureFrame("RX", frame.Raw)
		msg, decodeErr := gt06.Decode(frame, s.tz)
		if decodeErr != nil {
			s.metrics.DecodeErrors.Inc()
			s.log.Debug("frame decode failed", "protocol", frame.Protocol, "error", decodeErr)
			if peer != nil {
				_ = s.sendAck(peer, frame)
			}
			continue
		}

		if msg.Kind == gt06.KindLogin {
			peer = s.handleLogin(ctx, conn, frame, msg, peer)
			if peer == nil {
				return
			}
			continue
		}

		if peer == nil {
			// A device must log in before any other frame.
			return
		}

		// Revocation must take effect for live sessions too, not only at
		// login. A removed/blocked IMEI stops reporting on its next frame.
		snap := s.cfg.Snapshot()
		if snap == nil {
			s.metrics.ConfigMissing.Inc()
			return
		}
		if !snap.Allowed(peer.IMEI) {
			s.metrics.UnknownIMEI.Inc()
			s.log.Debug("session revoked by config", "imei", peer.IMEI)
			return
		}

		// ACK every valid frame before doing any slower work, so the device
		// stops retransmitting even if a downstream queue is saturated.
		if err := s.sendAck(peer, frame); err != nil {
			return
		}
		s.handleMessage(ctx, peer, frame, msg)
	}
}

func (s *Server) handleLogin(
	ctx context.Context,
	conn net.Conn,
	frame gt06.Frame,
	msg gt06.Message,
	peer *session.Peer,
) *session.Peer {
	if !s.ready.Load() {
		return nil
	}
	if !s.sourceAllowed(conn.RemoteAddr()) {
		s.metrics.DeviceCIDRReject.Inc()
		s.log.Warn("login rejected: source CIDR", "remote", conn.RemoteAddr().String())
		return nil
	}
	snap := s.cfg.Snapshot()
	if snap == nil {
		s.metrics.ConfigMissing.Inc()
		s.log.Warn("login rejected: no config (fail-closed)")
		return nil
	}
	if !snap.Allowed(msg.IMEI) {
		s.metrics.UnknownIMEI.Inc()
		s.log.Debug("login rejected: unknown IMEI", "imei", msg.IMEI)
		return nil
	}

	// Duplicate login on the same connection (device retransmission).
	if peer != nil && peer.IMEI == msg.IMEI {
		if err := s.sendAck(peer, frame); err != nil {
			return nil
		}
		return peer
	}

	if err := s.writeAck(conn, frame); err != nil {
		return nil
	}

	if peer != nil {
		// The same TCP connection re-logged in as a different device.
		s.registry.Remove(peer)
	}

	newPeer := session.NewPeer(msg.IMEI, conn)
	if old := s.registry.Register(newPeer); old != nil {
		s.metrics.DuplicateIMEI.Inc()
		s.log.Warn("duplicate IMEI login; replacing old session",
			"old_remote", old.RemoteAddr(), "new_remote", conn.RemoteAddr().String())
		_ = old.Close()
		s.log.Debug("duplicate IMEI replaced", "imei", msg.IMEI)
	}
	if s.ready.Load() {
		s.metrics.ConnectionsActive.Set(float64(s.registry.Len()))
	}
	s.log.Debug("device logged in", "imei", msg.IMEI, "remote", conn.RemoteAddr().String())

	s.commands.Deliver(msg.IMEI, func(text string) error {
		cmdFrame, err := gt06.BuildCommand(newPeer.NextSerial(), text)
		if err != nil {
			return err
		}
		if err := newPeer.Send(cmdFrame); err != nil {
			return err
		}
		s.captureFrame("TX", cmdFrame)
		s.metrics.CommandsSent.Inc()
		return nil
	})
	return newPeer
}

func (s *Server) handleMessage(ctx context.Context, peer *session.Peer, frame gt06.Frame, msg gt06.Message) {
	switch msg.Kind {
	case gt06.KindLocation:
		loc := msg.Location
		if loc == nil {
			return
		}
		if loc.IgnitionKnown {
			peer.SetIgnition(loc.Ignition)
		} else if last, ok := peer.LastIgnition(); ok {
			loc.Ignition = last
			loc.IgnitionKnown = true
		}
		s.enqueuePosition(ctx, peer, frame.Serial, loc)
		if loc.Alarm != gt06.AlarmNone {
			s.enqueueEvent(ctx, peer.IMEI, msg, loc.Alarm, loc.At, loc.Latitude, loc.Longitude)
		}
	case gt06.KindStatus:
		if msg.Status != nil {
			peer.SetIgnition(msg.Status.Ignition)
			if msg.Status.Alarm != gt06.AlarmNone {
				s.enqueueEvent(ctx, peer.IMEI, msg, msg.Status.Alarm, time.Now().UTC(), nil, nil)
			}
		}
	case gt06.KindHeartbeat:
		if msg.PowerVoltage != nil {
			peer.SetBatteryV(*msg.PowerVoltage)
		}
	case gt06.KindCommandReply:
		if msg.CommandReply != "" {
			s.log.Debug("device command reply", "imei", peer.IMEI, "reply", msg.CommandReply)
		}
	case gt06.KindUnknown:
		s.metrics.UnknownPacket.Inc()
	}
}

func (s *Server) enqueuePosition(ctx context.Context, peer *session.Peer, serial uint16, loc *gt06.Location) {
	snap := s.cfg.Snapshot()
	if snap == nil {
		s.metrics.ConfigMissing.Inc()
		return
	}

	device, _ := snap.Device(peer.IMEI)
	received := time.Now().UTC()
	p := forward.Position{
		ContractVersion: forward.ContractVersion,
		IMEI:            peer.IMEI,
		MsgSerial:       serial,
		DeviceAt:        loc.At.UTC().Format(time.RFC3339),
		ReceivedAt:      received.Format(time.RFC3339),
		Lat:             loc.Latitude,
		Lon:             loc.Longitude,
		SpeedKMH:        loc.SpeedKMH,
		Heading:         loc.Heading,
		Ignition:        loc.Ignition,
		GPSFix:          loc.GPSFix,
		Satellites:      loc.Satellites,
		Motion:          motion(loc.SpeedKMH),
		ConfigVersion:   snap.ConfigVersion,
	}
	if v, ok := peer.LastBatteryV(); ok {
		p.BatteryV = &v
	}

	if device.Fence != nil && loc.Latitude != nil && loc.Longitude != nil {
		switch device.Fence.Type {
		case store.FenceCircle:
			fact := geo.Evaluate(
				device.Fence.CenterLat, device.Fence.CenterLon, device.Fence.RadiusM,
				*loc.Latitude, *loc.Longitude,
			)
			distance := fact.DistanceM
			p.Fence = &forward.Fence{
				FenceID:   device.Fence.FenceID,
				Inside:    fact.Inside,
				DistanceM: &distance,
			}
		case store.FencePolygon:
			points := make([]geo.Point, 0, len(device.Fence.Points))
			for _, point := range device.Fence.Points {
				points = append(points, geo.Point{Lat: point.Lat, Lon: point.Lon})
			}
			p.Fence = &forward.Fence{
				FenceID: device.Fence.FenceID,
				Inside:  geo.PointInPolygon(points, *loc.Latitude, *loc.Longitude),
			}
		}
	}

	s.positions.Enqueue(ctx, p)
}

func (s *Server) enqueueEvent(ctx context.Context, imei string, msg gt06.Message, alarm gt06.Alarm, at time.Time,
	lat, lon *float64) {
	eventType := eventType(alarm)
	if eventType == "" {
		return
	}
	eventID, err := id.NewUUID()
	if err != nil {
		s.log.Warn("event id generation failed", "error", err)
		return
	}

	event := forward.Event{
		ContractVersion: forward.ContractVersion,
		EventID:         eventID,
		IMEI:            imei,
		Type:            eventType,
		OccurredAt:      at.UTC().Format(time.RFC3339),
		Lat:             lat,
		Lon:             lon,
	}

	if msg.Status != nil {
		event.Payload = map[string]any{"alarm_code": int(msg.Status.AlarmCode)}
	}

	s.events.Enqueue(ctx, event)
}

func eventType(a gt06.Alarm) string {
	switch a {
	case gt06.AlarmSOS:
		return "sos_button"
	case gt06.AlarmTamper:
		return "tamper"
	case gt06.AlarmLowBattery:
		return "low_battery"
	default:
		// Geofence transitions are derived by the backend from fence.inside
		// on the position stream (ADR 003: gateway reports facts, backend
		// decides). Device-side fence alarms are not a v0.1 event source.
		return ""
	}
}

func motion(speed int) string {
	if speed == 0 {
		return "parked"
	}
	return "moving"
}

func writeRaw(conn net.Conn, frame []byte) error {
	if err := conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	_, err := conn.Write(frame)
	return err
}

func (s *Server) captureFrame(direction string, frame []byte) {
	if s.capture != nil {
		s.capture.Record(direction, frame)
	}
}

func (s *Server) sendAck(peer *session.Peer, frame gt06.Frame) error {
	ack := gt06.BuildAck(frame.Protocol, frame.Serial)
	s.captureFrame("TX", ack)
	return peer.Send(ack)
}

func (s *Server) writeAck(conn net.Conn, frame gt06.Frame) error {
	ack := gt06.BuildAck(frame.Protocol, frame.Serial)
	s.captureFrame("TX", ack)
	return writeRaw(conn, ack)
}

func (s *Server) trackConn(conn net.Conn) bool {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	if s.closing {
		return false
	}
	s.conns[conn] = struct{}{}
	return true
}

func (s *Server) untrackConn(conn net.Conn) {
	s.connMu.Lock()
	delete(s.conns, conn)
	s.connMu.Unlock()
}

func (s *Server) sourceAllowed(addr net.Addr) bool {
	if len(s.allowedCIDRs) == 0 {
		return true
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, network := range s.allowedCIDRs {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func (s *Server) closeAllConns() {
	s.connMu.Lock()
	s.closing = true
	conns := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		conns = append(conns, conn)
	}
	s.conns = make(map[net.Conn]struct{})
	s.connMu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}
