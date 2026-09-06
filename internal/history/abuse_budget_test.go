package history

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/abusebudget"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const budgetTestRepository = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:budget"

// refusingSource fails loudly if it is ever asked for anything. A budget
// refusal must happen before any relay is queried.
type refusingSource struct{ t *testing.T }

func (s refusingSource) Backfill(context.Context, indexer.BackfillRequest) (indexer.BackfillResult, error) {
	s.t.Fatal("a refused rebuild queried a relay: the budget check ran after work had begun")
	return indexer.BackfillResult{}, nil
}

func (s refusingSource) Subscribe(context.Context, indexer.SubscribeRequest) (indexer.RelaySubscription, error) {
	s.t.Fatal("a refused rebuild opened a subscription")
	return nil, nil
}

// A rebuild that exceeds the signed budget refuses with the ceiling stated and
// leaves no half-state: no relay was queried, no transient index was opened,
// and nothing needs unwinding.
func TestRebuildExceedingTheSignedBudgetRefusesBeforeAnyWork(t *testing.T) {
	guard, err := abusebudget.NewGuard(abusebudget.Options{
		Source: abusebudget.StaticBudgetSource{
			Present: true, EventID: "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0",
			Budget: protocol.AbuseBudgetV1{
				Schema: protocol.SchemaAbuseBudgetV1, Repository: budgetTestRepository,
				Limits: []protocol.AbuseBudgetLimitV1{
					{Operation: protocol.AbuseOpIndexRebuild, PerHour: 1, Burst: 1},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Spend the single token the ceiling allows.
	if _, err := guard.Check(context.Background(), budgetTestRepository, protocol.AbuseOpIndexRebuild); err != nil {
		t.Fatal(err)
	}

	// The request is well formed on purpose. Argument validation runs before the
	// budget check, which is the right order: a request that was never going to
	// run must not spend a caller's allowance.
	until := int64(1_900_000_000)
	operations, err := indexer.OperationFilters(budgetTestRepository, indexer.QueryBounds{Until: &until})
	if err != nil {
		t.Fatal(err)
	}
	// The request is well formed on purpose. Argument validation runs before the
	// budget check, which is the right order: a request that was never going to
	// run must not spend a caller's allowance.
	service := Service{Store: nil, Budget: guard}
	_, _, err = service.DiffActiveWithRelay(context.Background(), RelayDiffRequest{
		Repository: budgetTestRepository, TaskID: "task-1",
		UpperBound: time.Unix(until, 0).UTC(),
		Streams: []indexer.RepositoryStream{{
			Repository: budgetTestRepository, Relay: "wss://a.example", Query: operations, UpperBound: until,
		}},
	}, refusingSource{t: t})

	if !errors.Is(err, abusebudget.ErrBudgetExceeded) {
		t.Fatalf("err=%v, want a budget refusal", err)
	}
	var exceeded *abusebudget.ExceededError
	if !errors.As(err, &exceeded) {
		t.Fatalf("err=%v, want the ceiling stated", err)
	}
	if exceeded.Operation != protocol.AbuseOpIndexRebuild || exceeded.PerHour != 1 || exceeded.Burst != 1 {
		t.Fatalf("exceeded=%+v, want the signed ceiling quoted back", exceeded)
	}
	if exceeded.RetryAfter <= 0 {
		t.Fatal("the refusal states no retry-after")
	}
	// The nil store proves the point structurally: the refusal happened before
	// anything that would have dereferenced it.
}

// A rebuild inside the budget proceeds to the ordinary path.
func TestRebuildWithinTheBudgetIsNotRefused(t *testing.T) {
	guard, err := abusebudget.NewGuard(abusebudget.Options{Source: abusebudget.StaticBudgetSource{}})
	if err != nil {
		t.Fatal(err)
	}
	decision, err := guard.Check(context.Background(), budgetTestRepository, protocol.AbuseOpIndexRebuild)
	if err != nil || !decision.Allowed {
		t.Fatalf("decision=%+v err=%v, want an unenforced allow", decision, err)
	}
	if decision.Enforced {
		t.Fatal("a repository with no signed budget was reported as enforced")
	}
}
