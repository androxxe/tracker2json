package backend

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"
)

const (
	HeaderTimestamp = "X-Gps-Timestamp"
	HeaderSignature = "X-Gps-Signature"

	// MaxClockSkew is the contract's ±300 second window.
	MaxClockSkew = 300 * time.Second
)

// Signer signs gateway-to-backend requests with HMAC-SHA256.
//
// The signed string is timestamp + "." + lowercase hex of the raw body.
// An empty body is signed as timestamp + ".".
type Signer struct {
	secret []byte
}

// NewSigner returns a signer for the shared GPS_INGEST_SECRET.
func NewSigner(secret string) (*Signer, error) {
	if secret == "" {
		return nil, errors.New("backend: empty HMAC secret")
	}
	return &Signer{secret: []byte(secret)}, nil
}

// Headers returns the timestamp and signature headers for a request body.
func (s *Signer) Headers(ts time.Time, body []byte) map[string]string {
	unix := ts.Unix()
	return map[string]string{
		HeaderTimestamp: strconv.FormatInt(unix, 10),
		HeaderSignature: s.Signature(unix, body),
	}
}

// Signature computes the contract signature for a Unix timestamp and body.
func (s *Signer) Signature(unix int64, body []byte) string {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(strconv.FormatInt(unix, 10)))
	mac.Write([]byte("."))
	mac.Write([]byte(hex.EncodeToString(body)))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyTimestampSignature checks an inbound push request.
func VerifyTimestampSignature(secret, timestamp, signature string, body []byte, now time.Time, skew time.Duration) error {
	if secret == "" {
		return errors.New("backend: empty HMAC secret")
	}
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		// Do not wrap the parse error: it echoes the attacker-controlled
		// header value into the log.
		return errors.New("backend: invalid timestamp")
	}
	delta := now.Sub(time.Unix(unix, 0))
	if delta > skew || delta < -skew {
		return fmt.Errorf("backend: timestamp outside ±%s window", skew)
	}
	signer := &Signer{secret: []byte(secret)}
	want := signer.Signature(unix, body)
	if subtle.ConstantTimeCompare([]byte(want), []byte(signature)) != 1 {
		return errors.New("backend: invalid signature")
	}
	return nil
}
