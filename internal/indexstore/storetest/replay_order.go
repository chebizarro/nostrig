package storetest

import (
	"context"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// runReplayOrderingContract holds the grouped, paged replay scan that lets a
// rebuild stream.
//
// The contract is not "returns the rows in some order". It is that a caller can
// walk the whole corpus one page at a time and see each entity's inputs
// together, in arrival order within the entity, with no row seen twice and none
// missed -- because a rebuild folds each entity from exactly what this scan
// hands it, and a boundary that split or duplicated a group would produce a
// projection that is wrong rather than an error.
func runReplayOrderingContract(t *testing.T, factory Factory) {
	t.Helper()

	// Two tasks and two memories, interleaved in arrival order so that a scan
	// which merely returned insertion order could not pass.
	type seed struct {
		hexDigit  string
		sequence  uint64
		createdAt int64
		taskID    string
		memoryID  string
	}
	seeds := []seed{
		{"1", 1, 30, "task-b", ""},
		{"2", 2, 10, "task-a", ""},
		{"3", 3, 20, "task-b", ""},
		{"4", 4, 40, "", "memory-b"},
		{"5", 5, 15, "task-a", ""},
		{"6", 6, 25, "", "memory-a"},
		{"7", 7, 35, "", "memory-b"},
		{"8", 8, 5, "", ""},
	}

	build := func(t *testing.T) indexstore.Store {
		t.Helper()
		store := fresh(t, factory)
		ctx := context.Background()
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, item := range seeds {
				event := validEvent(item.hexDigit, item.sequence, item.createdAt)
				event.TaskID, event.MemoryID = item.taskID, item.memoryID
				if _, err := tx.PutValidEvent(ctx, event); err != nil {
					return err
				}
				if err := tx.PutAuthorizationEvidence(ctx, indexstore.AuthorizationEvidence{
					EventID: event.EventID, AttemptSequence: 1,
					Resolution: indexstore.AuthorizationAllowed, DecisionDigest: digest("decision-" + item.hexDigit),
					Effective: true, DecidedAt: fixedTime,
				}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return store
	}

	// scanAll walks the whole corpus in one order, a page at a time, following
	// the cursor exactly as a streaming rebuild does.
	scanAll := func(t *testing.T, store indexstore.Store, order indexstore.ReplayOrder, pageSize int) []indexstore.ReplayInput {
		t.Helper()
		ctx := context.Background()
		query := indexstore.ReplayQuery{Repository: "repo", Order: order, Limit: pageSize}
		var all []indexstore.ReplayInput
		for {
			var page []indexstore.ReplayInput
			if err := store.View(ctx, func(tx indexstore.ReadTx) error {
				var err error
				page, err = tx.ListReplayInputs(ctx, query)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				return all
			}
			all = append(all, page...)
			last := page[len(page)-1].Event
			switch order {
			case indexstore.ReplayOrderTaskGrouped:
				query.AfterGroup = last.TaskID
			case indexstore.ReplayOrderMemoryGrouped:
				query.AfterGroup = last.MemoryID
			}
			query.AfterCreatedAt, query.AfterEventID = last.CreatedAt, last.EventID
			if len(page) < pageSize {
				return all
			}
			if len(all) > 10*len(seeds) {
				t.Fatal("paged scan did not terminate: the cursor is not advancing")
			}
		}
	}

	t.Run("replay-grouped-order-is-total-and-complete", func(t *testing.T) {
		store := build(t)
		for _, order := range []indexstore.ReplayOrder{
			indexstore.ReplayOrderArrival,
			indexstore.ReplayOrderTaskGrouped,
			indexstore.ReplayOrderMemoryGrouped,
		} {
			// Every page size, including one that splits every group.
			for _, pageSize := range []int{1, 2, 3, 100} {
				got := scanAll(t, store, order, pageSize)
				if len(got) != len(seeds) {
					t.Fatalf("order %q page %d returned %d inputs, want %d", order, pageSize, len(got), len(seeds))
				}
				seen := map[string]int{}
				for _, input := range got {
					seen[input.Event.EventID]++
				}
				for id, count := range seen {
					if count != 1 {
						t.Fatalf("order %q page %d returned %s %d times", order, pageSize, id, count)
					}
				}
				// The order must not depend on the page size: a streaming fold
				// reading in pages must see what a single read would.
				whole := scanAll(t, store, order, 100)
				for index := range got {
					if got[index].Event.EventID != whole[index].Event.EventID {
						t.Fatalf("order %q page %d diverged from the unpaged order at %d", order, pageSize, index)
					}
				}
			}
		}
	})

	t.Run("replay-grouped-order-keeps-each-entity-together", func(t *testing.T) {
		store := build(t)
		for _, testCase := range []struct {
			order indexstore.ReplayOrder
			group func(indexstore.ValidEventRecord) string
		}{
			{indexstore.ReplayOrderTaskGrouped, func(e indexstore.ValidEventRecord) string { return e.TaskID }},
			{indexstore.ReplayOrderMemoryGrouped, func(e indexstore.ValidEventRecord) string { return e.MemoryID }},
		} {
			got := scanAll(t, store, testCase.order, 2)
			var groups []string
			previousGroup := ""
			var previousCreatedAt int64
			previousEventID := ""
			for index, input := range got {
				group := testCase.group(input.Event)
				if index == 0 || group != previousGroup {
					// A group must never reappear after another group began,
					// which is what "grouped" has to mean for a fold that
					// releases each entity when it ends.
					if contains(groups, group) {
						t.Fatalf("order %q returned group %q again after it ended: a fold that released the entity would fold it twice", testCase.order, group)
					}
					groups = append(groups, group)
					previousCreatedAt, previousEventID = 0, ""
				}
				if group < previousGroup {
					t.Fatalf("order %q went backwards from group %q to %q", testCase.order, previousGroup, group)
				}
				// Within a group the order is still arrival order, so a grouped
				// scan and a per-entity scan present one fold the same sequence.
				if input.Event.CreatedAt < previousCreatedAt ||
					(input.Event.CreatedAt == previousCreatedAt && input.Event.EventID < previousEventID) {
					t.Fatalf("order %q is not arrival-ordered inside group %q", testCase.order, group)
				}
				previousGroup, previousCreatedAt, previousEventID = group, input.Event.CreatedAt, input.Event.EventID
			}
			if len(groups) < 3 {
				t.Fatalf("order %q produced %d groups, want the fixture's several", testCase.order, len(groups))
			}
		}
	})

	t.Run("replay-rejects-an-unknown-order", func(t *testing.T) {
		store := build(t)
		ctx := context.Background()
		err := store.View(ctx, func(tx indexstore.ReadTx) error {
			_, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: "repo", Order: "by_vibes"})
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "order") {
			t.Fatalf("err=%v, want an unsupported-order refusal", err)
		}
	})
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
