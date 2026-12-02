package gt06

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func mustHex(t testing.TB, s string) []byte {
	t.Helper()
	s = strings.NewReplacer(" ", "", "\n", "", "\t", "").Replace(s)
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex decode: %v", err)
	}
	return b
}

func parseOne(t *testing.T, raw []byte) Frame {
	t.Helper()
	f, err := NewReader(bytes.NewReader(raw)).ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	return f
}

func TestCRC16LoginVector(t *testing.T) {
	// Concox GT06 v1.8.1 example: CRC covers length + protocol + IMEI + serial.
	data := mustHex(t, "0D 01 01 23 45 67 89 01 23 45 00 01")
	if got := CRC16(data); got != 0x8CDD {
		t.Fatalf("CRC16 = %04X, want 8CDD", got)
	}
}

func TestFrameRawMatchesInput(t *testing.T) {
	raw := mustHex(t, "78780D01086471700328358100093F040D0A")
	f := parseOne(t, raw)
	if !bytes.Equal(f.Raw, raw) {
		t.Fatalf("Raw = %X, want %X", f.Raw, raw)
	}
	extended := mustHex(t, "7979000e941e000000d5000002ee00f59b850d0a")
	f = parseOne(t, extended)
	if !bytes.Equal(f.Raw, extended) {
		t.Fatalf("extended Raw = %X, want %X", f.Raw, extended)
	}
}

func TestBuildAckVectors(t *testing.T) {
	tests := []struct {
		protocol byte
		serial   uint16
		want     string
	}{
		{0x01, 0x0001, "787805010001D9DC0D0A"},
		{0x13, 0x0005, "787805130005AFD50D0A"},
	}
	for _, tt := range tests {
		got := hex.EncodeToString(BuildAck(tt.protocol, tt.serial))
		if got != strings.ToLower(tt.want) {
			t.Errorf("BuildAck(%02X,%d) = %s, want %s", tt.protocol, tt.serial, got, tt.want)
		}
	}
}

func TestReadLogin(t *testing.T) {
	raw := mustHex(t, "78780D01086471700328358100093F040D0A")
	f := parseOne(t, raw)
	if f.Protocol != 0x01 || f.Serial != 0x0009 {
		t.Fatalf("frame = %+v", f)
	}
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.Kind != KindLogin || msg.IMEI != "864717003283581" {
		t.Fatalf("message = %+v", msg)
	}
}

func TestReadLocationGolden(t *testing.T) {
	// Real capture from Traccar's GT06 test suite. Expected position:
	// 2015-10-20T14:21:11Z, 54.94535, 24.01762.
	raw := mustHex(t, "78781f120f0a140e150bc505e51e780293a9e800540000f601006e0055da00035f240d0a")
	f := parseOne(t, raw)
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	loc := msg.Location
	if loc == nil {
		t.Fatal("location is nil")
	}
	wantAt := time.Date(2015, 10, 20, 14, 21, 11, 0, time.UTC)
	if !loc.At.Equal(wantAt) {
		t.Errorf("At = %s, want %s", loc.At, wantAt)
	}
	if loc.Latitude == nil || loc.Longitude == nil {
		t.Fatal("coordinates are nil")
	}
	if diff := *loc.Latitude - 54.945347; diff > 1e-6 || diff < -1e-6 {
		t.Errorf("latitude = %f", *loc.Latitude)
	}
	if diff := *loc.Longitude - 24.017622; diff > 1e-6 || diff < -1e-6 {
		t.Errorf("longitude = %f", *loc.Longitude)
	}
	if loc.Satellites != 5 || !loc.GPSFix {
		t.Errorf("satellites=%d fix=%v", loc.Satellites, loc.GPSFix)
	}
	if loc.IgnitionKnown != true || loc.Ignition != false {
		t.Errorf("ignition known=%v value=%v", loc.IgnitionKnown, loc.Ignition)
	}
	if loc.LBS == nil || loc.LBS.MCC != 246 || loc.LBS.MNC != 1 || loc.LBS.LAC != 110 || loc.LBS.CellID != 21978 {
		t.Errorf("LBS = %+v", loc.LBS)
	}
	if msg.Status != nil {
		t.Errorf("0x12 must not expose a status block: %+v", msg.Status)
	}
}

