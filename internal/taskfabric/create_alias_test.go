package taskfabric

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// aliasCoordinatorHandler is a create-capable handler whose hierarchy
// coordinator owns a real index with one active, empty generation: display
// identity is allocated against a generation, so a fixture without one would
// prove nothing about allocation.
func aliasCoordinatorHandler(t *testing.T, repository string) (*Handler, *memoryLedger, indexstore.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(ctx, t.TempDir()+"/coordinator.db", sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		generation := indexstore.GenerationRecord{
			Repository: repository, GenerationID: "generation", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("generation")),
		}
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, repository, "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}}
	handler := testHandler(ledger)
	handler.Hierarchy = IndexStoreHierarchyCoordinator{Store: store}
	return handler, ledger, store
}

func createWithAlias(t *testing.T, handler *Handler, taskID, alias string, event byte, at int64) *gonostr.Event {
	t.Helper()
	intent, err := nip34.BuildContextVMCommand("task/create", "server", map[string]any{
		"task_id": taskID, "title": taskID, "repo_addr": "30617:owner:repo", "alias": alias,
	}, time.Unix(at, 0))
	if err != nil {
		t.Fatal(err)
	}
	intent.ID, intent.PubKey = testID(event), testPubKey(1)
	response, err := handler.HandleIntent(context.Background(), intent, time.Unix(at+1, 0))
	if err != nil {
		t.Fatalf("transport error: %v", err)
	}
	return response
}

// A create that names a display alias must reserve it.
//
// This is the regression for nostrig-8va: bd sent the requested alias under a
// parameter name the coordinator reads nowhere, so the create succeeded, no
// alias was reserved, and the task stayed addressable only by the canonical ID
// it had just minted. The assertion is on the reserved name reaching both the
// projected metadata and the alias set, because those are what a later read
// resolves an identifier against.
func TestTaskCreateReservesTheRequestedDisplayAlias(t *testing.T) {
	handler, ledger, store := aliasCoordinatorHandler(t, "30617:owner:repo")
	if body := aliasResponseError(t, createWithAlias(t, handler, "task-alias", "bd-a1b2c3d4", 1, 1)); body != "" {
		t.Fatalf("create was refused: %s", body)
	}

	created := ledger.tasks["task-alias"]
	if created == nil || created.GetMetadata().GetCustom()[protocol.DisplayAliasMetadataKey] != "bd-a1b2c3d4" {
		t.Fatalf("the certified display alias is missing from the projection: %#v", created)
	}
	if !deltaAddsAlias(ledger.lastProtocolDelta, "bd-a1b2c3d4") {
		t.Fatalf("the canonical state carries no alias to resolve: %#v", ledger.lastProtocolDelta)
	}
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		reservation, found, err := tx.DisplayAliasReservation(context.Background(), "30617:owner:repo", "task-alias")
		if err != nil || !found || reservation.Alias != "bd-a1b2c3d4" {
			t.Fatalf("reservation=%#v found=%t err=%v", reservation, found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A display alias is an authoritative name, so the second task to ask for one
// is refused rather than quietly given a generated name it never requested.
// The refusal has to reach the caller as a conflict, which is what the message
// carries: bd classifies a remote refusal by what it says.
func TestTaskCreateRefusesADisplayAliasAnotherTaskHolds(t *testing.T) {
	handler, ledger, _ := aliasCoordinatorHandler(t, "30617:owner:repo")
	if body := aliasResponseError(t, createWithAlias(t, handler, "task-first", "bd-a1b2c3d4", 1, 1)); body != "" {
		t.Fatalf("the first create was refused: %s", body)
	}
	refusal := aliasResponseError(t, createWithAlias(t, handler, "task-second", "bd-a1b2c3d4", 2, 3))
	if refusal == "" {
		t.Fatal("a second task took an alias the first already holds")
	}
	if !strings.Contains(strings.ToLower(refusal), "conflict") || !strings.Contains(refusal, "bd-a1b2c3d4") {
		t.Fatalf("refusal = %q, want a conflict naming the alias", refusal)
	}
	if ledger.tasks["task-second"] != nil {
		t.Fatal("the refused create still wrote a task")
	}
}

// A requested alias only ever names a display identity: it must not become,
// replace, or be replaced by the canonical ID.
func TestTaskCreateKeepsTheCanonicalIdentityItWasGiven(t *testing.T) {
	handler, ledger, _ := aliasCoordinatorHandler(t, "30617:owner:repo")
	if body := aliasResponseError(t, createWithAlias(t, handler, "task-canonical", "bd-a1b2c3d4", 1, 1)); body != "" {
		t.Fatalf("create was refused: %s", body)
	}
	created := ledger.tasks["task-canonical"]
	if created == nil || created.Id != "task-canonical" {
		t.Fatalf("canonical identity = %#v, want the minted task ID", created)
	}
}

// aliasResponseError returns the JSON-RPC error message a response carries, or the
// empty string when the command was accepted.
func aliasResponseError(t *testing.T, response *gonostr.Event) string {
	t.Helper()
	if response == nil {
		t.Fatal("no response event")
	}
	var body struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(response.Content), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body.Error == nil {
		return ""
	}
	return body.Error.Message
}

func deltaAddsAlias(delta *TaskProtocolDelta, alias string) bool {
	if delta == nil {
		return false
	}
	for _, set := range delta.Sets {
		if set.Field != protocol.TaskFieldAliases {
			continue
		}
		for _, add := range set.Adds {
			if add == alias {
				return true
			}
		}
	}
	return false
}
