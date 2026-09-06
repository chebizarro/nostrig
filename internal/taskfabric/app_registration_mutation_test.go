package taskfabric

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// fakeAppState is an in-memory projection: the preparer reads projected state
// and never the store directly, so a fake here exercises exactly the seam the
// indexstore implementation fills.
type fakeAppState struct {
	apps      map[string]indexstore.AppRegistrationRecord
	revisions map[string]indexstore.AppRegistrationRecord
	origins   indexstore.ConversationOriginsRecord
	hasOrigin bool
}

func (f *fakeAppState) LoadAppRegistration(_ context.Context, _, coordinate string) (indexstore.AppRegistrationRecord, bool, error) {
	record, ok := f.apps[coordinate]
	return record, ok, nil
}

func (f *fakeAppState) LoadAppRegistrationRevision(_ context.Context, _, eventID string) (indexstore.AppRegistrationRecord, bool, error) {
	record, ok := f.revisions[eventID]
	return record, ok, nil
}

func (f *fakeAppState) ListAppRegistrations(context.Context, indexstore.AppRegistrationQuery) ([]indexstore.AppRegistrationRecord, error) {
	out := make([]indexstore.AppRegistrationRecord, 0, len(f.apps))
	for _, record := range f.apps {
		out = append(out, record)
	}
	return out, nil
}

func (f *fakeAppState) LoadAppOrigins(context.Context, string) (indexstore.ConversationOriginsRecord, bool, error) {
	return f.origins, f.hasOrigin, nil
}

func (f *fakeAppState) LoadAppOriginsRevision(_ context.Context, _, eventID string) (indexstore.ConversationOriginsRecord, bool, error) {
	if !f.hasOrigin || f.origins.EventID != eventID {
		return indexstore.ConversationOriginsRecord{}, false, nil
	}
	return f.origins, true, nil
}

type appFixture struct {
	ownerKey   gonostr.SecretKey
	otherKey   gonostr.SecretKey
	owner      string
	repository string
	policy     string
	originsID  string
	state      *fakeAppState
	preparer   *AppRegistrationMutationPreparer
	at         time.Time
}

func newAppFixture(t *testing.T) *appFixture {
	t.Helper()
	var ownerKey, otherKey gonostr.SecretKey
	ownerKey[31] = 41
	otherKey[31] = 42
	owner := ownerKey.Public().Hex()
	repository := "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	originsID := strings.Repeat("c", 64)
	originsRecord := indexstore.ConversationOriginsRecord{
		EventID: originsID, Completeness: indexstore.CompletenessComplete,
		Origins: protocol.ConversationOriginsV1{
			Schema: protocol.SchemaConversationOriginsV1, Repository: repository,
			Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64),
			Origins: []string{"https://apps.example.com"},
		},
	}
	state := &fakeAppState{
		apps: map[string]indexstore.AppRegistrationRecord{}, revisions: map[string]indexstore.AppRegistrationRecord{},
		origins: originsRecord, hasOrigin: true,
	}
	return &appFixture{
		ownerKey: ownerKey, otherKey: otherKey, owner: owner, repository: repository,
		policy: "30910:" + owner + ":" + policyD, originsID: originsID, state: state,
		preparer: &AppRegistrationMutationPreparer{State: state}, at: time.Unix(1700000000, 0),
	}
}

