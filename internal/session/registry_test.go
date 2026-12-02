package session

import (
	"net"
	"testing"
)

func TestRegisterReplacesDuplicate(t *testing.T) {
	r := NewRegistry()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	p1 := NewPeer("864789012345678", a)
	if old := r.Register(p1); old != nil {
		t.Fatalf("first register returned old peer")
	}
	if got := r.Len(); got != 1 {
		t.Fatalf("len = %d", got)
	}

	c, d := net.Pipe()
	defer c.Close()
	defer d.Close()
	p2 := NewPeer("864789012345678", c)
	if old := r.Register(p2); old != p1 {
		t.Fatalf("duplicate register did not return old peer")
	}
	if r.Get("864789012345678") != p2 {
		t.Fatal("newest peer must win")
	}
	if got := r.Len(); got != 1 {
		t.Fatalf("len after replace = %d", got)
	}

	// Removing the stale peer must not evict the new one.
	if r.Remove(p1) {
		t.Fatal("stale peer removed the active session")
	}
	if r.Remove(p2) != true || r.Len() != 0 {
		t.Fatal("active peer not removed")
	}
}

func TestPeerSendAndSerial(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	p := NewPeer("864789012345678", a)

	if s := p.NextSerial(); s != 1 {
		t.Fatalf("serial = %d", s)
	}
	go func() {
		buf := make([]byte, 4)
		b.Read(buf)
	}()
	if err := p.Send([]byte{1, 2, 3, 4}); err != nil {
		t.Fatalf("Send: %v", err)
	}
}

func TestCloseAll(t *testing.T) {
	r := NewRegistry()
	a, b := net.Pipe()
	defer b.Close()
	r.Register(NewPeer("864789012345678", a))
	if err := r.CloseAll(); err != nil {
		t.Fatalf("CloseAll: %v", err)
	}
	if r.Len() != 0 {
		t.Fatal("registry not cleared")
	}
}
