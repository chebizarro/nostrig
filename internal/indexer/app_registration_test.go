package indexer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type appRegistrationAuthorizer struct{ teamPolicyAuthorizer }

func (a *appRegistrationAuthorizer) DecideAppRegistration(context.Context, AuthorizedEvent, protocol.AppRegistrationV1) (AuthorizationResult, error) {
	return a.decide()
}

// The scenario ingests the signed origin allowlist too, so the fake authorizer
// has to satisfy the whole conversation seam rather than half of it.
func (a *appRegistrationAuthorizer) DecideConversationOrigins(context.Context, AuthorizedEvent, protocol.ConversationOriginsV1) (AuthorizationResult, error) {
	return a.decide()
}

func (a *appRegistrationAuthorizer) DecideConversationMutation(context.Context, AuthorizedEvent, protocol.Operation, protocol.ConversationMutationV1) (AuthorizationResult, error) {
	return a.decide()
}

type appIndexScenario struct {
	key        gonostr.SecretKey
	author     string
	repository string
	policy     string
	at         time.Time
	origins    *gonostr.Event
}

func newAppIndexScenario(t *testing.T) *appIndexScenario {
	t.Helper()
	var key gonostr.SecretKey
	key[31] = 83
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	s := &appIndexScenario{key: key, author: author, repository: repository,
		policy: "30910:" + author + ":" + policyD, at: time.Unix(1700000000, 0).UTC()}
	originsPayload := protocol.ConversationOriginsV1{
		Schema: protocol.SchemaConversationOriginsV1, Repository: repository,
		Policy: s.policy, PolicyEventID: strings.Repeat("a", 64),
		Origins: []string{"https://apps.example.com"},
	}
	event, err := manifestnostr.BuildConversationOriginsEntityEvent(originsPayload, s.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	s.origins = event
	return s
}

func (s *appIndexScenario) app(t *testing.T, id string, action protocol.AppRegistrationAction, previous string, homepage string) protocol.AppRegistrationV1 {
	t.Helper()
	coordinate, err := protocol.AppRegistrationCoordinate(s.author, s.repository, id)
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.AppRegistrationV1{
		Schema: protocol.SchemaAppRegistrationV1, ID: id, AppCoordinate: coordinate,
		Repository: s.repository, Policy: s.policy, PolicyEventID: strings.Repeat("a", 64),
		OriginsEventID: s.origins.ID.Hex(), Action: action, Name: "App " + id,
		HomepageURL: homepage, RedirectURIPatterns: []string{"https://apps.example.com/cb"},
		ContactPubKey: strings.Repeat("d", 64), PreviousEventID: previous,
		ScopeProfiles: []protocol.AppScopeProfile{protocol.AppScopeTaskRead},
	}
	if action.Terminal() {
		at := int64(1700000500)
		payload.RevokedAt = &at
	}
	canonical, err := protocol.CanonicalAppRegistrationV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}

func (s *appIndexScenario) sign(t *testing.T, payload protocol.AppRegistrationV1, when time.Time) *gonostr.Event {
	t.Helper()
	event, err := manifestnostr.BuildAppRegistrationEntityEvent(payload, when)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(s.key); err != nil {
		t.Fatal(err)
	}
	return event
}

// The entity-family replay property: whatever order the revisions arrive in,
// and whether the projection is built by live ingestion or reconstructed from
// retained history, the same signed corpus produces the same projection.
func TestAppRegistrationReplayAndPermutationToIdenticalProjection(t *testing.T) {
	s := newAppIndexScenario(t)
	root := s.app(t, "helpdesk", protocol.AppRegistrationRegister, "", "https://apps.example.com/helpdesk")
	rootEvent := s.sign(t, root, s.at)
	update := s.app(t, "helpdesk", protocol.AppRegistrationUpdate, rootEvent.ID.Hex(), "https://apps.example.com/helpdesk")
	update.Name = "Helpdesk Bridge (EU)"
	var err error
	if update, err = protocol.CanonicalAppRegistrationV1(update); err != nil {
		t.Fatal(err)
	}
	updateEvent := s.sign(t, update, s.at.Add(time.Minute))
	revoke := s.app(t, "helpdesk", protocol.AppRegistrationRevoke, updateEvent.ID.Hex(), "https://apps.example.com/helpdesk")
	revoke.Name = update.Name
	if revoke, err = protocol.CanonicalAppRegistrationV1(revoke); err != nil {
		t.Fatal(err)
	}
	revokeEvent := s.sign(t, revoke, s.at.Add(2*time.Minute))
	// A second app whose origin is NOT allowlisted must be refused by the fold
	// while leaving the first one intact.
	denied := s.app(t, "elsewhere", protocol.AppRegistrationRegister, "", "https://evil.example.com/app")
	deniedEvent := s.sign(t, denied, s.at.Add(3*time.Minute))

	events := []*gonostr.Event{s.origins, rootEvent, updateEvent, revokeEvent, deniedEvent}

	fingerprint := func(path string, input []*gonostr.Event) string {
		ctx := context.Background()
		store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		auth := &appRegistrationAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
		idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
		if err != nil {
			t.Fatal(err)
		}
		// One event in this corpus is deliberately refused on its origin, and
		// whether it is refused at arrival or held pending until the allowlist
		// arrives depends on the permutation. Either is a correct point-in-time
		// answer; the projection below is what must converge.
		for _, event := range input {
			if _, err := idx.Ingest(ctx, SourceEnvelope{Event: event}); err != nil {
				t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
			}
		}
		read := func() string {
			var lines []string
			err = store.View(ctx, func(tx indexstore.ReadTx) error {
				generation, ok, e := tx.ActiveGeneration(ctx, s.repository)
				if e != nil || !ok {
					return e
				}
				records, e := tx.ListAppRegistrations(ctx, generation, indexstore.AppRegistrationQuery{Repository: s.repository, IncludeRevoked: true})
				if e != nil {
					return e
				}
				for _, record := range records {
					lines = append(lines, strings.Join([]string{
						record.Coordinate, record.EventID, record.ProjectionDigest,
						string(record.Completeness), string(record.Reason),
					}, ":"))
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(lines)
			body, _ := json.Marshal(lines)
			return string(body)
		}
		before := read()
		result, err := idx.RebuildRepository(ctx, s.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Activated {
			t.Fatalf("app registration rebuild did not activate: %#v", result)
		}
		if after := read(); after != before {
			t.Fatalf("rebuild changed projection: got %s want %s", after, before)
		}
		return before
	}

	want := fingerprint(filepath.Join(t.TempDir(), "canonical.db"), events)
	// The revoked app is projected as a tombstone; the off-allowlist app never
	// becomes a current projection at all.
	if !strings.Contains(want, "helpdesk") {
		t.Fatalf("the registered app is missing from the projection: %s", want)
	}
	if strings.Contains(want, "elsewhere") {
		t.Fatalf("an off-allowlist app reached the current projection: %s", want)
	}
	for n, permutation := range permuteEvents(events) {
		if got := fingerprint(filepath.Join(t.TempDir(), "permutation.db"), permutation); got != want {
			t.Fatalf("permutation %d diverged: got %s want %s", n, got, want)
		}
	}
}

// The fold's own rules, exercised directly: an off-allowlist origin is refused
// with its own reason code, a pin that has not arrived is PENDING rather than
// denied, and a revision whose parent was refused never becomes current.
func TestAppRegistrationFoldQualifiesOriginEvidence(t *testing.T) {
	s := newAppIndexScenario(t)
	root := s.app(t, "helpdesk", protocol.AppRegistrationRegister, "", "https://apps.example.com/helpdesk")
	rootEvent := s.sign(t, root, s.at)
	key, err := indexstore.AppRegistrationKeyForCoordinate(root.AppCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
		Key: key, ProjectionGeneration: "g1", App: root, EventID: rootEvent.ID.Hex(),
		Author: s.author, CreatedAt: int64(rootEvent.CreatedAt),
	})
	if err != nil {
		t.Fatal(err)
	}

	ready := foldAppRegistrationRevisions([]indexstore.AppRegistrationRecord{record}, indexstore.AppRegistrationRecord{},
		map[string]appOriginVerdict{record.EventID: appOriginReady})
	if !ready.hasWinner || ready.winner.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("an admitted registration did not become current: %+v", ready)
	}

	denied := foldAppRegistrationRevisions([]indexstore.AppRegistrationRecord{record}, indexstore.AppRegistrationRecord{},
		map[string]appOriginVerdict{record.EventID: appOriginDenied})
	if denied.hasWinner {
		t.Fatal("an off-allowlist registration became current")
	}
	if denied.rejected[record.EventID] != indexstore.ReasonAppRegistrationOriginDenied {
		t.Fatalf("reason = %q", denied.rejected[record.EventID])
	}
	// Every loser is retained, so a caller holding the refused revision is told
	// why rather than told it does not exist.
	if len(denied.retained) != 1 || denied.retained[0].Reason != indexstore.ReasonAppRegistrationOriginDenied {
		t.Fatalf("the refused revision was not retained with its reason: %+v", denied.retained)
	}

	missing := foldAppRegistrationRevisions([]indexstore.AppRegistrationRecord{record}, indexstore.AppRegistrationRecord{},
		map[string]appOriginVerdict{record.EventID: appOriginMissing})
	if missing.hasWinner {
		t.Fatal("a registration whose pinned allowlist has not arrived became current")
	}
	if _, pending := missing.pending[record.EventID]; !pending {
		t.Fatalf("evidence that has not arrived was treated as evidence against: %+v", missing)
	}
}
