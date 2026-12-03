package server

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/androxxe/tracker2json/internal/capture"
	"github.com/androxxe/tracker2json/internal/command"
	"github.com/androxxe/tracker2json/internal/forward"
	"github.com/androxxe/tracker2json/internal/gt06"
	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/androxxe/tracker2json/internal/queue"
	"github.com/androxxe/tracker2json/internal/session"
	"github.com/androxxe/tracker2json/internal/store"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

const testIMEI = "864717003283581"

type fakeConfig struct {
	snap *store.Snapshot
}

func (f *fakeConfig) Snapshot() *store.Snapshot { return f.snap }

func testSnapshot(t *testing.T) *store.Snapshot {
	t.Helper()
	payload := `{
	  "contract_version":"v1",
	  "config_version":"sha256:test",
	  "generated_at":"2026-12-01T10:00:00Z",
	  "devices":[{
	    "imei":"` + testIMEI + `",
	    "cluster_id":"c1",
	    "fence":{"fence_id":"f1","center_lat":-6.2297,"center_lon":106.8290,"radius_m":500}
	  }]
	}`
	snap, err := store.Parse([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	snap.LoadedAt = time.Now()
	return snap
}

func testPolygonSnapshot(t *testing.T) *store.Snapshot {
	t.Helper()
	payload := `{
	  "contract_version":"v1",
	  "config_version":"sha256:poly",
	  "generated_at":"2026-12-01T10:00:00Z",
	  "devices":[{
	    "imei":"` + testIMEI + `",
	    "cluster_id":"c1",
	    "fence":{
	      "fence_id":"poly-1",
	      "type":"polygon",
	      "points":[
	        {"lat":-6.2280,"lon":106.8270},
	        {"lat":-6.2280,"lon":106.8310},
	        {"lat":-6.2320,"lon":106.8310},
	        {"lat":-6.2320,"lon":106.8270}
	      ]
	    }
	  }]
	}`
	snap, err := store.Parse([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	snap.LoadedAt = time.Now()
	return snap
}

type harness struct {
	srv     *Server
	addr    string
	posCh   chan forward.Position
	evtCh   chan forward.Event
	metrics *metrics.Metrics
	cmds    *command.Manager
	cfg     *fakeConfig
	cancel  context.CancelFunc
}

func startServer(t *testing.T, cfg *fakeConfig) *harness {
	return startServerWith(t, cfg, nil)
}

func startServerWith(t *testing.T, cfg *fakeConfig, configure func(*Options)) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())

	m := metrics.New()
	posCh := make(chan forward.Position, 16)
	evtCh := make(chan forward.Event, 16)
	positions := queue.New(16, 2, func(_ context.Context, p forward.Position) { posCh <- p }, nil)
	events := queue.New(16, 2, func(_ context.Context, e forward.Event) { evtCh <- e }, nil)
	positions.Start(ctx)
	events.Start(ctx)

	cmds := command.NewManager(10*time.Minute, 8, m, nil)
	opts := Options{
		Addr:      "127.0.0.1:0",
		Config:    cfg,
		Registry:  session.NewRegistry(),
		Commands:  cmds,
		Positions: positions,
		Events:    events,
		Metrics:   m,
		Timezone:  time.UTC,
	}
	if configure != nil {
		configure(&opts)
	}
	srv, err := New(opts)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := srv.Listen(); err != nil {
		cancel()
		t.Fatal(err)
	}
	go srv.Serve(ctx)

	h := &harness{srv: srv, addr: srv.Addr(), posCh: posCh, evtCh: evtCh, metrics: m, cmds: cmds, cfg: cfg, cancel: cancel}
	t.Cleanup(func() {
		cancel()
		shutdownCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		srv.Shutdown(shutdownCtx)
		positions.Wait()
		events.Wait()
	})
	return h
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func readFrame(t *testing.T, conn net.Conn) gt06.Frame {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	// A one-byte reader stops bufio from consuming the next frame, which
	// matters when a login ACK is followed immediately by a pending command.
	f, err := gt06.NewReader(oneByteReader{conn}).ReadFrame()
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	return f
}

type oneByteReader struct{ r io.Reader }

func (o oneByteReader) Read(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return o.r.Read(p)
}

func login(t *testing.T, conn net.Conn) {
	t.Helper()
	frame, err := gt06.BuildLogin(testIMEI, 9)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(frame); err != nil {
		t.Fatalf("write login: %v", err)
	}
	ack := readFrame(t, conn)
	if ack.Protocol != 0x01 || ack.Serial != 9 {
		t.Fatalf("login ack = %+v", ack)
	}
}

func TestLoginAckAndForwardPosition(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testSnapshot(t)})
	conn := dial(t, h.addr)
	login(t, conn)

	loc, err := gt06.BuildLocation(123, gt06.LocationInput{
		At:         time.Date(2026, 12, 1, 2, 14, 30, 0, time.UTC),
		Latitude:   -6.229745,
		Longitude:  106.829034,
		SpeedKMH:   0,
		Course:     0,
		GPSFix:     true,
		Satellites: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(loc); err != nil {
		t.Fatal(err)
	}
	ack := readFrame(t, conn)
	if ack.Protocol != 0x12 || ack.Serial != 123 {
		t.Fatalf("location ack = %+v", ack)
	}

	select {
	case p := <-h.posCh:
		if p.IMEI != testIMEI || p.MsgSerial != 123 {
			t.Fatalf("position = %+v", p)
		}
		if p.DeviceAt != "2026-12-01T02:14:30Z" {
			t.Errorf("device_at = %s", p.DeviceAt)
		}
		if p.Lat == nil || p.Lon == nil {
			t.Fatal("coordinates missing")
		}
		if p.Motion != "parked" || p.Ignition {
			t.Errorf("motion=%s ignition=%v", p.Motion, p.Ignition)
		}
		if p.ConfigVersion != "sha256:test" {
			t.Errorf("config_version = %s", p.ConfigVersion)
		}
		if p.Fence == nil || !p.Fence.Inside || p.Fence.FenceID != "f1" {
			t.Errorf("fence = %+v", p.Fence)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("position not forwarded")
	}
}

func TestUnknownIMEIRejected(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testSnapshot(t)})
	conn := dial(t, h.addr)

	frame, _ := gt06.BuildLogin("123456789012345", 1)
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err := gt06.NewReader(conn).ReadFrame()
	if err == nil {
		t.Fatal("unknown IMEI connection stayed open")
	}
	if got := testutil.ToFloat64(h.metrics.UnknownIMEI); got != 1 {
		t.Fatalf("unknown_imei_total = %v", got)
	}
}

func TestFailClosedWithoutConfig(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: nil})
	conn := dial(t, h.addr)

	frame, _ := gt06.BuildLogin(testIMEI, 1)
	conn.Write(frame)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := gt06.NewReader(conn).ReadFrame(); err == nil {
		t.Fatal("connection stayed open without config")
	}
	if got := testutil.ToFloat64(h.metrics.ConfigMissing); got != 1 {
		t.Fatalf("config_missing_total = %v", got)
	}
}

