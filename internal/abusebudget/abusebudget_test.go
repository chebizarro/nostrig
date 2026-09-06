package abusebudget

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const testRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:budget"

func budgetWith(limits ...protocol.AbuseBudgetLimitV1) StaticBudgetSource {
	return StaticBudgetSource{
		Present: true, EventID: strings.Repeat("b", 64),
		Budget: protocol.AbuseBudgetV1{
			Schema: protocol.SchemaAbuseBudgetV1, Repository: testRepository, Limits: limits,
		},
	}
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time          { return c.now }
func (c *clock) advance(d time.Duration) { c.now = c.now.Add(d) }

func newGuard(t *testing.T, source BudgetSource, clk *clock, store *BucketStore) *Guard {
	t.Helper()
	guard, err := NewGuard(Options{Source: source, Store: store, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	return guard
}

// A repository that declared no budget is not thereby refused everything.
// Absent is unlimited, and the decision says so rather than implying a ceiling
// allowed it.
func TestAbsentBudgetIsUnlimitedAndSaysSo(t *testing.T) {
	clk := &clock{now: time.Unix(1_800_000_000, 0).UTC()}
	guard := newGuard(t, StaticBudgetSource{}, clk, nil)
	for i := 0; i < 100; i++ {
		decision, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpBackupCreate)
		if err != nil {
			t.Fatalf("check %d: %v", i, err)
		}
		if !decision.Allowed || decision.Enforced {
			t.Fatalf("decision=%+v, want an allowed unenforced check", decision)
		}
	}
}

// The exhausted refusal names the exact signed ceiling and a retry-after, and
// leaves nothing half-done.
func TestExhaustedBudgetRefusesWithTheCeilingStated(t *testing.T) {
	clk := &clock{now: time.Unix(1_800_000_000, 0).UTC()}
	guard := newGuard(t, budgetWith(protocol.AbuseBudgetLimitV1{
		Operation: protocol.AbuseOpIndexRebuild, PerHour: 60, Burst: 2,
	}), clk, nil)

	for i := 0; i < 2; i++ {
		if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpIndexRebuild); err != nil {
			t.Fatalf("burst spend %d: %v", i, err)
		}
	}
	decision, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpIndexRebuild)
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err=%v, want a budget refusal", err)
	}
	if decision.Allowed {
		t.Fatalf("decision=%+v, want a refusal", decision)
	}
	var exceeded *ExceededError
	if !errors.As(err, &exceeded) {
		t.Fatalf("err=%v, want an ExceededError", err)
	}
	if exceeded.PerHour != 60 || exceeded.Burst != 2 {
		t.Fatalf("exceeded=%+v, want the signed ceiling quoted back", exceeded)
	}
	if exceeded.RetryAfter <= 0 {
		t.Fatalf("retry_after=%s, want a positive wait", exceeded.RetryAfter)
	}
	message := err.Error()
	for _, want := range []string{"index-rebuild", "60/hour", "burst of 2", "retry after", testRepository} {
		if !strings.Contains(message, want) {
			t.Fatalf("refusal %q does not state %q", message, want)
		}
	}
}

// The bucket refills at the signed rate, so a budget is a rate limit rather
// than a lifetime quota.
func TestBudgetReplenishesAfterCooldown(t *testing.T) {
	clk := &clock{now: time.Unix(1_800_000_000, 0).UTC()}
	guard := newGuard(t, budgetWith(protocol.AbuseBudgetLimitV1{
		Operation: protocol.AbuseOpBackupCreate, PerHour: 60, Burst: 1,
	}), clk, nil)

	if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpBackupCreate); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpBackupCreate); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err=%v, want the second call refused", err)
	}
	// 60/hour is one per minute.
	clk.advance(61 * time.Second)
	if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpBackupCreate); err != nil {
		t.Fatalf("after cooldown: %v", err)
	}
	// And it never banks more than the burst.
	clk.advance(10 * time.Hour)
	if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpBackupCreate); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpBackupCreate); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err=%v, want the burst to cap an idle repository's banking", err)
	}
}

// A budget that resets on restart is not a budget: a crash-looping process
// would refill its allowance on every start.
func TestBudgetSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "abuse-budget.json")
	clk := &clock{now: time.Unix(1_800_000_000, 0).UTC()}
	source := budgetWith(protocol.AbuseBudgetLimitV1{
		Operation: protocol.AbuseOpEpochRotation, PerHour: 1, Burst: 1,
	})

	store, err := OpenBucketStore(path)
	if err != nil {
		t.Fatal(err)
	}
	guard := newGuard(t, source, clk, store)
	if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpEpochRotation); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenBucketStore(path)
	if err != nil {
		t.Fatal(err)
	}
	restarted := newGuard(t, source, clk, reopened)
	if _, err := restarted.Check(context.Background(), testRepository, protocol.AbuseOpEpochRotation); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err=%v, want the spend to survive the restart", err)
	}
	// The refill clock survives too: the bucket is not frozen by the reload.
	clk.advance(time.Hour + time.Minute)
	if _, err := restarted.Check(context.Background(), testRepository, protocol.AbuseOpEpochRotation); err != nil {
		t.Fatalf("after restart cooldown: %v", err)
	}
}

