package saml

import (
	"sync"
	"time"
)

// ReplayGuard records assertion IDs so that one assertion identifies once.
//
// A bearer assertion is a bearer credential for its whole validity window.
// Signature verification says the identity provider minted it; only this says
// it has not already been spent.
type ReplayGuard interface {
	// Observe records (issuer, assertionID) until expiry and reports whether
	// it was already recorded. It must record and report atomically: a guard
	// that checks and then writes admits both halves of a concurrent pair.
	Observe(issuer, assertionID string, expiry time.Time) (bool, error)
}

// NoReplayGuard returns a guard that records nothing and reports nothing seen.
//
// It exists so that opting out is a named call a reviewer can grep for, rather
// than a nil field. The only legitimate caller is offline diagnosis, where
// there is no flow to replay into.
func NoReplayGuard() ReplayGuard { return noReplayGuard{} }

type noReplayGuard struct{}

func (noReplayGuard) Observe(string, string, time.Time) (bool, error) { return false, nil }

// MemoryReplayGuard is a process-local guard for single-process deployments
// and tests. A durable deployment supplies a store-backed guard instead.
type MemoryReplayGuard struct {
	now  func() time.Time
	mu   sync.Mutex
	seen map[string]time.Time
}

// NewMemoryReplayGuard returns an empty in-memory guard.
func NewMemoryReplayGuard(now func() time.Time) *MemoryReplayGuard {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &MemoryReplayGuard{now: now, seen: map[string]time.Time{}}
}

// Observe implements ReplayGuard.
func (g *MemoryReplayGuard) Observe(issuer, assertionID string, expiry time.Time) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	current := g.now().UTC()
	for key, at := range g.seen {
		if at.Before(current) {
			delete(g.seen, key)
		}
	}
	// Length-framed so that no two (issuer, id) pairs share a key.
	key := replayKey(issuer, assertionID)
	if _, duplicate := g.seen[key]; duplicate {
		return true, nil
	}
	g.seen[key] = expiry.UTC()
	return false, nil
}

func replayKey(issuer, assertionID string) string {
	return itoa(len(issuer)) + ":" + issuer + ":" + itoa(len(assertionID)) + ":" + assertionID
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
