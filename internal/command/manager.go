package command

import (
	"errors"
	"sync"
	"time"

	"github.com/androxxe/tracker2json/internal/metrics"
)

// ErrQueueFull means the per-IMEI or global pending queue is at its bound.
var ErrQueueFull = errors.New("command: pending queue full")

const maxTotalPending = 10_000

type pending struct {
	text      string
	requestID string
	expiresAt time.Time
}

// Manager holds commands for offline devices. State is intentionally
// in-memory: ADR 001 accepts losing pending commands on restart.
type Manager struct {
	mu         sync.Mutex
	items      map[string][]pending
	ttl        time.Duration
	maxPerIMEI int
	total      int
	metrics    *metrics.Metrics
	now        func() time.Time
}

// NewManager creates a pending command manager.
func NewManager(ttl time.Duration, maxPerIMEI int, m *metrics.Metrics, now func() time.Time) *Manager {
	if now == nil {
		now = time.Now
	}
	if maxPerIMEI <= 0 {
		maxPerIMEI = 32
	}
	return &Manager{
		items:      make(map[string][]pending),
		ttl:        ttl,
		maxPerIMEI: maxPerIMEI,
		metrics:    m,
		now:        now,
	}
}

// Enqueue stores a command and returns its expiry time.
func (m *Manager) Enqueue(imei, text, requestID string) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.expireLocked(imei)
	if len(m.items[imei]) >= m.maxPerIMEI || m.total >= maxTotalPending {
		return time.Time{}, ErrQueueFull
	}
	expires := m.now().Add(m.ttl)
	m.items[imei] = append(m.items[imei], pending{text: text, requestID: requestID, expiresAt: expires})
	m.total++
	m.updateGaugeLocked()
	return expires, nil
}

// Deliver flushes all pending commands for an IMEI in FIFO order. It stops at
// the first send failure and keeps the unsent commands for the next reconnect.
// The network write happens without the lock held.
func (m *Manager) Deliver(imei string, send func(text string) error) int {
	m.mu.Lock()
	m.expireLocked(imei)
	queue := m.items[imei]
	delete(m.items, imei)
	m.updateGaugeLocked()
	m.mu.Unlock()

	sent := 0
	for len(queue) > 0 {
		if err := send(queue[0].text); err != nil {
			break
		}
		queue = queue[1:]
		sent++
	}

	m.mu.Lock()
	m.total -= sent
	if len(queue) > 0 {
		// Unsent commands keep their original order ahead of anything that
		// arrived while the socket write was in flight. Trim to the per-device
		// bound if a burst arrived during the write.
		combined := append(queue, m.items[imei]...)
		if len(combined) > m.maxPerIMEI {
			dropped := len(combined) - m.maxPerIMEI
			combined = combined[:m.maxPerIMEI]
			m.total -= dropped
			m.metrics.CommandDropped.Add(float64(dropped))
		}
		m.items[imei] = combined
	}
	m.updateGaugeLocked()
	m.mu.Unlock()
	return sent
}

// Sweep drops expired commands and returns how many were removed.
func (m *Manager) Sweep() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	removed := 0
	for imei := range m.items {
		before := len(m.items[imei])
		m.expireLocked(imei)
		removed += before - len(m.items[imei])
		if len(m.items[imei]) == 0 {
			delete(m.items, imei)
		}
	}
	m.updateGaugeLocked()
	return removed
}

// Len returns the number of pending commands across all devices.
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.total
}

func (m *Manager) expireLocked(imei string) {
	q := m.items[imei]
	if len(q) == 0 {
		return
	}
	now := m.now()
	keep := q[:0]
	expired := 0
	for _, item := range q {
		if !item.expiresAt.After(now) {
			expired++
			continue
		}
		keep = append(keep, item)
	}
	if expired > 0 {
		m.total -= expired
		m.metrics.CommandExpired.Add(float64(expired))
	}
	if len(keep) == 0 {
		delete(m.items, imei)
	} else {
		m.items[imei] = keep
	}
}

func (m *Manager) updateGaugeLocked() {
	m.metrics.CommandPending.Set(float64(m.total))
}
