package opshardening

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/abusebudget"
	"github.com/chebizarro/nostrig/internal/backup"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// JOURNEY 3 — abuse budget enforcement on a high-cost operation.
//
// The budget is a real owner-signed entity, published as a real kind-30910
// event, ingested through the real authorizer, and read back from the real
// projection. Nothing about the ceiling is configured locally; the whole point
// is that the repository's owner set it and every enforcer honours it.
//
// The assertions are the ones that make a ceiling a ceiling: it refuses BEFORE
// any work, it names the exact ceiling and a retry-after, it leaves no
// half-state, and it replenishes.
func TestJourney3SignedAbuseBudgetRefusesAHighCostOperation(t *testing.T) {
	journey(t, 3, "a signed abuse budget refuses a high-cost operation with the ceiling stated")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "budget")
	w.publishBatch(t, 2)
	fetcher := &policyFetcher{events: []*gonostr.Event{w.policy}}
	relays := []string{"wss://a.example"}

	machine := openWorkspace(t, filepath.Join(root, "index"), fetcher, relays, indexer.Options{})
	defer machine.close()
	machine.ingestAll(t, w.operations, relays[0])

	// --- The owner publishes a budget: one backup per hour, burst of one. ---
	budget := protocol.AbuseBudgetV1{
		Schema: protocol.SchemaAbuseBudgetV1, Repository: w.repository,
		Policy: w.policyCoordinate, PolicyEventID: w.policy.ID.Hex(),
		Limits: []protocol.AbuseBudgetLimitV1{
			{Operation: protocol.AbuseOpBackupCreate, PerHour: 1, Burst: 1},
		},
	}
	canonical, err := protocol.CanonicalAbuseBudgetV1(budget)
	if err != nil {
		t.Fatal(err)
	}
	budgetEvent, err := manifestnostr.BuildAbuseBudgetEntityEvent(canonical, time.Unix(200, 0))
	if err != nil {
		t.Fatal(err)
	}
	machine.ingestAll(t, []*gonostr.Event{w.signedEntity(t, budgetEvent)}, relays[0])
	machine.recordCoverage(t, w.repository, relays, indexstore.CompletenessComplete, "")
	machine.rebuild(t, w.repository)

	// The budget is being served as signed state, not local configuration.
	var record indexstore.AbuseBudgetRecord
	var found bool
	if err := machine.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.AbuseBudget(ctx, w.repository, machine.activeGeneration(t, w.repository))
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if !found || len(record.AbuseBudget.Limits) != 1 {
		t.Fatalf("the signed budget is not being served: found=%v record=%+v", found, record)
	}
	if record.Author != w.ownerHex {
		t.Fatalf("budget author=%s, want the repository owner", record.Author)
	}

	// --- Enforcement. ---
	buckets, err := abusebudget.OpenBucketStore(filepath.Join(root, "state", "abuse-budget.json"))
	if err != nil {
		t.Fatal(err)
	}
	clock := &testClock{now: time.Unix(1_800_000_000, 0).UTC()}
	guard, err := abusebudget.NewGuard(abusebudget.Options{
		Source: abusebudget.IndexBudgetSource{Store: machine.store}, Store: buckets, Now: clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}

	archivePath := filepath.Join(root, "first.backup")
	if err := runGuardedBackup(ctx, t, guard, machine, w, fetcher, relays, archivePath); err != nil {
		t.Fatalf("the first backup, inside the budget, was refused: %v", err)
	}
	firstArchive := readFile(t, archivePath)

	// The second backup exceeds the ceiling.
	secondPath := filepath.Join(root, "second.backup")
	err = runGuardedBackup(ctx, t, guard, machine, w, fetcher, relays, secondPath)
	if !errors.Is(err, abusebudget.ErrBudgetExceeded) {
		t.Fatalf("err=%v, want a budget refusal", err)
	}
	var exceeded *abusebudget.ExceededError
	if !errors.As(err, &exceeded) {
		t.Fatalf("err=%v, want the ceiling stated", err)
	}
	if exceeded.PerHour != 1 || exceeded.Burst != 1 || exceeded.Operation != protocol.AbuseOpBackupCreate {
		t.Fatalf("exceeded=%+v, want the signed ceiling quoted back", exceeded)
	}
	if exceeded.RetryAfter <= 0 {
		t.Fatal("the refusal states no retry-after")
	}
	if exceeded.BudgetEventID != budgetEvent.ID.Hex() {
		t.Fatalf("refusal cites budget %s, want the published revision %s", exceeded.BudgetEventID, budgetEvent.ID.Hex())
	}
	// NO HALF-STATE: the refused operation wrote nothing at all.
	if _, statErr := osStat(secondPath); statErr == nil {
		t.Fatal("the refused backup left an archive behind")
	}
	t.Logf("refused: %v", err)

	// --- Replenishment. ---
	clock.advance(exceeded.RetryAfter + time.Second)
	thirdPath := filepath.Join(root, "third.backup")
	if err := runGuardedBackup(ctx, t, guard, machine, w, fetcher, relays, thirdPath); err != nil {
		t.Fatalf("the budget did not replenish after its stated retry-after: %v", err)
	}
	// And the work it now permits is the same work it permitted before: the
	// ceiling bounds how often, never what.
	if !bytes.Equal(firstArchive[:64], readFile(t, thirdPath)[:64]) {
		t.Fatal("the replenished backup produced a different archive header shape")
	}
	t.Logf("budget replenished after %s", exceeded.RetryAfter)
}

// A repository that published no budget is not thereby refused everything.
func TestJourney3AbsentBudgetIsNotAZeroCeiling(t *testing.T) {
	journey(t, 3, "a repository with no signed budget is unlimited, not refused")
	ctx := context.Background()
	root := t.TempDir()
	w := newWorld(t, "no-budget")
	w.publishBatch(t, 1)
	fetcher := &policyFetcher{events: []*gonostr.Event{w.policy}}
	relays := []string{"wss://a.example"}

	machine := openWorkspace(t, filepath.Join(root, "index"), fetcher, relays, indexer.Options{})
	defer machine.close()
	machine.ingestAll(t, w.operations, relays[0])
	machine.recordCoverage(t, w.repository, relays, indexstore.CompletenessComplete, "")
	machine.rebuild(t, w.repository)

	guard, err := abusebudget.NewGuard(abusebudget.Options{
		Source: abusebudget.IndexBudgetSource{Store: machine.store},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		decision, err := guard.Check(ctx, w.repository, protocol.AbuseOpBackupCreate)
		if err != nil {
			t.Fatalf("check %d: %v", i, err)
		}
		if decision.Enforced {
			t.Fatalf("decision=%+v, want an unenforced repository", decision)
		}
	}
	t.Logf("absent budget: 20 operations admitted, none enforced")
}

// runGuardedBackup spends the budget and then, only if admitted, does the work.
func runGuardedBackup(ctx context.Context, t *testing.T, guard *abusebudget.Guard, machine *workspace, w *world, fetcher *policyFetcher, relays []string, path string) error {
	t.Helper()
	if _, err := guard.Check(ctx, w.repository, protocol.AbuseOpBackupCreate); err != nil {
		return err
	}
	file, err := createFile(t, path)
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = backup.Create(ctx, backup.Source{
		Store: machine.store, Repository: w.repository,
		Authority: coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{Fetcher: fetcher, Relays: relays}),
	}, file, backup.Options{
		ExpectedRelays: relays, ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
	})
	return err
}

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time          { return c.now }
func (c *testClock) advance(d time.Duration) { c.now = c.now.Add(d) }
