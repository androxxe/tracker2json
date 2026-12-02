package gt06

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	protocolLogin   = 0x01
	protocolCommand = 0x80
	protocolStatus  = 0x13
)

// BuildAck builds the server response for a device frame. The device expects
// its own protocol number and serial number echoed back.
func BuildAck(protocol byte, serial uint16) []byte {
	body := []byte{protocol, byte(serial >> 8), byte(serial)}
	return buildFrame(body)
}

// BuildCommand builds a server-to-device command frame (protocol 0x80).
// The language block is always English (0x00 0x02).
func BuildCommand(serial uint16, text string) ([]byte, error) {
	if text == "" {
		return nil, fmt.Errorf("gt06: empty command")
	}
	if len(text) > 200 {
		return nil, fmt.Errorf("gt06: command too long: %d bytes", len(text))
	}
	if !isASCII(text) {
		return nil, fmt.Errorf("gt06: command is not ASCII")
	}

	content := make([]byte, 0, 1+4+len(text)+2)
	content = append(content, byte(4+len(text)))
	content = append(content, 0, 0, 0, 0) // server flag
	content = append(content, text...)
	content = append(content, 0x00, 0x02) // language: English

	body := make([]byte, 0, 1+len(content)+2)
	body = append(body, protocolCommand)
	body = append(body, content...)
	body = append(body, byte(serial>>8), byte(serial))
	return buildFrame(body), nil
}

// BuildLogin constructs a login frame, used by the simulator and tests.
// The login payload is exactly the 8-byte packed IMEI; the next two bytes are
// the information serial number, not a terminal type.
func BuildLogin(imei string, serial uint16) ([]byte, error) {
	if len(imei) != 15 || !isDigits(imei) {
		return nil, fmt.Errorf("gt06: IMEI must be 15 digits")
	}
	content := make([]byte, 0, 8)
	// Leading zero nibble plus 15 IMEI digits packed into 8 BCD bytes.
	padded := "0" + imei
	for i := 0; i < len(padded); i += 2 {
		content = append(content, (padded[i]-'0')<<4|(padded[i+1]-'0'))
	}

	body := make([]byte, 0, 1+len(content)+2)
	body = append(body, protocolLogin)
	body = append(body, content...)
	body = append(body, byte(serial>>8), byte(serial))
	return buildFrame(body), nil
}

// LocationInput describes a synthetic 0x12 location frame.
type LocationInput struct {
	At         time.Time
	Latitude   float64
	Longitude  float64
	SpeedKMH   int
	Course     int
	GPSFix     bool
	Satellites int
	Ignition   *bool
	LBS        *LBS
}

// BuildLocation constructs a 0x12 location frame for the simulator and tests.
func BuildLocation(serial uint16, in LocationInput) ([]byte, error) {
	content, err := locationContent(in)
	if err != nil {
		return nil, err
	}
	if in.LBS != nil {
		content = append(content, encodeLBS(*in.LBS)...)
	} else {
		content = append(content, make([]byte, fixedLBSLength)...)
	}

	body := make([]byte, 0, 1+len(content)+2)
	body = append(body, 0x12)
	body = append(body, content...)
	body = append(body, byte(serial>>8), byte(serial))
	return buildFrame(body), nil
}

// locationContent builds the payload shared by 0x12 and 0x16 frames, without
// the 0x16 LBS length prefix and terminal-info block.
func locationContent(in LocationInput) ([]byte, error) {
	if math.Abs(in.Latitude) > 90 || math.Abs(in.Longitude) > 180 {
		return nil, fmt.Errorf("gt06: coordinate out of range")
	}
	if in.SpeedKMH < 0 || in.SpeedKMH > 255 {
		return nil, fmt.Errorf("gt06: speed out of range")
	}

	content := make([]byte, 0, 26)
	at := in.At.UTC()
	content = append(content,
		byte(at.Year()%100), byte(at.Month()), byte(at.Day()),
		byte(at.Hour()), byte(at.Minute()), byte(at.Second()),
	)

	sats := min(max(in.Satellites, 0), 15)
	content = append(content, 0xC0|byte(sats))

	lat := uint32(math.Round(math.Abs(in.Latitude) * DegreesToFixed))
	lon := uint32(math.Round(math.Abs(in.Longitude) * DegreesToFixed))
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], lat)
	content = append(content, buf[:]...)
	binary.BigEndian.PutUint32(buf[:], lon)
	content = append(content, buf[:]...)

	content = append(content, byte(in.SpeedKMH))

	flags := uint16(in.Course) & 0x03FF
	if in.Latitude >= 0 {
		flags |= 0x0400
	}
	if in.Longitude < 0 {
		flags |= 0x0800
	}
	if in.GPSFix {
		flags |= 0x1000
	}
	if in.Ignition != nil {
		flags |= 0x4000
		if *in.Ignition {
			flags |= 0x8000
		}
	}
	binary.BigEndian.PutUint16(buf[:2], flags)
	content = append(content, buf[0], buf[1])
	return content, nil
}

