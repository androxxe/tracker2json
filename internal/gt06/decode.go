package gt06

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"
)

const (
	// DegreesToFixed converts decimal degrees to the GT06 4-byte coordinate.
	DegreesToFixed = 1_800_000.0

	minLocationContent = 18
	fixedLBSLength     = 8
	statusLength       = 5
)

var (
	// ErrMalformed means the payload does not match the GT06 v1.8.1 layout.
	ErrMalformed = errors.New("gt06: malformed payload")
)

// Kind classifies an inbound frame.
type Kind int

const (
	KindUnknown Kind = iota
	KindLogin
	KindLocation
	KindStatus
	KindHeartbeat
	KindCommandReply
)

// Alarm is a normalised safety alarm. GT06 has multiple representations for
// the same alarm (terminal-info bits and the alarm/language byte), so decoding
// translates both into this set.
type Alarm uint8

const (
	AlarmNone Alarm = iota
	AlarmSOS
	AlarmTamper
	AlarmLowBattery
	AlarmGeofenceEnter
	AlarmGeofenceExit
)

func (a Alarm) String() string {
	switch a {
	case AlarmSOS:
		return "sos"
	case AlarmTamper:
		return "tamper"
	case AlarmLowBattery:
		return "low_battery"
	case AlarmGeofenceEnter:
		return "geofence_enter"
	case AlarmGeofenceExit:
		return "geofence_exit"
	default:
		return "none"
	}
}

// LBS is the GSM cell information the device reports alongside a fix.
type LBS struct {
	MCC    uint16
	MNC    uint16
	LAC    uint32
	CellID uint32
}

// Status is the terminal-info block shared by 0x13 and 0x16 frames.
type Status struct {
	Raw          byte
	Ignition     bool
	Charging     bool
	GPSFix       bool
	OilConnected bool
	Alarm        Alarm
	AlarmCode    byte
	VoltageLevel int
	GSMSignal    int
	Language     int
}

// Location is the decoded payload of 0x12, 0x22, and 0x16 frames.
type Location struct {
	At            time.Time
	Latitude      *float64
	Longitude     *float64
	SpeedKMH      int
	Heading       *int
	Ignition      bool
	IgnitionKnown bool
	GPSFix        bool
	Satellites    int
	LBS           *LBS
	Alarm         Alarm
	Status        *Status
}

// Message is the protocol-agnostic result of decoding one frame.
type Message struct {
	Kind         Kind
	IMEI         string
	Location     *Location
	Status       *Status
	PowerVoltage *float64
	CommandReply string
}

// Decode turns a frame into a message. Unknown protocol numbers decode as
// KindUnknown without an error: the device must still receive an ACK.
//
// GT06 date/time bytes carry no zone. tz defines how to interpret them; pass
// UTC when the fleet is configured for UTC.
func Decode(f Frame, tz *time.Location) (Message, error) {
	if tz == nil {
		tz = time.UTC
	}
	switch f.Protocol {
	case 0x01:
		imei, err := decodeIMEI(f.Content)
		if err != nil {
			return Message{}, err
		}
		return Message{Kind: KindLogin, IMEI: imei}, nil
	case 0x12, 0x22, 0x16:
		loc, err := decodeLocation(f.Protocol, f.Content, tz)
		if err != nil {
			return Message{}, err
		}
		msg := Message{Kind: KindLocation, Location: loc}
		if loc.Status != nil {
			msg.Status = loc.Status
		}
		return msg, nil
	case 0x13:
		st, err := decodeStatus(f.Content)
		if err != nil {
			return Message{}, err
		}
		return Message{Kind: KindStatus, Status: st}, nil
	case 0x94:
		v, err := decodePower(f.Content)
		if err != nil {
			return Message{}, err
		}
		return Message{Kind: KindHeartbeat, PowerVoltage: v}, nil
	case 0x15:
		return Message{Kind: KindCommandReply, CommandReply: decodeCommandReply(f.Content)}, nil
	default:
		return Message{Kind: KindUnknown}, nil
	}
}

func decodeIMEI(content []byte) (string, error) {
	if len(content) < 8 {
		return "", fmt.Errorf("%w: login content %d bytes", ErrMalformed, len(content))
	}
	// Eight BCD bytes hold a 15-digit IMEI with a leading zero nibble.
	digits := make([]byte, 0, 16)
	for _, b := range content[:8] {
		digits = append(digits, '0'+b>>4, '0'+b&0x0F)
	}
	for _, d := range digits {
		if d > '9' {
			return "", fmt.Errorf("%w: login IMEI is not BCD", ErrMalformed)
		}
	}
	imei := string(digits[1:])
	if len(imei) != 15 {
		return "", fmt.Errorf("%w: IMEI length %d", ErrMalformed, len(imei))
	}
	return imei, nil
}