func TestReadAlarmGolden(t *testing.T) {
	// Concox protocol example 5.3.1.21: SOS alarm with LBS length 9.
	raw := mustHex(t, "787825160B0B0F0E241DCF027AC8870C4657E60014020901CC00287D001F726506040101003656A40D0A")
	f := parseOne(t, raw)
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	loc := msg.Location
	if loc == nil || loc.Status == nil {
		t.Fatal("missing location or status")
	}
	if loc.Alarm != AlarmSOS {
		t.Errorf("alarm = %v, want SOS", loc.Alarm)
	}
	if loc.Status.Raw != 0x65 || loc.Status.Ignition || !loc.Status.Charging {
		t.Errorf("status = %+v", loc.Status)
	}
	if loc.Status.VoltageLevel != 6 || loc.Status.GSMSignal != 4 || loc.Status.AlarmCode != 1 {
		t.Errorf("status fields = %+v", loc.Status)
	}
	if loc.LBS == nil || loc.LBS.MCC != 460 || loc.LBS.LAC != 0x287D || loc.LBS.CellID != 0x1F72 {
		t.Errorf("LBS = %+v", loc.LBS)
	}
	wantAt := time.Date(2011, 11, 15, 14, 36, 29, 0, time.UTC)
	if !loc.At.Equal(wantAt) {
		t.Errorf("At = %s", loc.At)
	}
}

func TestReadStatusGolden(t *testing.T) {
	raw := mustHex(t, "78780A134401040001000508450D0A")
	f := parseOne(t, raw)
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.Kind != KindStatus || msg.Status == nil {
		t.Fatalf("message = %+v", msg)
	}
	st := msg.Status
	if st.Raw != 0x44 || st.Ignition || !st.Charging || !st.GPSFix || !st.OilConnected {
		t.Errorf("status = %+v", st)
	}
	if st.Alarm != AlarmNone {
		t.Errorf("alarm = %v", st.Alarm)
	}
}

func TestReadPowerHeartbeat(t *testing.T) {
	raw := mustHex(t, "7878079404EB001C705D0D0A")
	f := parseOne(t, raw)
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.Kind != KindHeartbeat || msg.PowerVoltage == nil {
		t.Fatalf("message = %+v", msg)
	}
	if got := *msg.PowerVoltage; got != 12.59 {
		t.Errorf("voltage = %v, want 12.59", got)
	}
}

func TestDeviceTimezone(t *testing.T) {
	raw := mustHex(t, "78781f120f0a140e150bc505e51e780293a9e800540000f601006e0055da00035f240d0a")
	f := parseOne(t, raw)
	jakarta, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	msg, err := Decode(f, jakarta)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got := msg.Location.At.UTC().Format(time.RFC3339); got != "2015-10-20T07:21:11Z" {
		t.Errorf("At UTC = %s", got)
	}
}

func TestBuildLocationRoundTrip(t *testing.T) {
	ignition := true
	at := time.Date(2026, 12, 1, 2, 14, 30, 0, time.UTC)
	raw, err := BuildLocation(1234, LocationInput{
		At:         at,
		Latitude:   -6.229745,
		Longitude:  106.829034,
		SpeedKMH:   42,
		Course:     187,
		GPSFix:     true,
		Satellites: 8,
		Ignition:   &ignition,
		LBS:        &LBS{MCC: 510, MNC: 10, LAC: 1234, CellID: 56789},
	})
	if err != nil {
		t.Fatalf("BuildLocation: %v", err)
	}
	f := parseOne(t, raw)
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	loc := msg.Location
	if loc == nil || loc.Latitude == nil || loc.Longitude == nil {
		t.Fatal("location is nil")
	}
	if diff := *loc.Latitude - (-6.229745); diff > 1e-6 || diff < -1e-6 {
		t.Errorf("latitude = %f", *loc.Latitude)
	}
	if diff := *loc.Longitude - 106.829034; diff > 1e-6 || diff < -1e-6 {
		t.Errorf("longitude = %f", *loc.Longitude)
	}
	if loc.Heading == nil || *loc.Heading != 187 {
		t.Errorf("heading = %v", loc.Heading)
	}
	if !loc.IgnitionKnown || !loc.Ignition {
		t.Errorf("ignition = %v/%v", loc.IgnitionKnown, loc.Ignition)
	}
	if loc.LBS == nil || loc.LBS.MCC != 510 || loc.LBS.CellID != 56789 {
		t.Errorf("LBS = %+v", loc.LBS)
	}
	if f.Serial != 1234 {
		t.Errorf("serial = %d", f.Serial)
	}
}

