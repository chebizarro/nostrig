// Package abusebudget enforces the repository's signed ceilings on high-cost
// operations.
//
// # Two halves, deliberately different in kind
//
// The CEILING is signed state: a manifest.abuse-budget.v1 entity the repository
// owner publishes, which every enforcer must honour equally. The SPEND is
// operational state: a token bucket recording what this machine has recently
// done, kept in a local file exactly as the relay health record is.
//
// They are separated because they answer different questions and have different
// truth conditions. "How often may this repository be rebuilt" is a shared fact
// two coordinators must agree on, and disagreement is a bug. "How many rebuilds
// has this machine run in the last hour" is a local fact two coordinators are
// expected to disagree about, because they ran different work. Signing the
// spend would require a consensus round for every expensive operation; deriving
// the ceiling locally would let any operator opt out of the owner's limit.
//
// # What enforcement may and may not do
//
// A budget can only REFUSE, and it refuses BEFORE any work begins. Nothing here
// is half-done: the check runs at the entry point, before a generation is
// staged, a file is opened, or an event is signed, so a refusal leaves no
// partial state to clean up. A refusal names the exact ceiling and a
// retry-after, because "rate limited" without a number is not actionable.
//
// A budget never grants. Passing the check does not authorize anything; the
// ordinary authorization path still decides whether the operation may happen at
// all. And no metric influences it: consumption is reported to telemetry, never
// read from it.
package abusebudget

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ErrBudgetExceeded is the sentinel for a refused high-cost operation.
var ErrBudgetExceeded = errors.New("abuse budget exceeded")

// ExceededError states the ceiling that refused an operation and when to retry.
type ExceededError struct {
	Repository string
	Operation  protocol.AbuseBudgetOperation
	// PerHour and Burst are the exact signed ceiling, quoted back so an operator
	// reading the refusal does not have to go and look it up.
	PerHour    int64
	Burst      int64
	RetryAfter time.Duration
	// BudgetEventID is the signed revision that set the ceiling, so the refusal
	// is traceable to the statement that caused it.
	BudgetEventID string
}

func (e *ExceededError) Error() string {
	seconds := int64(math.Ceil(e.RetryAfter.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	return fmt.Sprintf(
		"%s: %s is limited to %d/hour with a burst of %d by signed budget %s for %s; retry after %ds",
		ErrBudgetExceeded, e.Operation, e.PerHour, e.Burst, shortID(e.BudgetEventID), e.Repository, seconds)
}

func (e *ExceededError) Unwrap() error { return ErrBudgetExceeded }

func shortID(value string) string {
	if len(value) <= 12 {
		if value == "" {
			return "(unknown)"
		}
		return value
	}
	return value[:12]
}

// Decision is the outcome of one budget check.
type Decision struct {
	// Enforced is false when the repository declared no ceiling for this
	// operation. It is reported rather than inferred from Allowed, because "no
	// budget exists" and "the budget allowed it" are different facts and an
	// operator looking at a graph needs to tell them apart.
	Enforced  bool
	Allowed   bool
	Remaining float64
	PerHour   int64
	Burst     int64
	// BudgetEventID is the signed revision consulted, empty when none exists.
	BudgetEventID string
	RetryAfter    time.Duration
}

// BudgetSource resolves the current signed ceiling table for a repository.
type BudgetSource interface {
	AbuseBudget(ctx context.Context, repository string) (protocol.AbuseBudgetV1, string, bool, error)
}

// IndexBudgetSource reads the ceiling from the active projection generation.
type IndexBudgetSource struct{ Store indexstore.Store }

// AbuseBudget returns the repository's current signed ceiling table.
//
// A missing projection is reported as "no budget", never as an empty budget: an
// index that has not yet seen the repository's budget must not be able to refuse
// every expensive operation by mistaking absence for a ceiling of zero.
func (s IndexBudgetSource) AbuseBudget(ctx context.Context, repository string) (protocol.AbuseBudgetV1, string, bool, error) {
	if s.Store == nil {
		return protocol.AbuseBudgetV1{}, "", false, nil
	}
	var record indexstore.AbuseBudgetRecord
	var found bool
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, active, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !active {
			return err
		}
		record, found, err = tx.AbuseBudget(ctx, repository, generation)
		return err
	})
	if err != nil || !found {
		return protocol.AbuseBudgetV1{}, "", false, err
	}
	return record.AbuseBudget, record.EventID, true, nil
}

