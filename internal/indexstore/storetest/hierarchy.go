package storetest

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// runHierarchyContract exercises the sqlcore hierarchy family -- alias
// resolution, recursive traversal with stable cursors, and durable display
// alias reservation -- against every backend. It was promoted verbatim from
// sqlite/hierarchy_test.go, which asserted the same behavior against SQLite
// only, so that the 632-line hierarchy family is guarded on PostgreSQL too.
func runHierarchyContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("hierarchy-alias-resolution-traversal-and-reservations", func(t *testing.T) {
		ctx := context.Background()
		store := fresh(t, factory)

		collision, err := nip34.DisplayAliasRootCandidate("repo-", "repo", "generated", "root-allocation", 0)
		if err != nil {
			t.Fatal(err)
		}
		states := []protocol.TaskStateV3{
			hierarchyState("root", "", "epic", "bd-a1b2c3d4", "root-old"),
			hierarchyState("child-a", "root", "epic", "bd-a1b2c3d4.1", "shared"),
			hierarchyState("child-b", "root", "task", "bd-a1b2c3d4.2", "shared"),
			hierarchyState("grand", "child-a", "task", "bd-a1b2c3d4.1.1", "grand-old"),
			hierarchyState("other", "", "epic", "zz-b2c3d4e5", ""),
			{ID: "provisional", Repository: "repo", IssueType: "task", Aliases: []string{"bd-z9z9"}},
			{ID: "collision", Repository: "repo", IssueType: "task", Aliases: []string{collision}},
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			if err := tx.CreateGeneration(ctx, generation("repo", "generation")); err != nil {
				return err
			}
			for _, state := range states {
				if _, err := tx.ReplaceTaskProjection(ctx, queryTaskRecord(t, "generation", state, ""), 0); err != nil {
					return err
				}
			}
			return tx.ActivateGeneration(ctx, "repo", "generation", "")
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			for value, want := range map[string]string{"root": "root", "bd-a1b2c3d4": "root", "grand-old": "grand"} {
				key, found, err := tx.ResolveTaskIdentifier(ctx, "generation", "repo", value)
				if err != nil || !found || key.TaskID != want {
					t.Fatalf("resolve %q = %#v found=%v err=%v", value, key, found, err)
				}
			}
			if _, _, err := tx.ResolveTaskIdentifier(ctx, "generation", "repo", "shared"); !errors.Is(err, indexstore.ErrAmbiguousAlias) {
				t.Fatalf("ambiguous generic alias error=%v", err)
			}
			page, err := tx.Hierarchy(ctx, "generation", indexstore.HierarchyQuery{Repository: "repo", RootTaskID: "root", Recursive: true, Limit: 2})
			if err != nil {
				return err
			}
			if page.Root.Key.TaskID != "root" || len(page.Nodes) != 2 || page.Nodes[0].Task.Key.TaskID != "child-a" || page.Nodes[1].Task.Key.TaskID != "child-b" || page.NextCursor == "" {
				t.Fatalf("first hierarchy page=%#v", page)
			}
			if page.Proof.TaskCount != 4 || page.Proof.HierarchyDigest == "" {
				t.Fatalf("hierarchy proof=%#v", page.Proof)
			}
			next, err := tx.Hierarchy(ctx, "generation", indexstore.HierarchyQuery{Repository: "repo", RootTaskID: "root", Recursive: true, Limit: 2, Cursor: page.NextCursor})
			if err != nil || len(next.Nodes) != 1 || next.Nodes[0].Task.Key.TaskID != "grand" || next.Nodes[0].Depth != 2 {
				t.Fatalf("second hierarchy page=%#v err=%v", next, err)
			}
			if _, err := tx.Hierarchy(ctx, "generation", indexstore.HierarchyQuery{Repository: "repo", RootTaskID: "root", Recursive: true, Limit: 3, Cursor: page.NextCursor}); !errors.Is(err, indexstore.ErrInvalidQueryCursor) {
				t.Fatalf("changed page size cursor error=%v", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		promoted := reserveAlias(t, ctx, store, indexstore.DisplayAliasRequest{Repository: "repo", ExpectedGeneration: "generation", TaskID: "provisional", PreferredAlias: "bd-z9z9", AllocationID: "promote"})
		if promoted.Alias != "bd-z9z9" {
			t.Fatalf("promoted alias=%q", promoted.Alias)
		}
		generated := reserveAlias(t, ctx, store, indexstore.DisplayAliasRequest{Repository: "repo", ExpectedGeneration: "generation", TaskID: "generated", AllocationID: "root-allocation"})
		if generated.Alias == collision {
			t.Fatalf("root allocator reused projected collision %q", collision)
		}

		requests := []indexstore.DisplayAliasRequest{
			{Repository: "repo", ExpectedGeneration: "generation", TaskID: "new-a", ParentTaskID: "root", AllocationID: "child-a"},
			{Repository: "repo", ExpectedGeneration: "generation", TaskID: "new-b", ParentTaskID: "root", AllocationID: "child-b"},
		}
		results := make([]indexstore.DisplayAliasReservation, len(requests))
		errs := make([]error, len(requests))
		var wg sync.WaitGroup
		for i := range requests {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				errs[i] = store.Write(ctx, func(tx indexstore.WriteTx) error {
					reservation, reserveErr := tx.ReserveDisplayAlias(ctx, requests[i])
					results[i] = reservation
					return reserveErr
				})
			}(i)
		}
		wg.Wait()
		aliases := []string{results[0].Alias, results[1].Alias}
		sort.Strings(aliases)
		if errs[0] != nil || errs[1] != nil || aliases[0] != "bd-a1b2c3d4.3" || aliases[1] != "bd-a1b2c3d4.4" {
			t.Fatalf("concurrent reservations aliases=%v errors=%v", aliases, errs)
		}
		retried := reserveAlias(t, ctx, store, requests[0])
		if retried.Alias != results[0].Alias || retried.AllocationID != results[0].AllocationID {
			t.Fatalf("idempotent retry=%#v first=%#v", retried, results[0])
		}
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			gen := generation("repo", "staging-reset")
			if err := tx.CreateGeneration(ctx, gen); err != nil {
				return err
			}
			return tx.ResetGeneration(ctx, "repo", gen.GenerationID)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			reservation, found, err := tx.DisplayAliasReservation(ctx, "repo", requests[0].TaskID)
			if err != nil || !found || reservation.Alias != results[0].Alias {
				return errors.New("generation reset removed durable display reservation")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		reparented := hierarchyState("child-a", "other", "epic", "bd-a1b2c3d4.1", "shared")
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, err := tx.ReplaceTaskProjection(ctx, queryTaskRecord(t, "generation", reparented, ""), 1)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			key, found, err := tx.ResolveTaskIdentifier(ctx, "generation", "repo", "bd-a1b2c3d4.1")
			if err != nil || !found || key.TaskID != "child-a" {
				return errors.New("reparenting changed the stable display alias")
			}
			reservation, found, err := tx.DisplayAliasReservation(ctx, "repo", "child-a")
			if err != nil || !found || reservation.ParentTaskID != "root" {
				return errors.New("reparenting rewrote the original display reservation")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func hierarchyState(id, parent, issueType, displayAlias, generic string) protocol.TaskStateV3 {
	state := protocol.TaskStateV3{ID: id, Repository: "repo", ParentID: parent, IssueType: issueType}
	if displayAlias != "" {
		state.Aliases = append(state.Aliases, displayAlias)
		state.Metadata = map[string]string{protocol.DisplayAliasMetadataKey: displayAlias}
	}
	if generic != "" {
		state.Aliases = append(state.Aliases, generic)
	}
	return state
}

func reserveAlias(t *testing.T, ctx context.Context, store indexstore.Store, request indexstore.DisplayAliasRequest) indexstore.DisplayAliasReservation {
	t.Helper()
	var reservation indexstore.DisplayAliasReservation
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		var err error
		reservation, err = tx.ReserveDisplayAlias(ctx, request)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return reservation
}
