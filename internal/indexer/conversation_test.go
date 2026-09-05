package indexer

import (
	"context"
	"encoding/json"
	"fmt"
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

// conversationTestAuthorizer allows every event; signer authority is exercised
// in the coordination package. This file exercises the fold: evidence gating,
// observed-remove unlink semantics, replay, and permutation independence.
type conversationTestAuthorizer struct{ intakeTestAuthorizer }

func (a *conversationTestAuthorizer) DecideConversationOrigins(context.Context, AuthorizedEvent, protocol.ConversationOriginsV1) (AuthorizationResult, error) {
	return a.decideWithEvidence()
}
func (a *conversationTestAuthorizer) DecideConversationMutation(context.Context, AuthorizedEvent, protocol.Operation, protocol.ConversationMutationV1) (AuthorizationResult, error) {
	return a.decideWithEvidence()
}

func TestConversationLinksReplayAndPermutationToIdenticalProjection(t *testing.T) {
	ctx := context.Background()
	s := newIntakeScenario(t)
	_, coordinate := s.submit(t, s.owner, s.ownerPub, "Sync is slow for Acme", s.at)

	originsPayload := protocol.ConversationOriginsV1{Schema: protocol.SchemaConversationOriginsV1, Repository: s.repository, Policy: s.policy, PolicyEventID: s.policyEvent, Origins: []string{"https://support.slack.com"}}
	originsEvent, err := nostrig.BuildConversationOriginsEntityEvent(originsPayload, s.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := originsEvent.Sign(s.owner); err != nil {
		t.Fatal(err)
	}
	originsCoordinate, err := protocol.ConversationOriginsCoordinate(s.repository)
	if err != nil {
		t.Fatal(err)
	}

	mutate := func(op protocol.OperationName, url, label string, at time.Time, parents ...string) *gonostr.Event {
		t.Helper()
		reference := protocol.ConversationReferenceV1{Kind: protocol.ConversationKindSlack, Label: label, URL: url}
		id, err := protocol.ConversationReferenceID(reference)
		if err != nil {
			t.Fatal(err)
		}
		payload := protocol.ConversationMutationV1{Schema: protocol.SchemaConversationMutationV1, TargetKind: protocol.ConversationTargetIntake, Target: coordinate, ReferenceID: id, PreviousFrontierDigest: protocol.FrontierDigest(parents)}
		if op == protocol.OpConversationLink {
			payload.Reference = &reference
			payload.Origins = originsCoordinate
			payload.OriginsEventID = originsEvent.ID.Hex()
		}
		operation, err := protocol.BuildConversationOperation(op, s.repository, s.policy, s.policyEvent, parents, payload)
		if err != nil {
			t.Fatal(err)
		}
		event, err := nostrig.BuildManifestOperationEvent(operation, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(s.triager); err != nil {
			t.Fatal(err)
		}
		return event
	}
	url := "https://support.slack.com/archives/C42/p7"
	link1 := mutate(protocol.OpConversationLink, url, "Support thread", s.at.Add(2*time.Minute))
	linkBad := mutate(protocol.OpConversationLink, "https://evil.example/thread", "Not allowlisted", s.at.Add(2*time.Minute+30*time.Second))
	unlink1 := mutate(protocol.OpConversationUnlink, url, "Support thread", s.at.Add(3*time.Minute), link1.ID.Hex())
	link2 := mutate(protocol.OpConversationLink, url, "Support thread reopened", s.at.Add(4*time.Minute), unlink1.ID.Hex())
	events := append(append([]*gonostr.Event(nil), s.events...), originsEvent, link1, linkBad, unlink1, link2)

	key := indexstore.ConversationTargetKey{Repository: s.repository, Kind: protocol.ConversationTargetIntake, Target: coordinate}
	fingerprint := func(path string, input []*gonostr.Event) string {
		t.Helper()
		store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		auth := &conversationTestAuthorizer{intakeTestAuthorizer{
			teamPolicyAuthorizer: teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}},
			applied:              s.applied(protocol.IntakeModeAnyone), resolve: true,
		}}
		idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
		if err != nil {
			t.Fatal(err)
		}
		ingestAll(t, idx, input)
		read := func() string {
			var lines []string
			if err := store.View(ctx, func(tx indexstore.ReadTx) error {
				generation, ok, e := tx.ActiveGeneration(ctx, s.repository)
				if e != nil || !ok {
					t.Fatalf("no active generation: ok=%t err=%v", ok, e)
				}
				record, found, e := tx.ConversationProjection(ctx, key, generation)
				if e != nil {
					return e
				}
				if !found {
					return fmt.Errorf("conversation projection is missing")
				}
				for _, reference := range record.References {
					lines = append(lines, strings.Join([]string{"reference", reference.ReferenceID, string(reference.Reference.Kind), reference.Reference.Label, reference.Reference.URL}, "\t"))
				}
				lines = append(lines,
					"applied\t"+strings.Join(record.AppliedEventIDs, ","),
					"pending\t"+strings.Join(record.PendingEventIDs, ","),
					"rejected\t"+strings.Join(record.RejectedEventIDs, ","),
					"frontier\t"+record.FrontierDigest,
					"completeness\t"+string(record.Completeness),
				)
				origins, found, e := tx.ConversationOrigins(ctx, s.repository, generation)
				if e != nil {
					return e
				}
				if !found {
					return fmt.Errorf("conversation origins projection is missing")
				}
				lines = append(lines, "origins\t"+origins.EventID+"\t"+strings.Join(origins.Origins.Origins, ","))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(lines)
			return string(body)
		}
		before := read()
		result, err := idx.RebuildRepository(ctx, s.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Activated {
			t.Fatalf("conversation rebuild did not activate: %#v", result)
		}
		if after := read(); after != before {
			t.Fatalf("conversation rebuild changed projection: got %s want %s", after, before)
		}
		return before
	}
	want := fingerprint(filepath.Join(t.TempDir(), "canonical.db"), events)
	if !strings.Contains(want, "Support thread reopened") || !strings.Contains(want, "rejected\\t"+linkBad.ID.Hex()) || !strings.Contains(want, "completeness\\tcomplete") {
		t.Fatalf("canonical projection = %s", want)
	}
	if strings.Contains(want, "evil.example") {
		t.Fatalf("unallowlisted reference materialized: %s", want)
	}
	for index, permutation := range permuteEvents(events) {
		if got := fingerprint(filepath.Join(t.TempDir(), "permutation.db"), permutation); got != want {
			t.Fatalf("permutation %d diverged: got %s want %s", index, got, want)
		}
	}
}