func decodeLocation(protocol byte, b []byte, tz *time.Location) (*Location, error) {
	if len(b) < minLocationContent {
		return nil, fmt.Errorf("%w: location content %d bytes", ErrMalformed, len(b))
	}
	at, err := decodeDateTime(b[:6], tz)
	if err != nil {
		return nil, err
	}

	satInfo := b[6]
	satellites := int(satInfo & 0x0F)
	latRaw := binary.BigEndian.Uint32(b[7:11])
	lonRaw := binary.BigEndian.Uint32(b[11:15])
	speed := int(b[15])
	flags := binary.BigEndian.Uint16(b[16:18])

	lat := float64(latRaw) / DegreesToFixed
	if flags&0x0400 == 0 {
		lat = -lat
	}
	lon := float64(lonRaw) / DegreesToFixed
	if flags&0x0800 != 0 {
		lon = -lon
	}

	loc := &Location{
		At:         at,
		SpeedKMH:   speed,
		GPSFix:     flags&0x1000 != 0,
		Satellites: satellites,
	}
	if flags&0x4000 != 0 {
		loc.IgnitionKnown = true
		loc.Ignition = flags&0x8000 != 0
	}

	offset := minLocationContent
	switch protocol {
	case 0x12:
		if len(b) >= offset+fixedLBSLength {
			loc.LBS = decodeLBS(b[offset : offset+fixedLBSLength])
		}
	case 0x22:
		if len(b) >= offset+fixedLBSLength {
			loc.LBS = decodeLBS(b[offset : offset+fixedLBSLength])
			offset += fixedLBSLength
		}
		if len(b) >= offset+3 {
			loc.IgnitionKnown = true
			loc.Ignition = b[offset] != 0
		}
	case 0x16:
		if len(b) > offset {
			lbsLen := int(b[offset])
			offset++
			if lbsLen >= fixedLBSLength+1 && len(b) >= offset+fixedLBSLength {
				loc.LBS = decodeLBS(b[offset : offset+fixedLBSLength])
			}
			if lbsLen > 1 {
				offset += lbsLen - 1
			}
			if offset > len(b) {
				offset = len(b)
			}
		}
		if len(b) >= offset+1 {
			st, err := decodeStatus(b[offset:])
			if err == nil {
				loc.Status = st
				loc.Alarm = st.Alarm
				loc.IgnitionKnown = true
				loc.Ignition = st.Ignition
			}
		}
	}

	if loc.GPSFix {
		lat, lon = roundCoordinate(lat), roundCoordinate(lon)
		if math.Abs(lat) > 90 || math.Abs(lon) > 180 {
			return nil, fmt.Errorf("%w: coordinate out of range: %f,%f", ErrMalformed, lat, lon)
		}
		loc.Latitude = &lat
		loc.Longitude = &lon
		heading := int(flags & 0x03FF)
		loc.Heading = &heading
	}
	return loc, nil
}

func decodeStatus(b []byte) (*Status, error) {
	if len(b) < 1 {
		return nil, fmt.Errorf("%w: empty status", ErrMalformed)
	}
	st := &Status{Raw: b[0]}
	st.OilConnected = b[0]&0x80 == 0
	st.GPSFix = b[0]&0x40 != 0
	st.Ignition = b[0]&0x02 != 0
	st.Charging = b[0]&0x04 != 0
	st.Alarm = alarmFromStatusBits((b[0] >> 3) & 0x07)

	if len(b) > 1 {
		st.VoltageLevel = int(b[1])
	}
	if len(b) > 2 {
		st.GSMSignal = int(b[2])
	}
	if len(b) > 3 {
		st.AlarmCode = b[3]
		if a := alarmFromCode(b[3]); a != AlarmNone {
			st.Alarm = a
		}
	}
	if len(b) > 4 {
		st.Language = int(b[4])
	}
	return st, nil
}

func decodePower(b []byte) (*float64, error) {
	if len(b) < 2 {
		return nil, fmt.Errorf("%w: heartbeat content %d bytes", ErrMalformed, len(b))
	}
	v := float64(binary.BigEndian.Uint16(b[:2])) / 100.0
	return &v, nil
}

func decodeCommandReply(b []byte) string {
	if len(b) < 5 {
		return string(b)
	}
	length := int(b[0])
	if length < 4 || 1+length > len(b) {
		return string(b[1:])
	}
	return string(b[5 : 1+length])
}

func decodeLBS(b []byte) *LBS {
	if len(b) < fixedLBSLength {
		return nil
	}
	return &LBS{
		MCC:    binary.BigEndian.Uint16(b[0:2]),
		MNC:    uint16(b[2]),
		LAC:    uint32(binary.BigEndian.Uint16(b[3:5])),
		CellID: uint32(b[5])<<16 | uint32(b[6])<<8 | uint32(b[7]),
	}
}

func decodeDateTime(b []byte, tz *time.Location) (time.Time, error) {
	if len(b) < 6 {
		return time.Time{}, fmt.Errorf("%w: date time %d bytes", ErrMalformed, len(b))
	}
	year := 2000 + int(b[0])
	month := time.Month(b[1])
	day := int(b[2])
	hour := int(b[3])
	minute := int(b[4])
	second := int(b[5])

	if b[0] > 99 || month < 1 || month > 12 || day < 1 || day > 31 ||
		hour > 23 || minute > 59 || second > 59 {
		return time.Time{}, fmt.Errorf("%w: date time %02X%02X%02X%02X%02X%02X",
			ErrMalformed, b[0], b[1], b[2], b[3], b[4], b[5])
	}
	return time.Date(year, month, day, hour, minute, second, 0, tz), nil
}

func roundCoordinate(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}

func alarmFromStatusBits(bits byte) Alarm {
	switch bits {
	case 0x01:
		return AlarmTamper // shock / vibration
	case 0x02:
		return AlarmTamper // power cut
	case 0x03:
		return AlarmLowBattery
	case 0x04:
		return AlarmSOS
	case 0x06:
		// The status bit says "geofence" without direction. Emitting a
		// direction would be a policy decision, so leave it unclassified.
		return AlarmNone
	case 0x07:
		return AlarmTamper // removal
	default:
		return AlarmNone
	}
}

func alarmFromCode(code byte) Alarm {
	switch code {
	case 0x01:
		return AlarmSOS
	case 0x02, 0x03, 0x0C, 0x13, 0x25, 0x32:
		return AlarmTamper
	case 0x04:
		return AlarmGeofenceEnter
	case 0x05:
		return AlarmGeofenceExit
	case 0x0E, 0x0F, 0x19:
		return AlarmLowBattery
	default:
		return AlarmNone
	}
}