func TestDuplicateIMEIReplacesOldConnection(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testSnapshot(t)})

	first := dial(t, h.addr)
	login(t, first)

	second := dial(t, h.addr)
	login(t, second)

	// The old socket must be closed by the server.
	first.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := first.Read(make([]byte, 1)); err == nil {
		t.Fatal("old connection was not closed")
	}

	// The new socket still works.
	loc, _ := gt06.BuildLocation(2, gt06.LocationInput{
		At: time.Now(), Latitude: -6.2, Longitude: 106.8, GPSFix: true, Satellites: 5,
	})
	if _, err := second.Write(loc); err != nil {
		t.Fatal(err)
	}
	readFrame(t, second)
}

func TestPendingCommandDeliveredOnLogin(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testSnapshot(t)})
	if _, err := h.cmds.Enqueue(testIMEI, "DWXX#", "req-1"); err != nil {
		t.Fatal(err)
	}

	conn := dial(t, h.addr)
	login(t, conn)

	cmdFrame := readFrame(t, conn)
	if cmdFrame.Protocol != 0x80 {
		t.Fatalf("protocol = %02X", cmdFrame.Protocol)
	}
	if got := string(cmdFrame.Content[5 : 5+len("DWXX#")]); got != "DWXX#" {
		t.Fatalf("command text = %q", got)
	}
	// Deliver writes the frame before it updates the pending accounting; the
	// device can observe the frame first.
	deadline := time.Now().Add(time.Second)
	for h.cmds.Len() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("pending = %d", h.cmds.Len())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAlarmFrameProducesSOSEvent(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testSnapshot(t)})
	conn := dial(t, h.addr)
	login(t, conn)

	// Concox protocol example 5.3.1.21: SOS alarm.
	alarm := []byte{
		0x78, 0x78, 0x25, 0x16, 0x0B, 0x0B, 0x0F, 0x0E, 0x24, 0x1D, 0xCF, 0x02, 0x7A, 0xC8, 0x87,
		0x0C, 0x46, 0x57, 0xE6, 0x00, 0x14, 0x02, 0x09, 0x01, 0xCC, 0x00, 0x28, 0x7D, 0x00, 0x1F,
		0x72, 0x65, 0x06, 0x04, 0x01, 0x01, 0x00, 0x36, 0x56, 0xA4, 0x0D, 0x0A,
	}
	if _, err := conn.Write(alarm); err != nil {
		t.Fatal(err)
	}
	readFrame(t, conn)

	select {
	case e := <-h.evtCh:
		if e.Type != "sos_button" {
			t.Fatalf("event type = %s", e.Type)
		}
		if e.IMEI != testIMEI || e.EventID == "" {
			t.Fatalf("event = %+v", e)
		}
		if e.Lat == nil || e.Lon == nil {
			t.Fatal("event coordinates missing")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event not forwarded")
	}
}