func TestBuildAlarmRoundTrip(t *testing.T) {
	ignition := true
	at := time.Date(2026, 12, 1, 2, 14, 30, 0, time.UTC)

	cases := []struct {
		name string
		code byte
		want Alarm
	}{
		{"sos", 0x01, AlarmSOS},
		{"tamper", 0x02, AlarmTamper},
		{"geofence_enter", 0x04, AlarmGeofenceEnter},
		{"geofence_exit", 0x05, AlarmGeofenceExit},
		{"low_battery", 0x0E, AlarmLowBattery},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := BuildAlarm(77, AlarmInput{
				At:         at,
				Latitude:   -6.229745,
				Longitude:  106.829034,
				SpeedKMH:   12,
				Course:     90,
				GPSFix:     true,
				Satellites: 9,
				Ignition:   &ignition,
				LBS:        &LBS{MCC: 510, MNC: 10, LAC: 1234, CellID: 56789},
				AlarmCode:  tc.code,
				Voltage:    6,
				GSMSignal:  3,
			})
			if err != nil {
				t.Fatalf("BuildAlarm: %v", err)
			}

			f := parseOne(t, raw)
			if f.Protocol != 0x16 {
				t.Errorf("protocol = %#x", f.Protocol)
			}
			msg, err := Decode(f, time.UTC)
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			loc := msg.Location
			if loc == nil {
				t.Fatal("location is nil")
			}
			if loc.Alarm != tc.want {
				t.Errorf("alarm = %v, want %v", loc.Alarm, tc.want)
			}
			if loc.Status == nil || loc.Status.AlarmCode != tc.code {
				t.Errorf("alarm code not preserved: %+v", loc.Status)
			}
			if loc.Latitude == nil || loc.Longitude == nil {
				t.Error("coordinates missing")
			}
			if !loc.IgnitionKnown || !loc.Ignition {
				t.Errorf("ignition = %v/%v", loc.IgnitionKnown, loc.Ignition)
			}
			if f.Serial != 77 {
				t.Errorf("serial = %d", f.Serial)
			}
		})
	}
}

func TestBuildAlarmWithoutLBS(t *testing.T) {
	raw, err := BuildAlarm(9, AlarmInput{
		At:         time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC),
		Latitude:   -6.2,
		Longitude:  106.8,
		GPSFix:     true,
		Satellites: 5,
		AlarmCode:  0x01,
	})
	if err != nil {
		t.Fatalf("BuildAlarm: %v", err)
	}
	msg, err := Decode(parseOne(t, raw), time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.Location == nil || msg.Location.Alarm != AlarmSOS {
		t.Fatalf("alarm = %+v", msg.Location)
	}
}

func TestBuildCommandRoundTrip(t *testing.T) {
	raw, err := BuildCommand(7, "DWXX#")
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	f := parseOne(t, raw)
	if f.Protocol != 0x80 || f.Serial != 7 {
		t.Fatalf("frame = %+v", f)
	}
	want := "DWXX#"
	if got := string(f.Content[5 : 5+len(want)]); got != want {
		t.Errorf("command = %q", got)
	}
	if f.Content[0] != byte(4+len(want)) {
		t.Errorf("command length = %d", f.Content[0])
	}
}

func TestBuildCommandRejectsUnsafeInput(t *testing.T) {
	if _, err := BuildCommand(1, "DWXX\n#"); err == nil {
		t.Fatal("expected error for control character")
	}
	if _, err := BuildCommand(1, strings.Repeat("A", 201)); err == nil {
		t.Fatal("expected error for long command")
	}
}

func TestBadChecksumRejected(t *testing.T) {
	raw := mustHex(t, "78780D01086471700328358100093F050D0A")
	_, err := NewReader(bytes.NewReader(raw)).ReadFrame()
	if !errors.Is(err, ErrBadChecksum) {
		t.Fatalf("err = %v, want ErrBadChecksum", err)
	}
}

func TestGarbageResync(t *testing.T) {
	login := mustHex(t, "78780D01086471700328358100093F040D0A")
	stream := []byte{0x00, 0xFF, 0x12}
	stream = append(stream, login...)
	f, err := NewReader(bytes.NewReader(stream)).ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	if f.Protocol != 0x01 {
		t.Fatalf("protocol = %02X", f.Protocol)
	}
}

func TestReadStatusAlarmBits(t *testing.T) {
	// Terminal-info bits 3..5 = 001 (shock) map to tamper.
	frame := BuildStatus(4, Status{Raw: 0x08, VoltageLevel: 3, GSMSignal: 2})
	f := parseOne(t, frame)
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.Status == nil || msg.Status.Alarm != AlarmTamper {
		t.Fatalf("status = %+v", msg.Status)
	}

	// The alarm/language byte overrides with SOS.
	frame = BuildStatus(5, Status{Raw: 0x08, AlarmCode: 0x01})
	f = parseOne(t, frame)
	msg, err = Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.Status.Alarm != AlarmSOS {
		t.Fatalf("alarm = %v, want SOS", msg.Status.Alarm)
	}
}

