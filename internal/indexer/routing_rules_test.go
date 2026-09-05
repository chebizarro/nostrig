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

type routingRulesTestAuthorizer struct{ teamPolicyAuthorizer }

func (a *routingRulesTestAuthorizer) DecideRoutingRules(context.Context, AuthorizedEvent, protocol.RoutingRulesV1) (AuthorizationResult, error) {
	return a.decide()
}

func TestRoutingRulesReplayAndPermutationToIdenticalProjection(t *testing.T) {
	ctx := context.Background()
	var key gonostr.SecretKey
	key[31] = 73
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	at := time.Unix(1_700_000_000, 0).UTC()
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	payload := protocol.RoutingRulesV1{
		Schema: protocol.SchemaRoutingRuleV1, Repository: repository,
		Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64),
		Rules: []protocol.RoutingRuleV1{{ID: "catch-all", Route: protocol.RoutingRouteV1{Queue: "triage", Reason: protocol.IntakeReasonOwnedElsewhere, OwnerType: protocol.RoutingOwnerPrincipal, Principal: strings.Repeat("9", 64)}}},
	}
	sign := func(value protocol.RoutingRulesV1, when time.Time) *gonostr.Event {
		event, err := nostrig.BuildRoutingRulesEntityEvent(value, when)
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		return event
	}
	revised := payload
	revised.Rules = append([]protocol.RoutingRuleV1{{ID: "priority", Match: protocol.RoutingMatchV1{Tier: "strategic"}, Route: protocol.RoutingRouteV1{Queue: "platform", Reason: protocol.IntakeReasonCapacity, OwnerType: protocol.RoutingOwnerPrincipal, Principal: strings.Repeat("8", 64)}}}, revised.Rules...)
	events := []*gonostr.Event{sign(payload, at), sign(revised, at.Add(time.Minute))}

	fingerprint := func(path string, input []*gonostr.Event) string {
		t.Helper()
		store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		auth := &routingRulesTestAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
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
				record, found, e := tx.RoutingRules(ctx, repository, generation)
				if e != nil || !found {
					t.Fatalf("routing rules projection: found=%t err=%v", found, e)
				}
				revisions, e := tx.ListRoutingRulesRevisions(ctx, generation, indexstore.RoutingRulesQuery{Repository: repository})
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
			t.Fatalf("routing rules rebuild did not activate: %#v", result)
		}
		if after := read(); after != before {
			t.Fatalf("routing rules rebuild changed projection: got %s want %s", after, before)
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