// StaticBudgetSource serves a fixed table, for tests and for callers that have
// already resolved the budget.
type StaticBudgetSource struct {
	Budget  protocol.AbuseBudgetV1
	EventID string
	Present bool
}

func (s StaticBudgetSource) AbuseBudget(context.Context, string) (protocol.AbuseBudgetV1, string, bool, error) {
	return s.Budget, s.EventID, s.Present, nil
}

// Options configures a Guard.
type Options struct {
	Source BudgetSource
	Store  *BucketStore
	Now    func() time.Time
	// Observe reports every decision to telemetry. It is a one-way callback:
	// nothing here ever reads a metric back.
	Observe func(repository string, operation protocol.AbuseBudgetOperation, decision Decision)
}

// Guard checks operations against the repository's signed ceilings.
type Guard struct {
	mu      sync.Mutex
	options Options
	buckets map[bucketKey]*bucket
	store   *BucketStore
}

type bucketKey struct {
	Repository string
	Operation  protocol.AbuseBudgetOperation
}

type bucket struct {
	Tokens    float64
	UpdatedAt time.Time
	// Ceiling records the ceiling this bucket was last filled under, so a budget
	// change is visible rather than silently applied to a stale level.
	PerHour int64
	Burst   int64
}

// NewGuard builds a guard, loading any persisted buckets.
func NewGuard(options Options) (*Guard, error) {
	if options.Now == nil {
		options.Now = func() time.Time { return time.Now().UTC() }
	}
	guard := &Guard{options: options, buckets: map[bucketKey]*bucket{}, store: options.Store}
	if guard.store != nil {
		records, err := guard.store.Load()
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			key := bucketKey{Repository: record.Repository, Operation: record.Operation}
			guard.buckets[key] = &bucket{
				Tokens: record.Tokens, UpdatedAt: record.UpdatedAt,
				PerHour: record.PerHour, Burst: record.Burst,
			}
		}
	}
	return guard, nil
}

// Check spends one token against the repository's ceiling for one operation.
//
// It returns an *ExceededError when the ceiling refuses. Callers MUST call it
// before doing any work, and must not treat a refusal as a partial failure:
// nothing has been started when it returns.
func (g *Guard) Check(ctx context.Context, repository string, operation protocol.AbuseBudgetOperation) (Decision, error) {
	if g == nil {
		return Decision{Allowed: true}, nil
	}
	if !protocol.ValidAbuseBudgetOperation(operation) {
		return Decision{}, fmt.Errorf("unknown abuse budget operation %q", operation)
	}
	repository = strings.TrimSpace(repository)
	budget, eventID, present, err := g.resolve(ctx, repository)
	if err != nil {
		return Decision{}, err
	}
	limit, hasLimit := protocol.AbuseBudgetLimit(budget, operation)
	if !present || !hasLimit {
		// No signed ceiling exists for this operation. Absent is unlimited, and
		// deliberately so: inventing a default would start refusing work no
		// operator asked to have refused, on nobody's signature.
		decision := Decision{Enforced: false, Allowed: true}
		g.observe(repository, operation, decision)
		return decision, nil
	}

	key := bucketKey{Repository: repository, Operation: operation}
	now := g.options.Now().UTC()
	var decision Decision

	if g.store != nil {
		// The whole read-modify-write happens under the store's file lock, so two
		// processes cannot each observe the same remaining token and each spend
		// it. The in-memory map is refreshed from the same locked read, which is
		// also why a guard may safely outlive any particular index handle.
		if err := g.store.Update(func(records []BucketRecord) ([]BucketRecord, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.loadLocked(records)
			decision = g.spendLocked(key, limit, eventID, now)
			return g.snapshotLocked(), nil
		}); err != nil {
			return Decision{}, fmt.Errorf("spend abuse budget bucket: %w", err)
		}
	} else {
		g.mu.Lock()
		decision = g.spendLocked(key, limit, eventID, now)
		g.mu.Unlock()
	}

	g.observe(repository, operation, decision)
	if !decision.Allowed {
		return decision, &ExceededError{
			Repository: repository, Operation: operation, PerHour: limit.PerHour, Burst: limit.Burst,
			RetryAfter: decision.RetryAfter, BudgetEventID: eventID,
		}
	}
	return decision, nil
}