// Narrowing a signed ceiling takes effect immediately, and widening one does
// not retroactively refund spending that already happened.
func TestCeilingChangeClampsRatherThanRefills(t *testing.T) {
	clk := &clock{now: time.Unix(1_800_000_000, 0).UTC()}
	wide := budgetWith(protocol.AbuseBudgetLimitV1{
		Operation: protocol.AbuseOpIndexRebuild, PerHour: 60, Burst: 10,
	})
	guard := newGuard(t, wide, clk, nil)
	for i := 0; i < 10; i++ {
		if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpIndexRebuild); err != nil {
			t.Fatalf("spend %d: %v", i, err)
		}
	}
	// Owner narrows the ceiling. The spent bucket must not be refilled to the
	// new burst.
	guard.options.Source = budgetWith(protocol.AbuseBudgetLimitV1{
		Operation: protocol.AbuseOpIndexRebuild, PerHour: 60, Burst: 2,
	})
	if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpIndexRebuild); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("err=%v, want the narrowed ceiling to still refuse a spent bucket", err)
	}
}

// Two guards sharing one bucket document must not each spend the same token.
//
// This is the property that separates a budget from a suggestion: the read, the
// arithmetic, and the write all happen under one file lock, so a second
// enforcer -- another command, another process -- observes the spend rather
// than the level that preceded it.
func TestConcurrentGuardsCannotDoubleSpendOneToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "abuse-budget.json")
	clk := &clock{now: time.Unix(1_800_000_000, 0).UTC()}
	source := budgetWith(protocol.AbuseBudgetLimitV1{
		Operation: protocol.AbuseOpBackupCreate, PerHour: 1, Burst: 4,
	})

	guards := make([]*Guard, 0, 8)
	for i := 0; i < 8; i++ {
		store, err := OpenBucketStore(path)
		if err != nil {
			t.Fatal(err)
		}
		guards = append(guards, newGuard(t, source, clk, store))
	}

	var mu sync.Mutex
	allowed := 0
	var wait sync.WaitGroup
	for _, guard := range guards {
		wait.Add(1)
		go func(guard *Guard) {
			defer wait.Done()
			for i := 0; i < 4; i++ {
				if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseOpBackupCreate); err == nil {
					mu.Lock()
					allowed++
					mu.Unlock()
				}
			}
		}(guard)
	}
	wait.Wait()

	// The burst is four and the clock never advances, so exactly four spends may
	// succeed no matter how many enforcers raced for them.
	if allowed != 4 {
		t.Fatalf("allowed=%d across 8 concurrent guards, want exactly the burst of 4", allowed)
	}
}

// An operation outside the closed vocabulary is a programming error, not a
// silent allow.
func TestUnknownOperationIsRefusedOutright(t *testing.T) {
	clk := &clock{now: time.Unix(1_800_000_000, 0).UTC()}
	guard := newGuard(t, StaticBudgetSource{}, clk, nil)
	if _, err := guard.Check(context.Background(), testRepository, protocol.AbuseBudgetOperation("mine-bitcoin")); err == nil {
		t.Fatal("an unknown operation was checked as if it were budgetable")
	}
}

// Every operation in the closed vocabulary must be enforceable end to end.
// A vocabulary member nothing can spend is a ceiling nobody honours.
func TestEveryVocabularyOperationIsEnforceable(t *testing.T) {
	clk := &clock{now: time.Unix(1_800_000_000, 0).UTC()}
	limits := make([]protocol.AbuseBudgetLimitV1, 0, len(protocol.AbuseBudgetOperations()))
	for _, operation := range protocol.AbuseBudgetOperations() {
		limits = append(limits, protocol.AbuseBudgetLimitV1{Operation: operation, PerHour: 60, Burst: 1})
	}
	guard := newGuard(t, budgetWith(limits...), clk, nil)
	for _, operation := range protocol.AbuseBudgetOperations() {
		decision, err := guard.Check(context.Background(), testRepository, operation)
		if err != nil || !decision.Enforced || !decision.Allowed {
			t.Fatalf("%s: decision=%+v err=%v", operation, decision, err)
		}
		if _, err := guard.Check(context.Background(), testRepository, operation); !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("%s: err=%v, want the second spend refused", operation, err)
		}
	}
}
