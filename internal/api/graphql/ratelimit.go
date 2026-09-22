package graphql

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"time"
)

// Per-installation rate limiting.
//
// DECISION: a rate limit is OPERATIONAL CONFIGURATION, not signed state. Three
// reasons, and the third is the one that settles it:
//
//   - A limit describes THIS SERVICE'S capacity, not the repository's shared
//     truth. Two coordinators on different hardware must be allowed different
//     limits; signing one would force the smaller one to either lie about what
//     it can serve or fail requests the signed state said were fine.
//   - It changes with capacity planning, not with authorization. Signed state
//     that moves for operational reasons drags a revision pin, a projection,
//     and a replay story behind every capacity change.
//   - A limit can only ever REFUSE. Signed state exists to make authority
//     verifiable against a shared record; nothing here grants anything, so
//     there is nothing for a verifier to check. Signing a refusal would be
//     ceremony without a property.
//
// If a future revision needs PER-APP limits that a repository owner sets and
// every coordinator must honour, that is a different claim -- it grants an app
// more than the default -- and it belongs in signed state under a new schema
// name, pinned by the installation exactly as the scope profile is. It is
// deliberately not built here.
//
// SCOPE: the bucket key is (repository, installation grant event ID). Anonymous
// and unauthenticated traffic is NOT the target and is not limited here; this
// API has no anonymous path at all, and abuse budgets for unauthenticated
// traffic belong to the operational-hardening workstream.

// Frozen rate-limit bounds. An operator may narrow them; nothing may widen
// them, because these are the ceilings the published contract states.
const (
	// DefaultInstallationRequestsPerMinute is the sustained rate one
	// installation may spend.
	DefaultInstallationRequestsPerMinute = 600
	// DefaultInstallationBurst is how much an idle installation may bank. A
	// burst smaller than one request would refuse the first request of every
	// idle client.
	DefaultInstallationBurst = 60
	// MaxInstallationRequestsPerMinute and MaxInstallationBurst are the frozen
	// ceilings.
	MaxInstallationRequestsPerMinute = 6000
	MaxInstallationBurst             = 600
	// MaxTrackedInstallations bounds the bucket table. Reaching it evicts the
	// longest-idle bucket, which can only ever GIVE a caller allowance back --
	// eviction must never be a way to deny.
	MaxTrackedInstallations = 4096
)

// RateLimitConfig is the operator-facing configuration.
type RateLimitConfig struct {
	// RequestsPerMinute and Burst are per installation. Zero means the frozen
	// default; a value above the ceiling is a configuration error.
	RequestsPerMinute int `json:"requests_per_minute" yaml:"requests_per_minute"`
	Burst             int `json:"burst" yaml:"burst"`
	// Disabled turns the limiter off entirely. It exists for a single-tenant
	// deployment that bounds its callers elsewhere, and it is explicit because
	// silently unlimited is not a state an operator should reach by accident.
	Disabled bool `json:"disabled" yaml:"disabled"`
}

func (c RateLimitConfig) withDefaults() RateLimitConfig {
	if c.RequestsPerMinute <= 0 {
		c.RequestsPerMinute = DefaultInstallationRequestsPerMinute
	}
	if c.Burst <= 0 {
		c.Burst = DefaultInstallationBurst
	}
	return c
}

// Validate refuses a configuration above the published ceilings.
func (c RateLimitConfig) Validate() error {
	resolved := c.withDefaults()
	if resolved.RequestsPerMinute > MaxInstallationRequestsPerMinute {
		return fmt.Errorf("installation rate %d/min exceeds the contract maximum %d/min",
			resolved.RequestsPerMinute, MaxInstallationRequestsPerMinute)
	}
	if resolved.Burst > MaxInstallationBurst {
		return fmt.Errorf("installation burst %d exceeds the contract maximum %d",
			resolved.Burst, MaxInstallationBurst)
	}
	return nil
}