func TestDecodeRejectsInvalidDate(t *testing.T) {
	content := []byte{0x1A, 0x0D, 0x01, 0x00, 0x00, 0x00, 0xC0} // month 13
	content = append(content, 0, 0, 0, 0)                       // latitude
	content = append(content, 0, 0, 0, 0)                       // longitude
	content = append(content, 0)                                // speed
	content = append(content, 0x10, 0x00)                       // flags: GPS fix
	content = append(content, make([]byte, 8)...)               // LBS
	f := Frame{Protocol: 0x12, Content: content}
	if _, err := Decode(f, time.UTC); !errors.Is(err, ErrMalformed) {
		t.Fatalf("err = %v, want ErrMalformed", err)
	}
}

func TestDecodeRejectsOutOfRangeCoordinate(t *testing.T) {
	content := []byte{0x1A, 0x0C, 0x01, 0x00, 0x00, 0x00, 0xC0}
	content = append(content, 0xFF, 0xFF, 0xFF, 0xFF) // latitude ~2386 degrees
	content = append(content, 0, 0, 0, 0)             // longitude
	content = append(content, 0)                      // speed
	content = append(content, 0x10, 0x00)             // flags: GPS fix
	content = append(content, make([]byte, 8)...)     // LBS
	f := Frame{Protocol: 0x12, Content: content}
	if _, err := Decode(f, time.UTC); !errors.Is(err, ErrMalformed) {
		t.Fatalf("err = %v, want ErrMalformed", err)
	}
}

func TestBuildLoginFrameMatchesSpecLength(t *testing.T) {
	raw, err := BuildLogin("012345678901234", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 18 {
		t.Fatalf("login length = %d, want 18", len(raw))
	}
	if raw[2] != 13 {
		t.Fatalf("length byte = %d, want 13", raw[2])
	}
	f := parseOne(t, raw)
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if msg.IMEI != "012345678901234" {
		t.Fatalf("IMEI = %s", msg.IMEI)
	}
}

func TestDecodeUnknownProtocol(t *testing.T) {
	raw := BuildAck(0x99, 1)
	f := parseOne(t, raw)
	msg, err := Decode(f, time.UTC)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if msg.Kind != KindUnknown {
		t.Fatalf("kind = %v", msg.Kind)
	}
}

func TestReadExtendedFrame(t *testing.T) {
	// 7979 long-frame capture from Traccar's GT06 test suite.
	raw := mustHex(t, "7979000e941e000000d5000002ee00f59b850d0a")
	f := parseOne(t, raw)
	if !f.Extended {
		t.Fatal("frame not marked extended")
	}
	if f.Protocol != 0x94 {
		t.Fatalf("protocol = %02X", f.Protocol)
	}
}

func TestExtendedBadLength(t *testing.T) {
	tests := []string{
		"79790004", // length 4, below the 5-byte minimum
		"79791388", // length 5000, above the 4096 cap
	}
	for _, hexFrame := range tests {
		raw := mustHex(t, hexFrame)
		if _, err := NewReader(bytes.NewReader(raw)).ReadFrame(); !errors.Is(err, ErrBadLength) {
			t.Errorf("%s: err = %v, want ErrBadLength", hexFrame, err)
		}
	}
}

func FuzzReadFrame(f *testing.F) {
	f.Add(mustHex(f, "78780D01086471700328358100093F040D0A"))
	f.Add(mustHex(f, "78781f120f0a140e150bc505e51e780293a9e800540000f601006e0055da00035f240d0a"))
	f.Add(mustHex(f, "787825160B0B0F0E241DCF027AC8870C4657E60014020901CC00287D001F726506040101003656A40D0A"))
	f.Add(mustHex(f, "7979000e941e000000d5000002ee00f59b850d0a"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		r := NewReader(bytes.NewReader(data))
		for range 4 {
			frame, err := r.ReadFrame()
			if err != nil {
				return
			}
			_, _ = Decode(frame, time.UTC)
		}
	})
}

func FuzzDecode(f *testing.F) {
	f.Add(byte(0x12), mustHex(f, "1A0C01020E1EC005E51E780293A9E800540000F601006E0055DA"))
	f.Add(byte(0x13), mustHex(f, "4401040001"))
	f.Add(byte(0x01), mustHex(f, "0864717003283581"))
	f.Add(byte(0x94), []byte{0x04, 0xEB})

	f.Fuzz(func(t *testing.T, protocol byte, content []byte) {
		_, _ = Decode(Frame{Protocol: protocol, Content: content}, time.UTC)
	})
}
