package graphql

import (
	"container/heap"
	"strings"
	"sync"
	"time"
)

// MaxReplayCacheEntries bounds the replay cache. It is a ceiling rather than a
// target: a deployment sized so that legitimate traffic fills it is a
// deployment whose freshness window is too wide, not one that needs a bigger
// cache.
const MaxReplayCacheEntries = 100_000

// ReplayCache remembers the authorization events this process has already
// admitted, so a captured request cannot be replayed inside its freshness
// window.
//
// It is process-local. A horizontally scaled deployment must terminate
// authentication behind a single instance, sticky routing, or a shared replay
// barrier; a distributed backend is deliberately not implemented here rather
// than approximated, because an approximate replay barrier is one that admits
// replays under exactly the conditions an attacker chooses.
type ReplayCache struct {
	mu      sync.Mutex
	entries map[string]time.Time
	expiry  replayHeap
	limit   int
}

// NewReplayCache builds a cache bounded at limit entries.
func NewReplayCache(limit int) *ReplayCache {
	if limit <= 0 || limit > MaxReplayCacheEntries {
		limit = MaxReplayCacheEntries
	}
	return &ReplayCache{entries: make(map[string]time.Time), limit: limit}
}

// Admit records an identifier if it has not been seen, and reports whether the
// request may proceed.
//
// The insert is the admission: checking and inserting under one lock is what
// makes two concurrent replays of one captured request resolve to one
// acceptance and one refusal rather than two acceptances.
func (c *ReplayCache) Admit(id string, now time.Time, ttl time.Duration) error {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return apiError(CodeUnauthenticated, "the authorization event carries no identifier")
	}
	if ttl <= 0 {
		ttl = time.Minute
	}
	now = now.UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictExpiredLocked(now)
	if _, seen := c.entries[id]; seen {
		return apiError(CodeUnauthenticated,
			"this authorization event has already been used; each request must be signed once")
	}
	if len(c.entries) >= c.limit {
		// Full capacity fails closed. Evicting an unexpired identifier to make
		// room would create, on demand, exactly the window a replay needs --
		// and an attacker who can fill the cache chooses when that window
		// opens.
		return apiError(CodeUnauthenticated,
			"the authentication replay cache is at capacity; retry shortly")
	}
	expires := now.Add(ttl)
	c.entries[id] = expires
	heap.Push(&c.expiry, replayEntry{id: id, expires: expires})
	return nil
}

// Len reports the current entry count. It exists for readiness reporting and
// tests; it never exposes an identifier.
func (c *ReplayCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *ReplayCache) evictExpiredLocked(now time.Time) {
	for c.expiry.Len() != 0 {
		next := c.expiry[0]
		if next.expires.After(now) {
			return
		}
		heap.Pop(&c.expiry)
		// The map is authoritative: an identifier re-admitted after expiry has
		// a later deadline, and popping the stale heap entry must not remove
		// the live one.
		if expires, ok := c.entries[next.id]; ok && !expires.After(now) {
			delete(c.entries, next.id)
		}
	}
}

type replayEntry struct {
	id      string
	expires time.Time
}

type replayHeap []replayEntry

func (h replayHeap) Len() int           { return len(h) }
func (h replayHeap) Less(i, j int) bool { return h[i].expires.Before(h[j].expires) }
func (h replayHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *replayHeap) Push(value any)    { *h = append(*h, value.(replayEntry)) }
func (h *replayHeap) Pop() any {
	old := *h
	last := old[len(old)-1]
	*h = old[:len(old)-1]
	return last
}
