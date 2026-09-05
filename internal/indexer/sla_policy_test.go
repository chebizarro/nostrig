package indexer

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type slaPolicyTestAuthorizer struct{ teamPolicyAuthorizer }

func (a *slaPolicyTestAuthorizer) DecideSLAPolicy(context.Context, AuthorizedEvent, protocol.SLAPolicyV1) (AuthorizationResult, error) {
	return a.decide()
}

func TestSLAPolicyReplayAndPermutationToIdenticalProjection(t *testing.T) {
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 72
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	at := time.Unix(1_700_000_000, 0).UTC()
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	payload := protocol.SLAPolicyV1{
		Schema: protocol.SchemaSLAPolicyV1, Repository: repository,
		Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64),
		Tiers: []protocol.SLATierTargetV1{{Tier: "standard", ResponseSeconds: 3600, ResolutionSeconds: 86400}},
	}
	sign := func(value protocol.SLAPolicyV1, when time.Time) *gonostr.Event {
		event, err := nostrig.BuildSLAPolicyEntityEvent(value, when)
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		return event
	}
	revised := payload
	revised.Tiers = append(revised.Tiers, protocol.SLATierTargetV1{Tier: "strategic", ResponseSeconds: 600, ResolutionSeconds: 7200})
	events := []*gonostr.Event{sign(payload, at), sign(revised, at.Add(time.Minute))}

	fingerprint := func(path string, input []*gonostr.Event) string {
		t.Helper()
		store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		auth := &slaPolicyTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
		idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
		if err != nil {
			t.Fatal(err)
		}
		ingestAll(t, idx, input)
		read := func() string {
			var line string
			if err := store.View(ctx, func(tx indexstore.ReadTx) error {
				generation, ok, e := tx.ActiveGeneration(ctx, repository)
				if e != nil || !ok {
					t.Fatalf("no active generation: ok=%t err=%v", ok, e)
				}
				record, found, e := tx.SLAPolicy(ctx, repository, generation)
				if e != nil || !found {
					t.Fatalf("sla policy projection: found=%t err=%v", found, e)
				}
				revisions, e := tx.ListSLAPolicyRevisions(ctx, generation, indexstore.SLAPolicyQuery{Repository: repository})
				if e != nil {
					return e
				}
				line = record.EventID + ":" + record.ProjectionDigest + ":" + record.CanonicalDataDigest
				for _, revision := range revisions {
					line += "|" + revision.EventID
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return line
		}
		before := read()
		result, err := idx.RebuildRepository(ctx, repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Activated {
			t.Fatalf("sla policy rebuild did not activate: %#v", result)
		}
		if after := read(); after != before {
			t.Fatalf("sla policy rebuild changed projection: got %s want %s", after, before)
		}
		return before
	}
	want := fingerprint(filepath.Join(t.TempDir(), "canonical.db"), events)
	if !strings.HasPrefix(want, events[1].ID.Hex()+":") {
		t.Fatalf("later revision did not win: %s", want)
	}
	for index, permutation := range permuteEvents(events) {
		if got := fingerprint(filepath.Join(t.TempDir(), "permutation.db"), permutation); got != want {
			t.Fatalf("permutation %d diverged: got %s want %s", index, got, want)
		}
	}
}