func encodeLBS(lbs LBS) []byte {
	out := make([]byte, 0, fixedLBSLength)
	var buf [4]byte
	binary.BigEndian.PutUint16(buf[:2], lbs.MCC)
	out = append(out, buf[0], buf[1])
	out = append(out, byte(lbs.MNC))
	binary.BigEndian.PutUint16(buf[:2], uint16(lbs.LAC))
	out = append(out, buf[0], buf[1])
	out = append(out,
		byte(lbs.CellID>>16), byte(lbs.CellID>>8), byte(lbs.CellID))
	return out
}

// AlarmInput describes a synthetic 0x16 alarm frame.
type AlarmInput struct {
	At         time.Time
	Latitude   float64
	Longitude  float64
	SpeedKMH   int
	Course     int
	GPSFix     bool
	Satellites int
	Ignition   *bool
	LBS        *LBS
	AlarmCode  byte
	Voltage    int
	GSMSignal  int
}

// BuildAlarm constructs a 0x16 alarm frame for the simulator and tests.
//
// The frame carries position data, an LBS block, and a terminal-info block
// whose alarm code is what the decoder maps to sos/tamper/geofence/low-battery.
func BuildAlarm(serial uint16, in AlarmInput) ([]byte, error) {
	content, err := locationContent(LocationInput{
		At:         in.At,
		Latitude:   in.Latitude,
		Longitude:  in.Longitude,
		SpeedKMH:   in.SpeedKMH,
		Course:     in.Course,
		GPSFix:     in.GPSFix,
		Satellites: in.Satellites,
		Ignition:   in.Ignition,
		LBS:        in.LBS,
	})
	if err != nil {
		return nil, err
	}

	lbs := LBS{}
	if in.LBS != nil {
		lbs = *in.LBS
	}
	lbsBytes := encodeLBS(lbs)

	status := byte(0x00)
	if in.GPSFix {
		status |= 0x40
	}
	if in.Ignition != nil && *in.Ignition {
		status |= 0x02
	}

	content = append(content, byte(len(lbsBytes)+1)) // length includes itself
	content = append(content, lbsBytes...)
	content = append(content,
		status,
		byte(in.Voltage),
		byte(in.GSMSignal),
		in.AlarmCode,
		0x02, // language: English
	)

	body := make([]byte, 0, 1+len(content)+2)
	body = append(body, 0x16)
	body = append(body, content...)
	body = append(body, byte(serial>>8), byte(serial))
	return buildFrame(body), nil
}

// BuildStatus constructs a 0x13 status frame for tests.
func BuildStatus(serial uint16, status Status) []byte {
	content := []byte{
		status.Raw,
		byte(status.VoltageLevel),
		byte(status.GSMSignal),
		status.AlarmCode,
		byte(status.Language),
	}
	body := make([]byte, 0, 1+len(content)+2)
	body = append(body, protocolStatus)
	body = append(body, content...)
	body = append(body, byte(serial>>8), byte(serial))
	return buildFrame(body)
}

// buildFrame wraps a body (protocol + content + serial) with start, length,
// checksum, and stop markers.
func buildFrame(body []byte) []byte {
	if len(body)+2 > maxShortLength {
		// Commands and ACKs never exceed the short frame limit. Long frames
		// are for device uploads only, so this is a programming error.
		panic("gt06: outbound frame exceeds short frame limit")
	}
	length := len(body) + 2
	out := make([]byte, 0, 2+1+len(body)+4)
	out = append(out, startShort, startShort, byte(length))
	out = append(out, body...)
	crc := CRC16(out[2:])
	out = append(out, byte(crc>>8), byte(crc), 0x0D, 0x0A)
	return out
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7E {
			return false
		}
	}
	return true
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// SanitizeCommand removes whitespace and control characters that would break
// the ASCII command block. Templates are validated at startup, so this is a
// defence-in-depth check for runtime input such as a mutated password.
func SanitizeCommand(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7E {
			return -1
		}
		return r
	}, s)
}
