package command

import (
	"errors"
	"testing"
	"time"

	"github.com/androxxe/tracker2json/internal/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestSpecBuildDefaults(t *testing.T) {
	s := DefaultSpec()
	tests := []struct {
		name    string
		seconds int
		want    string
	}{
		{SetInterval, 10, "D0,0,0000,00.10,0"},
		{SetInterval, 30, "D0,0,0000,00.30,0"},
		{SetInterval, 300, "D0,0,0000,05.00,0"},
		{Sleep, 0, "D2,0,0000,0"},
		{Wake, 0, "D3,0,0000,0"},
		{LocateNow, 0, "DWXX#"},
		{Reboot, 0, "RESET#"},
	}
	for _, tt := range tests {
		got, err := s.Build(tt.name, tt.seconds)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if got != tt.want {
			t.Errorf("%s = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestSpecRejectsInvalidInterval(t *testing.T) {
	s := DefaultSpec()
	for _, seconds := range []int{0, 5, 60, 301} {
		if _, err := s.Build(SetInterval, seconds); err == nil {
			t.Errorf("seconds=%d accepted", seconds)
		}
	}
	if _, err := s.Build("engine_stop", 0); !errors.Is(err, ErrUnsupportedCommand) {
		t.Errorf("unsupported command err = %v", err)
	}
}

func TestSpecValidateBadTemplate(t *testing.T) {
	s := DefaultSpec()
	s.Sleep = ""
	if err := s.Validate(); err == nil {
		t.Fatal("empty template accepted")
	}
	s = DefaultSpec()
	s.Password = "bad\npass"
	if err := s.Validate(); err == nil {
		t.Fatal("control character password accepted")
	}
}

func TestManagerDeliverFIFO(t *testing.T) {
	m := NewManager(10*time.Minute, 8, metrics.New(), nil)
	for _, text := range []string{"one", "two", "three"} {
		if _, err := m.Enqueue("864789012345678", text, ""); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	sent := m.Deliver("864789012345678", func(text string) error {
		got = append(got, text)
		return nil
	})
	if sent != 3 || len(got) != 3 {
		t.Fatalf("sent=%d got=%v", sent, got)
	}
	if got[0] != "one" || got[2] != "three" {
		t.Fatalf("order = %v", got)
	}
	if m.Len() != 0 {
		t.Fatalf("pending = %d", m.Len())
	}
}

func TestManagerKeepsRemainingOnFailure(t *testing.T) {
	m := NewManager(10*time.Minute, 8, metrics.New(), nil)
	m.Enqueue("864789012345678", "one", "")
	m.Enqueue("864789012345678", "two", "")

	calls := 0
	sent := m.Deliver("864789012345678", func(text string) error {
		calls++
		return errors.New("write failed")
	})
	if sent != 0 || calls != 1 {
		t.Fatalf("sent=%d calls=%d", sent, calls)
	}
	if m.Len() != 2 {
		t.Fatalf("pending = %d, want 2", m.Len())
	}

	// A later reconnect delivers both.
	sent = m.Deliver("864789012345678", func(text string) error { return nil })
	if sent != 2 {
		t.Fatalf("retry sent = %d", sent)
	}
}

func TestManagerPartialDeliveryAccounting(t *testing.T) {
	m := NewManager(10*time.Minute, 8, metrics.New(), nil)
	for _, text := range []string{"one", "two", "three"} {
		if _, err := m.Enqueue("864789012345678", text, ""); err != nil {
			t.Fatal(err)
		}
	}

	// First send succeeds, second fails: the unsent tail must remain and the
	// total must decrease by exactly the number actually sent.
	calls := 0
	sent := m.Deliver("864789012345678", func(text string) error {
		calls++
		if calls == 2 {
			return errors.New("write failed")
		}
		return nil
	})
	if sent != 1 || calls != 2 {
		t.Fatalf("sent=%d calls=%d", sent, calls)
	}
	if m.Len() != 2 {
		t.Fatalf("pending = %d, want 2", m.Len())
	}

	sent = m.Deliver("864789012345678", func(string) error { return nil })
	if sent != 2 || m.Len() != 0 {
		t.Fatalf("second delivery sent=%d pending=%d", sent, m.Len())
	}
}

func TestManagerTTL(t *testing.T) {
	now := time.Unix(1700000000, 0)
	m := NewManager(time.Minute, 8, metrics.New(), func() time.Time { return now })
	if _, err := m.Enqueue("864789012345678", "one", ""); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if removed := m.Sweep(); removed != 1 {
		t.Fatalf("sweep = %d", removed)
	}
	if got := testutil.ToFloat64(m.metrics.CommandExpired); got != 1 {
		t.Fatalf("command_expired_total = %v", got)
	}
	if got := testutil.ToFloat64(m.metrics.CommandPending); got != 0 {
		t.Fatalf("command_pending = %v", got)
	}
}

func TestManagerQueueFull(t *testing.T) {
	m := NewManager(time.Minute, 1, metrics.New(), nil)
	if _, err := m.Enqueue("864789012345678", "one", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Enqueue("864789012345678", "two", ""); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("err = %v", err)
	}
}
