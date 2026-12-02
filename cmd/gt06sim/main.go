package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/androxxe/tracker2json/internal/gt06"
)

type stats struct {
	connected atomic.Int64
	sent      atomic.Int64
	acks      atomic.Int64
	errors    atomic.Int64
}

func main() {
	var (
		addr           = flag.String("addr", "127.0.0.1:5023", "gateway TCP address")
		imei           = flag.String("imei", "864717003283581", "base IMEI (incremented per connection)")
		conns          = flag.Int("conns", 1, "number of concurrent device connections")
		interval       = flag.Duration("interval", 30*time.Second, "position upload interval")
		duration       = flag.Duration("duration", 0, "run duration (0 = until interrupted)")
		reconnectEvery = flag.Duration("reconnect-every", 0, "force a reconnect every interval (0 = never)")
		lat            = flag.Float64("lat", -6.229745, "starting latitude")
		lon            = flag.Float64("lon", 106.829034, "starting longitude")
		step           = flag.Float64("step", 0.00005, "latitude drift per position")
		speed          = flag.Int("speed", 20, "reported speed in km/h")
		alarm          = flag.String("alarm", "", "send one alarm frame after the first position: sos|tamper|low_battery|geofence_enter|geofence_exit")
	)
	flag.Parse()

	alarmCode, err := alarmCodeFor(*alarm)
	if err != nil {
		fmt.Fprintf(os.Stderr, "alarm: %v\n", err)
		os.Exit(2)
	}

	if *conns <= 0 {
		fmt.Fprintln(os.Stderr, "conns must be positive")
		os.Exit(2)
	}
	if *interval <= 0 {
		fmt.Fprintln(os.Stderr, "interval must be positive")
		os.Exit(2)
	}
	if *reconnectEvery < 0 {
		fmt.Fprintln(os.Stderr, "reconnect-every must not be negative")
		os.Exit(2)
	}
	if _, err := parseIMEI(*imei); err != nil {
		fmt.Fprintf(os.Stderr, "imei: %v\n", err)
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}

	st := &stats{}
	var wg sync.WaitGroup
	for i := range *conns {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			deviceIMEI, err := incrementIMEI(*imei, index)
			if err != nil {
				st.errors.Add(1)
				return
			}
			// Stagger connection attempts so 1,000 sockets do not open on the
			// same millisecond.
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Duration(rand.Int64N(int64(500 * time.Millisecond)))):
			}
			runDevice(ctx, *addr, deviceIMEI, *interval, *lat, *lon, *step, *speed, *reconnectEvery, alarmCode, st)
		}(i)
	}

	reportDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-reportDone:
				return
			case <-ticker.C:
				fmt.Printf("connected=%d sent=%d acks=%d errors=%d\n",
					st.connected.Load(), st.sent.Load(), st.acks.Load(), st.errors.Load())
			}
		}
	}()

	wg.Wait()
	close(reportDone)
	fmt.Printf("final: sent=%d acks=%d errors=%d\n", st.sent.Load(), st.acks.Load(), st.errors.Load())
}

func runDevice(ctx context.Context, addr, imei string, interval time.Duration,
	startLat, startLon, step float64, speed int, reconnectEvery time.Duration, alarm byte, st *stats) {
	for ctx.Err() == nil {
		if !runSession(ctx, addr, imei, interval, startLat, startLon, step, speed, reconnectEvery, alarm, st) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// runSession returns true when the session ended cleanly at context cancel.
func runSession(ctx context.Context, addr, imei string, interval time.Duration,
	startLat, startLon, step float64, speed int, reconnectEvery time.Duration, alarm byte, st *stats) bool {
	conn, err := dialWithContext(ctx, addr)
	if err != nil {
		st.errors.Add(1)
		return false
	}
	defer conn.Close()
	st.connected.Add(1)
	defer st.connected.Add(-1)

	done := make(chan struct{})
	go func() {
		defer close(done)
		reader := gt06.NewReader(conn)
		for {
			if _, err := reader.ReadFrame(); err != nil {
				return
			}
			st.acks.Add(1)
		}
	}()

	login, err := gt06.BuildLogin(imei, 1)
	if err != nil {
		st.errors.Add(1)
		return false
	}
	if _, err := conn.Write(login); err != nil {
		st.errors.Add(1)
		return false
	}

	serial := uint16(2)
	lat, lon := startLat, startLon
	alarmSent := false
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var reconnectC <-chan time.Time
	if reconnectEvery > 0 {
		reconnectTicker := time.NewTicker(reconnectEvery)
		defer reconnectTicker.Stop()
		reconnectC = reconnectTicker.C
	}

	for {
		select {
		case <-ctx.Done():
			return true
		case <-done:
			return false
		case <-reconnectC:
			return false
		case <-ticker.C:
			serial++
			lat += step
			lon += step * 0.2
			frame, err := gt06.BuildLocation(serial, gt06.LocationInput{
				At:         time.Now().UTC(),
				Latitude:   lat,
				Longitude:  lon,
				SpeedKMH:   speed,
				Course:     90,
				GPSFix:     true,
				Satellites: 9,
				LBS:        &gt06.LBS{MCC: 510, MNC: 10, LAC: 1234, CellID: 56789},
			})
			if err != nil {
				st.errors.Add(1)
				continue
			}
			if _, err := conn.Write(frame); err != nil {
				st.errors.Add(1)
				return false
			}
			st.sent.Add(1)

			if alarm != 0 && !alarmSent {
				alarmSent = true
				serial++
				alarmFrame, err := gt06.BuildAlarm(serial, gt06.AlarmInput{
					At:         time.Now().UTC(),
					Latitude:   lat,
					Longitude:  lon,
					SpeedKMH:   speed,
					Course:     90,
					GPSFix:     true,
					Satellites: 9,
					LBS:        &gt06.LBS{MCC: 510, MNC: 10, LAC: 1234, CellID: 56789},
					AlarmCode:  alarm,
					Voltage:    6,
					GSMSignal:  3,
				})
				if err != nil {
					st.errors.Add(1)
					continue
				}
				if _, err := conn.Write(alarmFrame); err != nil {
					st.errors.Add(1)
					return false
				}
				st.sent.Add(1)
			}
		}
	}
}

func alarmCodeFor(name string) (byte, error) {
	switch name {
	case "":
		return 0, nil
	case "sos":
		return 0x01, nil
	case "tamper":
		return 0x02, nil
	case "geofence_enter":
		return 0x04, nil
	case "geofence_exit":
		return 0x05, nil
	case "low_battery":
		return 0x0E, nil
	default:
		return 0, fmt.Errorf("unknown alarm %q", name)
	}
}

func dialWithContext(ctx context.Context, addr string) (net.Conn, error) {
	var d net.Dialer
	d.Timeout = 5 * time.Second
	return d.DialContext(ctx, "tcp", addr)
}

func parseIMEI(s string) (string, error) {
	if len(s) != 15 {
		return "", fmt.Errorf("must be 15 digits")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return "", fmt.Errorf("must be 15 digits")
		}
	}
	return s, nil
}

func incrementIMEI(base string, offset int) (string, error) {
	if _, err := parseIMEI(base); err != nil {
		return "", err
	}
	n := 0
	for i := 0; i < len(base); i++ {
		n = n*10 + int(base[i]-'0')
	}
	n += offset
	s := fmt.Sprintf("%015d", n)
	if len(s) != 15 {
		return "", fmt.Errorf("IMEI overflow")
	}
	return s, nil
}