func (g *Guard) resolve(ctx context.Context, repository string) (protocol.AbuseBudgetV1, string, bool, error) {
	if g.options.Source == nil {
		return protocol.AbuseBudgetV1{}, "", false, nil
	}
	return g.options.Source.AbuseBudget(ctx, repository)
}

func (g *Guard) observe(repository string, operation protocol.AbuseBudgetOperation, decision Decision) {
	if g.options.Observe != nil {
		g.options.Observe(repository, operation, decision)
	}
}

// loadLocked replaces the in-memory buckets with the freshly read durable ones.
func (g *Guard) loadLocked(records []BucketRecord) {
	g.buckets = make(map[bucketKey]*bucket, len(records))
	for _, record := range records {
		g.buckets[bucketKey{Repository: record.Repository, Operation: record.Operation}] = &bucket{
			Tokens: record.Tokens, UpdatedAt: record.UpdatedAt, PerHour: record.PerHour, Burst: record.Burst,
		}
	}
}

// spendLocked refills and spends one bucket, returning the decision.
func (g *Guard) spendLocked(key bucketKey, limit protocol.AbuseBudgetLimitV1, eventID string, now time.Time) Decision {
	entry := g.buckets[key]
	if entry == nil {
		entry = &bucket{Tokens: float64(limit.Burst), UpdatedAt: now, PerHour: limit.PerHour, Burst: limit.Burst}
		g.buckets[key] = entry
	}
	if entry.PerHour != limit.PerHour || entry.Burst != limit.Burst {
		// The signed ceiling moved. The level is clamped into the new burst
		// rather than refilled: a narrowing budget must take effect immediately,
		// and a widening one must not retroactively refund spending that already
		// happened under the old ceiling.
		if entry.Tokens > float64(limit.Burst) {
			entry.Tokens = float64(limit.Burst)
		}
		entry.PerHour, entry.Burst = limit.PerHour, limit.Burst
	}
	if elapsed := now.Sub(entry.UpdatedAt); elapsed > 0 {
		entry.Tokens += elapsed.Seconds() * float64(limit.PerHour) / 3600
		if entry.Tokens > float64(limit.Burst) {
			entry.Tokens = float64(limit.Burst)
		}
	}
	entry.UpdatedAt = now

	decision := Decision{Enforced: true, PerHour: limit.PerHour, Burst: limit.Burst, BudgetEventID: eventID}
	if entry.Tokens >= 1 {
		entry.Tokens--
		decision.Allowed = true
		decision.Remaining = entry.Tokens
		return decision
	}
	decision.Remaining = entry.Tokens
	missing := 1 - entry.Tokens
	decision.RetryAfter = time.Duration(missing * 3600 / float64(limit.PerHour) * float64(time.Second))
	if decision.RetryAfter < time.Second {
		decision.RetryAfter = time.Second
	}
	return decision
}

func (g *Guard) snapshotLocked() []BucketRecord {
	records := make([]BucketRecord, 0, len(g.buckets))
	for key, entry := range g.buckets {
		records = append(records, BucketRecord{
			Repository: key.Repository, Operation: key.Operation, Tokens: entry.Tokens,
			UpdatedAt: entry.UpdatedAt, PerHour: entry.PerHour, Burst: entry.Burst,
		})
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Repository != records[j].Repository {
			return records[i].Repository < records[j].Repository
		}
		return records[i].Operation < records[j].Operation
	})
	return records
}

// Snapshot returns the current bucket levels, for diagnostics and tests.
func (g *Guard) Snapshot() []BucketRecord {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.snapshotLocked()
}
