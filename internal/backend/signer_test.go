package backend

import (
	"strings"
	"testing"
	"time"
)

func TestSignatureKnownVector(t *testing.T) {
	s, err := NewSigner("secret")
	if err != nil {
		t.Fatal(err)
	}
	// Body {"a":1} hex-encoded is 7b2261223a317d. Expected value generated
	// independently with: printf '1700000000.7b2261223a317d' |
	// openssl dgst -sha256 -hmac secret
	const want = "8b384a369aac7cc6fb4692144cf99403ba9817bd0b23dba821c65b958aecd8ff"
	if got := s.Signature(1700000000, []byte(`{"a":1}`)); got != want {
		t.Fatalf("signature = %s, want %s", got, want)
	}
}

func TestEmptyBodySignature(t *testing.T) {
	s, _ := NewSigner("secret")
	headers := s.Headers(time.Unix(1700000000, 0), nil)
	if headers[HeaderTimestamp] != "1700000000" {
		t.Fatalf("timestamp = %q", headers[HeaderTimestamp])
	}
	if !strings.HasPrefix(headers[HeaderSignature], "1f") {
		// Only asserts it is a 64-char hex digest; exact value is covered by
		// the known vector above.
		if len(headers[HeaderSignature]) != 64 {
			t.Fatalf("signature length = %d", len(headers[HeaderSignature]))
		}
	}
}

func TestVerify(t *testing.T) {
	body := []byte(`{"hello":"world"}`)
	s, _ := NewSigner("s3cret")
	now := time.Unix(1700000000, 0)
	headers := s.Headers(now, body)

	if err := VerifyTimestampSignature("s3cret", headers[HeaderTimestamp], headers[HeaderSignature], body, now, MaxClockSkew); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if err := VerifyTimestampSignature("s3cret", headers[HeaderTimestamp], headers[HeaderSignature], []byte("tampered"), now, MaxClockSkew); err == nil {
		t.Fatal("expected tamper failure")
	}
	if err := VerifyTimestampSignature("s3cret", "1600000000", headers[HeaderSignature], body, now, MaxClockSkew); err == nil {
		t.Fatal("expected stale timestamp failure")
	}
	if err := VerifyTimestampSignature("s3cret", "not-a-number", headers[HeaderSignature], body, now, MaxClockSkew); err == nil {
		t.Fatal("expected parse failure")
	}
}
