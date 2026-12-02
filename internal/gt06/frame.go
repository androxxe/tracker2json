package gt06

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const (
	startShort = 0x78
	startLong  = 0x79

	// maxShortLength is the largest payload a single length byte can describe.
	maxShortLength = 0xFF
	// maxLongLength bounds the 2-byte length field so a corrupt stream cannot
	// make the gateway allocate an unbounded buffer.
	maxLongLength = 4096
)

// ErrBadStopBit means the frame did not end with 0x0D 0x0A.
var ErrBadStopBit = errors.New("gt06: bad stop bit")

// ErrBadChecksum means the CRC-ITU checksum did not match.
var ErrBadChecksum = errors.New("gt06: bad checksum")

// ErrBadLength means the encoded length is outside the protocol limits.
var ErrBadLength = errors.New("gt06: bad frame length")

// Frame is a decoded GT06 envelope. Content excludes the protocol number,
// serial number, and checksum.
type Frame struct {
	Extended bool
	Protocol byte
	Content  []byte
	Serial   uint16
	Raw      []byte
}

// Reader reads consecutive GT06 frames from a byte stream. It resynchronises
// on the next start marker after garbage bytes, but returns an error for a
// corrupt frame because the remaining stream is no longer trustworthy.
type Reader struct {
	br  *bufio.Reader
	max int
}

// NewReader wraps r with a GT06 frame reader.
func NewReader(r io.Reader) *Reader {
	return &Reader{
		br:  bufio.NewReaderSize(r, 2048),
		max: maxLongLength,
	}
}

// ReadFrame blocks until a full frame is available.
func (r *Reader) ReadFrame() (Frame, error) {
	extended, err := r.readStart()
	if err != nil {
		return Frame{}, err
	}

	lengthBytes := make([]byte, 1)
	if extended {
		lengthBytes = make([]byte, 2)
	}
	if _, err := io.ReadFull(r.br, lengthBytes); err != nil {
		return Frame{}, err
	}

	length := int(lengthBytes[0])
	if extended {
		length = int(binary.BigEndian.Uint16(lengthBytes))
	}
	if length < 5 {
		return Frame{}, fmt.Errorf("%w: %d", ErrBadLength, length)
	}
	if (!extended && length > maxShortLength) || (extended && length > r.max) {
		return Frame{}, fmt.Errorf("%w: %d", ErrBadLength, length)
	}

	body := make([]byte, length)
	if _, err := io.ReadFull(r.br, body); err != nil {
		return Frame{}, err
	}

	stop := make([]byte, 2)
	if _, err := io.ReadFull(r.br, stop); err != nil {
		return Frame{}, err
	}
	if stop[0] != 0x0D || stop[1] != 0x0A {
		return Frame{}, ErrBadStopBit
	}

	crcInput := make([]byte, 0, len(lengthBytes)+length-2)
	crcInput = append(crcInput, lengthBytes...)
	crcInput = append(crcInput, body[:length-2]...)
	want := binary.BigEndian.Uint16(body[length-2:])
	if got := CRC16(crcInput); got != want {
		return Frame{}, fmt.Errorf("%w: got %04X want %04X", ErrBadChecksum, got, want)
	}

	raw := make([]byte, 0, 2+len(lengthBytes)+length+2)
	raw = append(raw, startShort, startShort)
	if extended {
		raw[0], raw[1] = startLong, startLong
	}
	raw = append(raw, lengthBytes...)
	raw = append(raw, body...)
	raw = append(raw, stop...)

	return Frame{
		Extended: extended,
		Protocol: body[0],
		Content:  body[1 : length-4],
		Serial:   binary.BigEndian.Uint16(body[length-4 : length-2]),
		Raw:      raw,
	}, nil
}

func (r *Reader) readStart() (bool, error) {
	for {
		b, err := r.br.ReadByte()
		if err != nil {
			return false, err
		}
		if b != startShort && b != startLong {
			continue
		}
		next, err := r.br.Peek(1)
		if err != nil {
			return false, err
		}
		if next[0] != b {
			continue
		}
		if _, err := r.br.ReadByte(); err != nil {
			return false, err
		}
		return b == startLong, nil
	}
}