func TestLastKnownIgnitionAndBattery(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testSnapshot(t)})
	conn := dial(t, h.addr)
	login(t, conn)

	// Status packet reports ACC high (bit 1).
	if _, err := conn.Write(gt06.BuildStatus(2, gt06.Status{Raw: 0x02, VoltageLevel: 4, GSMSignal: 3})); err != nil {
		t.Fatal(err)
	}
	readFrame(t, conn)

	// 0x94 heartbeat reports 12.59 V.
	if _, err := conn.Write([]byte{
		0x78, 0x78, 0x07, 0x94, 0x04, 0xEB, 0x00, 0x1C, 0x70, 0x5D, 0x0D, 0x0A,
	}); err != nil {
		t.Fatal(err)
	}
	readFrame(t, conn)

	// A routine 0x12 frame has no ACC field; the gateway must carry forward
	// the last known state instead of reporting false.
	loc, err := gt06.BuildLocation(3, gt06.LocationInput{
		At: time.Now(), Latitude: -6.2, Longitude: 106.8, SpeedKMH: 20,
		GPSFix: true, Satellites: 7,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(loc); err != nil {
		t.Fatal(err)
	}
	readFrame(t, conn)

	select {
	case p := <-h.posCh:
		if !p.Ignition {
			t.Fatal("ignition did not carry forward")
		}
		if p.BatteryV == nil || *p.BatteryV != 12.59 {
			t.Fatalf("battery_v = %v", p.BatteryV)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("position not forwarded")
	}
}

func TestHexCaptureRecordsFrames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "device.hexcap")
	w, err := capture.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	h := startServerWith(t, &fakeConfig{snap: testSnapshot(t)}, func(o *Options) {
		o.Capture = w
	})
	conn := dial(t, h.addr)
	login(t, conn)
	loc, err := gt06.BuildLocation(2, gt06.LocationInput{
		At: time.Now(), Latitude: -6.2, Longitude: 106.8, GPSFix: true, Satellites: 6,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(loc); err != nil {
		t.Fatal(err)
	}
	readFrame(t, conn)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, " RX 7878") {
		t.Fatalf("capture missing RX frame: %q", content)
	}
	if !strings.Contains(content, " TX 7878") {
		t.Fatalf("capture missing TX ACK: %q", content)
	}
}

func TestPolygonFenceInsideFlag(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testPolygonSnapshot(t)})
	conn := dial(t, h.addr)
	login(t, conn)

	tests := []struct {
		name   string
		serial uint16
		lat    float64
		lon    float64
		inside bool
	}{
		{"inside", 2, -6.2300, 106.8290, true},
		{"outside", 3, -6.2400, 106.8290, false},
		{"edge", 4, -6.2300, 106.8270, true},
	}
	for _, tt := range tests {
		loc, err := gt06.BuildLocation(tt.serial, gt06.LocationInput{
			At: time.Now(), Latitude: tt.lat, Longitude: tt.lon,
			GPSFix: true, Satellites: 8,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(loc); err != nil {
			t.Fatal(err)
		}
		readFrame(t, conn)

		select {
		case p := <-h.posCh:
			if p.Fence == nil || p.Fence.FenceID != "poly-1" {
				t.Fatalf("%s: fence = %+v", tt.name, p.Fence)
			}
			if p.Fence.Inside != tt.inside {
				t.Fatalf("%s: inside = %v, want %v", tt.name, p.Fence.Inside, tt.inside)
			}
			if p.Fence.DistanceM != nil {
				t.Fatalf("%s: polygon should omit distance", tt.name)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: position not forwarded", tt.name)
		}
	}
}

func TestDeviceFenceAlarmDoesNotEmitEvent(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testSnapshot(t)})
	conn := dial(t, h.addr)
	login(t, conn)

	// Device-side fence alarm: gateway still forwards the position fact, but
	// does not emit geofence events; the backend derives transitions.
	frame, err := gt06.BuildAlarm(2, gt06.AlarmInput{
		At:         time.Now(),
		Latitude:   -6.2399,
		Longitude:  106.8290,
		SpeedKMH:   10,
		GPSFix:     true,
		Satellites: 7,
		AlarmCode:  0x05,
		Voltage:    5,
		GSMSignal:  3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
	readFrame(t, conn)

	select {
	case <-h.posCh:
	case <-time.After(2 * time.Second):
		t.Fatal("position not forwarded")
	}

	select {
	case e := <-h.evtCh:
		t.Fatalf("unexpected geofence event: %+v", e)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestShutdownClosesPreLoginConnection(t *testing.T) {
	h := startServer(t, &fakeConfig{snap: testSnapshot(t)})
	conn := dial(t, h.addr) // connected but never sent login

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := h.srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("pre-login connection stayed open during shutdown")
	}
}

func TestSourceCIDRRejected(t *testing.T) {
	_, network, err := net.ParseCIDR("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	h := startServerWith(t, &fakeConfig{snap: testSnapshot(t)}, func(o *Options) {
		o.AllowedCIDRs = []*net.IPNet{network}
	})
	conn := dial(t, h.addr)
	frame, _ := gt06.BuildLogin(testIMEI, 1)
	if _, err := conn.Write(frame); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := gt06.NewReader(conn).ReadFrame(); err == nil {
		t.Fatal("login from outside the CIDR allowlist was accepted")
	}
	if got := testutil.ToFloat64(h.metrics.DeviceCIDRReject); got != 1 {
		t.Fatalf("device_cidr_rejected_total = %v", got)
	}
}

func TestMaxConnectionsRejected(t *testing.T) {
	h := startServerWith(t, &fakeConfig{snap: testSnapshot(t)}, func(o *Options) {
		o.MaxConns = 1
	})
	first := dial(t, h.addr)
	login(t, first)
	// Wait until the server has registered the first session, so the slot is
	// definitely held.
	deadline := time.Now().Add(time.Second)
	for h.srv.registry.Len() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("first session not registered")
		}
		time.Sleep(time.Millisecond)
	}

	second := dial(t, h.addr)
	second.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := second.Read(make([]byte, 1)); err == nil {
		t.Fatal("second connection was not rejected")
	}
	if got := testutil.ToFloat64(h.metrics.ConnectionsReject); got != 1 {
		t.Fatalf("connections_rejected_total = %v", got)
	}

	// A rejection must not leak the WaitGroup counter; Shutdown has to return
	// promptly even though the rejection path never spawned a handler.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := h.srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown after rejection: %v", err)
	}
}