func (f *appFixture) payload(t *testing.T, author string, action protocol.AppRegistrationAction, previous string) protocol.AppRegistrationV1 {
	t.Helper()
	coordinate, err := protocol.AppRegistrationCoordinate(author, f.repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.AppRegistrationV1{
		Schema: protocol.SchemaAppRegistrationV1, ID: "helpdesk", AppCoordinate: coordinate,
		Repository: f.repository, Policy: f.policy, PolicyEventID: strings.Repeat("b", 64),
		OriginsEventID: f.originsID, Action: action, Name: "Helpdesk Bridge",
		HomepageURL:         "https://apps.example.com/helpdesk",
		RedirectURIPatterns: []string{"https://apps.example.com/oauth/callback"},
		ContactPubKey:       strings.Repeat("d", 64), PreviousEventID: previous,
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

func (f *appFixture) sign(t *testing.T, payload protocol.AppRegistrationV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := manifestnostr.BuildAppRegistrationEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *appFixture) request(event *gonostr.Event, expected string) AppRegistrationPublishRequest {
	return AppRegistrationPublishRequest{
		Repository: f.repository, ExpectedEventID: expected, SignedEntity: *event,
		CommandID: strings.Repeat("9", 64), CommandSigner: event.PubKey.Hex(),
	}
}

// project records the bundle's entity as the current projection, so the next
// revision is prepared against exactly what the indexer would have written.
func (f *appFixture) project(t *testing.T, event *gonostr.Event, payload protocol.AppRegistrationV1) {
	t.Helper()
	key, err := indexstore.AppRegistrationKeyForCoordinate(payload.AppCoordinate)
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
		Key: key, ProjectionGeneration: "g1", App: payload, EventID: event.ID.Hex(),
		Author: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.state.apps[payload.AppCoordinate] = record
	f.state.revisions[record.EventID] = record
}

func TestAppRegistrationLifecycleWithCAS(t *testing.T) {
	ctx := context.Background()
	f := newAppFixture(t)

	root := f.payload(t, f.owner, protocol.AppRegistrationRegister, "")
	rootEvent := f.sign(t, root, f.ownerKey, f.at)
	bundle, err := f.preparer.PrepareAppRegister(ctx, f.request(rootEvent, ""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindAppRegistration || bundle.ResourceID != root.AppCoordinate || bundle.EntityEvent == nil {
		t.Fatalf("bundle = %+v", bundle)
	}
	// An exact resubmission is the same statement, so a retried command is
	// idempotent rather than a conflict.
	f.project(t, rootEvent, root)
	again, err := f.preparer.PrepareAppRegister(ctx, f.request(rootEvent, ""))
	if err != nil || !again.Unchanged {
		t.Fatalf("resubmission = %+v err=%v", again, err)
	}
	// Registering the same id twice is not.
	second := f.sign(t, root, f.ownerKey, f.at.Add(time.Minute))
	if _, err = f.preparer.PrepareAppRegister(ctx, f.request(second, "")); err == nil {
		t.Fatal("a second registration of the same id was accepted")
	}

	update := f.payload(t, f.owner, protocol.AppRegistrationUpdate, rootEvent.ID.Hex())
	update.Name = "Helpdesk Bridge (EU)"
	update, err = protocol.CanonicalAppRegistrationV1(update)
	if err != nil {
		t.Fatal(err)
	}
	updateEvent := f.sign(t, update, f.ownerKey, f.at.Add(time.Hour))
	if _, err = f.preparer.PrepareAppUpdate(ctx, f.request(updateEvent, "")); err == nil {
		t.Fatal("an update without expected_event_id was accepted")
	}
	if _, err = f.preparer.PrepareAppUpdate(ctx, f.request(updateEvent, strings.Repeat("7", 64))); err == nil {
		t.Fatal("an update against a stale projection was accepted")
	}
	if _, err = f.preparer.PrepareAppUpdate(ctx, f.request(updateEvent, rootEvent.ID.Hex())); err != nil {
		t.Fatalf("an ordinary update was refused: %v", err)
	}
	// The command chooses the preparation: a signed update may not arrive under
	// the register command, or the three method scopes would be interchangeable.
	if _, err = f.preparer.PrepareAppRegister(ctx, f.request(updateEvent, rootEvent.ID.Hex())); err == nil {
		t.Fatal("an update revision was accepted under app/register")
	}
	f.project(t, updateEvent, update)

	revoke := f.payload(t, f.owner, protocol.AppRegistrationRevoke, updateEvent.ID.Hex())
	revoke.Name = update.Name
	revoke, err = protocol.CanonicalAppRegistrationV1(revoke)
	if err != nil {
		t.Fatal(err)
	}
	revokeEvent := f.sign(t, revoke, f.ownerKey, f.at.Add(2*time.Hour))
	if _, err = f.preparer.PrepareAppRevoke(ctx, f.request(revokeEvent, updateEvent.ID.Hex())); err != nil {
		t.Fatalf("revoke was refused: %v", err)
	}
	f.project(t, revokeEvent, revoke)

	// Revocation is terminal: the identity is spent.
	after := f.payload(t, f.owner, protocol.AppRegistrationUpdate, revokeEvent.ID.Hex())
	afterEvent := f.sign(t, after, f.ownerKey, f.at.Add(3*time.Hour))
	_, err = f.preparer.PrepareAppUpdate(ctx, f.request(afterEvent, revokeEvent.ID.Hex()))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != AppRegistrationConflictRevoked {
		t.Fatalf("a revoked app accepted a further revision: %v", err)
	}
}

func TestAppRegistrationRefusesNonOwnerAndForeignRoot(t *testing.T) {
	ctx := context.Background()
	f := newAppFixture(t)
	other := f.otherKey.Public().Hex()

	// A non-owner cannot register, even under their own root coordinate.
	foreign := f.payload(t, other, protocol.AppRegistrationRegister, "")
	foreignEvent := f.sign(t, foreign, f.otherKey, f.at)
	if _, err := f.preparer.PrepareAppRegister(ctx, f.request(foreignEvent, "")); err == nil {
		t.Fatal("a non-owner registered an app")
	}

	// Nor can the owner open a lineage at somebody else's root coordinate:
	// opening an identity in another signer's name is a claim.
	squat := f.payload(t, other, protocol.AppRegistrationRegister, "")
	squatEvent := f.sign(t, squat, f.ownerKey, f.at)
	if _, err := f.preparer.PrepareAppRegister(ctx, f.request(squatEvent, "")); err == nil {
		t.Fatal("a registration claimed another signer's root coordinate")
	}

	// And a command signed by a different key than the entity is refused before
	// any state is read.
	root := f.payload(t, f.owner, protocol.AppRegistrationRegister, "")
	rootEvent := f.sign(t, root, f.ownerKey, f.at)
	request := f.request(rootEvent, "")
	request.CommandSigner = other
	if _, err := f.preparer.PrepareAppRegister(ctx, request); err == nil {
		t.Fatal("a command signed by another key was accepted")
	}
}

func TestAppRegistrationOriginAllowlistIsEnforcedAtSubmission(t *testing.T) {
	ctx := context.Background()
	f := newAppFixture(t)

	offList := f.payload(t, f.owner, protocol.AppRegistrationRegister, "")
	offList.RedirectURIPatterns = []string{"https://evil.example.com/cb"}
	offList, err := protocol.CanonicalAppRegistrationV1(offList)
	if err != nil {
		t.Fatal(err)
	}
	event := f.sign(t, offList, f.ownerKey, f.at)
	_, err = f.preparer.PrepareAppRegister(ctx, f.request(event, ""))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != AppRegistrationConflictOriginDenied {
		t.Fatalf("an off-allowlist redirect origin was admitted: %v", err)
	}
	if conflict.ActualEventID != "https://evil.example.com" {
		t.Fatalf("the refusal did not name the offending origin: %+v", conflict)
	}

	// A pin that is not the current allowlist revision is stale evidence.
	stale := f.payload(t, f.owner, protocol.AppRegistrationRegister, "")
	stale.OriginsEventID = strings.Repeat("8", 64)
	stale, err = protocol.CanonicalAppRegistrationV1(stale)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.preparer.PrepareAppRegister(ctx, f.request(f.sign(t, stale, f.ownerKey, f.at), ""))
	if !errors.As(err, &conflict) || conflict.Reason != AppRegistrationConflictStaleOrigins {
		t.Fatalf("a superseded origins pin was admitted: %v", err)
	}

	// With no allowlist at all nothing is registrable: an empty allowlist
	// denies, it does not default open.
	f.state.hasOrigin = false
	root := f.payload(t, f.owner, protocol.AppRegistrationRegister, "")
	_, err = f.preparer.PrepareAppRegister(ctx, f.request(f.sign(t, root, f.ownerKey, f.at), ""))
	if !errors.As(err, &conflict) || conflict.Reason != AppRegistrationConflictOriginsUnavailable {
		t.Fatalf("a registration was admitted with no signed allowlist: %v", err)
	}
}

// A revocation must always be possible. An app whose origin has since left the
// allowlist is precisely the app an owner most needs to retire.
func TestAppRevocationSurvivesAnOriginLeavingTheAllowlist(t *testing.T) {
	ctx := context.Background()
	f := newAppFixture(t)
	root := f.payload(t, f.owner, protocol.AppRegistrationRegister, "")
	rootEvent := f.sign(t, root, f.ownerKey, f.at)
	if _, err := f.preparer.PrepareAppRegister(ctx, f.request(rootEvent, "")); err != nil {
		t.Fatal(err)
	}
	f.project(t, rootEvent, root)

	// The owner removes the origin from the allowlist entirely.
	f.state.origins.Origins.Origins = nil

	revoke := f.payload(t, f.owner, protocol.AppRegistrationRevoke, rootEvent.ID.Hex())
	revokeEvent := f.sign(t, revoke, f.ownerKey, f.at.Add(time.Hour))
	if _, err := f.preparer.PrepareAppRevoke(ctx, f.request(revokeEvent, rootEvent.ID.Hex())); err != nil {
		t.Fatalf("revocation was blocked by an allowlist change: %v", err)
	}
	// An update, however, is measured against the current allowlist and refused.
	update := f.payload(t, f.owner, protocol.AppRegistrationUpdate, rootEvent.ID.Hex())
	updateEvent := f.sign(t, update, f.ownerKey, f.at.Add(time.Hour))
	if _, err := f.preparer.PrepareAppUpdate(ctx, f.request(updateEvent, rootEvent.ID.Hex())); err == nil {
		t.Fatal("an update re-asserted an origin the allowlist no longer vouches for")
	}
}
