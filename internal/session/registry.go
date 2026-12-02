package session

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Peer is one authenticated device connection. Writes are serialised because
// ACKs and server commands share the same TCP stream.
type Peer struct {
	IMEI string
	conn net.Conn

	writeMu      sync.Mutex
	serial       atomic.Uint32
	stateMu      sync.Mutex
	ignition     bool
	ignitionSeen bool
	batteryV     float64
	batterySeen  bool
}

// NewPeer wraps a connection that has completed login.
func NewPeer(imei string, conn net.Conn) *Peer {
	return &Peer{IMEI: imei, conn: conn}
}

// Send writes one complete frame.
func (p *Peer) Send(frame []byte) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if err := p.conn.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	_, err := p.conn.Write(frame)
	return err
}

// NextSerial returns the next server-side message serial number.
func (p *Peer) NextSerial() uint16 {
	return uint16(p.serial.Add(1))
}

// SetIgnition records the last ACC state reported by the device.
func (p *Peer) SetIgnition(on bool) {
	p.stateMu.Lock()
	p.ignition = on
	p.ignitionSeen = true
	p.stateMu.Unlock()
}

// LastIgnition returns the last ACC state, if the device has reported one.
func (p *Peer) LastIgnition() (bool, bool) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	return p.ignition, p.ignitionSeen
}

// SetBatteryV records the last battery voltage reported by the device.
func (p *Peer) SetBatteryV(v float64) {
	p.stateMu.Lock()
	p.batteryV = v
	p.batterySeen = true
	p.stateMu.Unlock()
}

// LastBatteryV returns the last battery voltage, if reported.
func (p *Peer) LastBatteryV() (float64, bool) {
	p.stateMu.Lock()
	defer p.stateMu.Unlock()
	return p.batteryV, p.batterySeen
}

// Close closes the underlying connection.
func (p *Peer) Close() error {
	return p.conn.Close()
}

// RemoteAddr returns the device address for logs.
func (p *Peer) RemoteAddr() string {
	return p.conn.RemoteAddr().String()
}

// Registry maps IMEI to its active connection and rejects duplicate logins by
// replacing the old connection (the newest session wins).
type Registry struct {
	mu    sync.RWMutex
	peers map[string]*Peer
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{peers: make(map[string]*Peer)}
}

// Register adds p and returns the previous peer for the same IMEI, if any.
func (r *Registry) Register(p *Peer) *Peer {
	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.peers[p.IMEI]
	r.peers[p.IMEI] = p
	return old
}

// Remove deletes p only if it is still the active peer for its IMEI.
func (r *Registry) Remove(p *Peer) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.peers[p.IMEI] != p {
		return false
	}
	delete(r.peers, p.IMEI)
	return true
}

// Get returns the active peer for an IMEI.
func (r *Registry) Get(imei string) *Peer {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.peers[imei]
}

// Len returns the number of active device sessions.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.peers)
}

// CloseAll closes every active peer. It is used during graceful shutdown.
func (r *Registry) CloseAll() error {
	r.mu.Lock()
	peers := make([]*Peer, 0, len(r.peers))
	for _, p := range r.peers {
		peers = append(peers, p)
	}
	r.peers = make(map[string]*Peer)
	r.mu.Unlock()

	var errs []error
	for _, p := range peers {
		if err := p.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