// InstallationKey identifies one bucket.
//
// The grant event ID is the identity rather than the app or the service key,
// because rotating an installation (revoke plus install, per the installation
// flow) MUST reset the budget: the new grant is a new authorization, and
// carrying a spent budget across it would let an exhausted installation be
// punished for its predecessor -- or, worse, let a fresh one inherit an
// allowance it never earned.
type InstallationKey struct {
	Repository string
	GrantID    string
}

// RateLimiter is a token bucket per installation.
type RateLimiter struct {
	config RateLimitConfig
	now    func() time.Time

	mu      sync.Mutex
	buckets map[InstallationKey]*tokenBucket
}

type tokenBucket struct {
	tokens   float64
	lastSeen time.Time
}

// NewRateLimiter builds a limiter, refusing a configuration above the ceilings.
func NewRateLimiter(config RateLimitConfig, now func() time.Time) (*RateLimiter, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &RateLimiter{
		config: config.withDefaults(), now: now,
		buckets: make(map[InstallationKey]*tokenBucket),
	}, nil
}

// RateLimitedMessage is the exact refusal wording, in one place so the API, the
// documentation, and the tests cannot spell it three ways.
func RateLimitedMessage(retryAfter time.Duration) string {
	return fmt.Sprintf("rate-limited, retry after %ds", retryAfterSeconds(retryAfter))
}

// retryAfterSeconds is the whole-second retry hint, computed in one place so the
// human message and the machine retry_after_seconds extension can never round
// differently.
func retryAfterSeconds(retryAfter time.Duration) int {
	seconds := int(math.Ceil(retryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return seconds
}

// Allow spends one token for an installation.
//
// A nil limiter allows: a deployment that did not configure one is not thereby
// refusing everything. A disabled limiter allows for the same reason, and says
// so explicitly in configuration rather than by omission.
func (l *RateLimiter) Allow(key InstallationKey) error {
	if l == nil || l.config.Disabled {
		return nil
	}
	if key.Repository == "" || key.GrantID == "" {
		// Without an installation identity there is no bucket to spend from.
		// Refusing here would rate-limit every ordinary human caller; this
		// limiter's scope is installations and nothing else.
		return nil
	}
	now := l.now().UTC()
	perSecond := float64(l.config.RequestsPerMinute) / 60
	burst := float64(l.config.Burst)

	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, ok := l.buckets[key]
	if !ok {
		l.evictIfFullLocked(now)
		bucket = &tokenBucket{tokens: burst, lastSeen: now}
		l.buckets[key] = bucket
	}
	if elapsed := now.Sub(bucket.lastSeen).Seconds(); elapsed > 0 {
		bucket.tokens = math.Min(burst, bucket.tokens+elapsed*perSecond)
	}
	bucket.lastSeen = now
	if bucket.tokens < 1 {
		// The honest wait is the time until one whole token exists. Reporting
		// a shorter one would invite a retry that is refused again.
		wait := time.Duration(((1 - bucket.tokens) / perSecond) * float64(time.Second))
		return &Error{
			Code:        CodeRateLimited,
			Message:     RateLimitedMessage(wait),
			Remediation: "this installation has spent its request budget; retry after the stated interval",
			RetryAfter:  wait,
		}
	}
	bucket.tokens--
	return nil
}

// evictIfFullLocked drops the longest-idle bucket when the table is full.
//
// Eviction restores a full bucket to whoever is evicted, so it can only ever be
// generous. An eviction policy that could deny would make memory pressure into
// an authorization outcome.
func (l *RateLimiter) evictIfFullLocked(now time.Time) {
	if len(l.buckets) < MaxTrackedInstallations {
		return
	}
	keys := make([]InstallationKey, 0, len(l.buckets))
	for key := range l.buckets {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		left, right := l.buckets[keys[i]], l.buckets[keys[j]]
		if !left.lastSeen.Equal(right.lastSeen) {
			return left.lastSeen.Before(right.lastSeen)
		}
		if keys[i].Repository != keys[j].Repository {
			return keys[i].Repository < keys[j].Repository
		}
		return keys[i].GrantID < keys[j].GrantID
	})
	delete(l.buckets, keys[0])
}

// Tracked reports how many buckets exist, for operational visibility.
func (l *RateLimiter) Tracked() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}
