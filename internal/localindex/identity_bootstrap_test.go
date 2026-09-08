package localindex

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Identity is identification, never authorization: these decisions are separate
// from every grant resolver on purpose. Allowing them here follows the same rule
// the rest of this file states -- signer authority is proven in
// internal/coordination, and what is under test is whether the evidence ever
// arrives, which no authorizer can rescue.
func (a bootstrapAuthorizer) DecideIdentityAuthority(context.Context, indexer.AuthorizedEvent, protocol.IdentityAuthorityV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a bootstrapAuthorizer) DecideIdentityBinding(context.Context, indexer.AuthorizedEvent, protocol.IdentityBindingV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

type identityScenario struct {
	repository  string
	owner       string
	authority   string
	authorityID string
	subjectHash string
	boundKey    string
	issuer      string
	events      []*gonostr.Event
}

// newIdentityScenario publishes the whole signed identity chain a repository
// that has turned on enterprise identification actually carries: the
// owner-signed authority naming who may attest, and one binding that authority
// attested. Both are repository-anchored kind-30910 entities.
func newIdentityScenario(t *testing.T) *identityScenario {
	t.Helper()
	var owner, authorityKey, member gonostr.SecretKey
	owner[31], authorityKey[31], member[31] = 41, 42, 43
	ownerPub := owner.Public().Hex()

	scenario := &identityScenario{
		repository: "30617:" + ownerPub + ":manifest", owner: ownerPub,
		authority: authorityKey.Public().Hex(), boundKey: member.Public().Hex(),
		issuer: "https://id.example.com",
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, scenario.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + ownerPub + ":" + policyD
	policyEvent := "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	salt := strings.Repeat("2b", protocol.IdentitySaltBytes)
	if scenario.subjectHash, err = protocol.IdentitySubjectHash(salt, scenario.issuer, "employee-7"); err != nil {
		t.Fatal(err)
	}
	authorityCoordinate, err := protocol.IdentityAuthorityCoordinate(scenario.repository)
	if err != nil {
		t.Fatal(err)
	}

	at := time.Unix(1_700_000_000, 0).UTC()
	authorityEvent, err := nostrig.BuildIdentityAuthorityEntityEvent(protocol.IdentityAuthorityV1{
		Schema: protocol.SchemaIdentityAuthorityV1, Repository: scenario.repository,
		Policy: policy, PolicyEventID: policyEvent,
		AuthorityPubKey: scenario.authority, Salt: salt, OIDCIssuers: []string{scenario.issuer},
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := authorityEvent.Sign(owner); err != nil {
		t.Fatal(err)
	}
	scenario.authorityID = authorityEvent.ID.Hex()

	bindingEvent, err := nostrig.BuildIdentityBindingEntityEvent(protocol.IdentityBindingV1{
		Schema: protocol.SchemaIdentityBindingV1, Repository: scenario.repository,
		Policy: policy, PolicyEventID: policyEvent,
		IdentityAuthority: authorityCoordinate, IdentityAuthorityEventID: scenario.authorityID,
		Issuer: scenario.issuer, SubjectHash: scenario.subjectHash, PubKey: scenario.boundKey,
		Action: protocol.IdentityBindingBind,
	}, at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := bindingEvent.Sign(authorityKey); err != nil {
		t.Fatal(err)
	}
	scenario.events = append(scenario.events, authorityEvent, bindingEvent)
	return scenario
}

// Signed identity state published on a relay must reach a workspace that syncs
// from that relay.
//
// This is the whole of nostrig-psoq. Both identity families are repository
// anchored, so nothing about them needed discovering -- the entity query plan
// simply never asked for either topic, on the recorded premise that Go reached
// identity "through the coordinator's own write path". No such path exists:
// internal/indexer is the only writer of these two projections, the coordinator
// in internal/taskfabric only reads them for its compare-and-swap basis, and the
// only production feed into ingest is a relay scan driven by this plan. So the
// projections could never be populated at all, and the surfaces built on them
// answered from an emptiness they could not distinguish from a repository that
// had configured no identity: `manifest identity authority-show` and `identity
// list` printed nothing and exited zero, `manifest identity derive` refused,
// `manifest identity daemon` refused to start, and the coordinator refused every
// binding publication with identity_authority_incomplete.
//
// The relay here matches filters the way a relay does, so a topic the plan does
// not name selects nothing -- which is exactly how this went unseen: every
// identity test above this layer hands its events straight to Ingest.
func TestFreshWorkspaceBootstrapsIdentityStateFromTheRelay(t *testing.T) {
	ctx := context.Background()
	scenario := newIdentityScenario(t)
	relay := &matchingRelay{}
	relay.publish(scenario.events...)

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	report, err := Refresh(ctx, Config{
		Repository: scenario.repository, Relays: []string{"wss://relay.example"}, IndexPath: "index.db",
		UpperBound: 1_700_000_100, MaxEvents: 100,
	}, Dependencies{
		Store: store, Relay: relay, Authorizer: bootstrapAuthorizer{},
		Now: func() time.Time { return time.Unix(1_700_000_200, 0).UTC() },
	})
	if err != nil {
		t.Fatalf("refresh: %v (incomplete=%t coverage=%#v)", err, report.Incomplete, report.Coverage)
	}

	// Read back through the resolver the shipped authorizer attaches in
	// policy.go, not through a bespoke query: this is the exact call
	// DecideIdentityBinding makes, and the one whose permanent not-found made
	// every binding publication a conflict.
	record, found, err := coordination.IndexstoreIdentityAuthorityResolver{Store: store}.
		ResolveIdentityAuthorityRevision(ctx, scenario.repository, scenario.authorityID)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the identity authority published on the relay never reached the workspace")
	}
	if record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("identity authority landed but is not complete, so the daemon still refuses to start: %q", record.Completeness)
	}
	if record.Authority.AuthorityPubKey != scenario.authority {
		t.Fatalf("projected authority = %#v", record.Authority)
	}

	// The binding half, through the same read the SCIM resolver
	// (identityadapter.BindingResolver), the daemon's materialization check and
	// `manifest identity list` all perform.
	var binding indexstore.IdentityBindingRecord
	var bound bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, active, viewErr := tx.ActiveGeneration(ctx, scenario.repository)
		if viewErr != nil || !active {
			return viewErr
		}
		binding, bound, viewErr = tx.IdentityBinding(ctx, indexstore.IdentityBindingKey{
			Repository: scenario.repository, SubjectHash: scenario.subjectHash,
		}, generation)
		return viewErr
	}); err != nil {
		t.Fatal(err)
	}
	if !bound {
		t.Fatal("the identity binding published on the relay never reached the workspace")
	}
	if binding.Binding.PubKey != scenario.boundKey || binding.Binding.Action != protocol.IdentityBindingBind {
		t.Fatalf("projected binding = %#v", binding.Binding)
	}
}

// authorityAwareAuthorizer decides a binding the way internal/coordination's
// shipped IndexerAuthorizer does: a binding is unresolved until the authority
// revision it pins is projected and complete. Everything else is allowed, for
// the same reason the rest of this file allows everything -- signer authority is
// proven in internal/coordination, and what is under test here is order.
type authorityAwareAuthorizer struct {
	bootstrapAuthorizer
	store indexstore.Store
}

func (a authorityAwareAuthorizer) DecideIdentityBinding(ctx context.Context, _ indexer.AuthorizedEvent, p protocol.IdentityBindingV1) (indexer.AuthorizationResult, error) {
	record, found, err := coordination.IndexstoreIdentityAuthorityResolver{Store: a.store}.
		ResolveIdentityAuthorityRevision(ctx, p.Repository, p.IdentityAuthorityEventID)
	if err != nil || !found || record.Completeness != indexstore.CompletenessComplete {
		return indexer.AuthorizationResult{
			Resolution: indexstore.AuthorizationUnresolved,
			Reason:     "identity authority revision is unavailable or incomplete",
		}, nil
	}
	return a.decide()
}

// A relay may return the events matching one filter in whatever order it likes,
// and newest-first is common. So the plan may not depend on a binding arriving
// after the authority that authorizes it -- it has to arrange it.
//
// It matters because the dependency is decided once. A binding folded before
// its authority is quarantined unresolved, and a rebuild replays the stored
// decision rather than re-making it, so the workspace goes on reporting
// incomplete evidence after the projection has caught up: measured against a
// single mixed identity filter set, `manifest sync` returned
// ErrHistoryIncomplete on every round forever, which is a refusal to sync at all
// for any repository that has configured identity. Two sets scanned in plan
// order, authority first, make that unreachable by construction.
func TestIdentityBindingsSurviveARelayThatAnswersNewestFirst(t *testing.T) {
	ctx := context.Background()
	scenario := newIdentityScenario(t)
	relay := &matchingRelay{}
	// Newest first: the binding, then the authority it pins.
	relay.publish(scenario.events[1], scenario.events[0])

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	report, err := Refresh(ctx, Config{
		Repository: scenario.repository, Relays: []string{"wss://relay.example"}, IndexPath: "index.db",
		UpperBound: 1_700_000_100, MaxEvents: 100,
	}, Dependencies{
		Store: store, Relay: relay, Authorizer: authorityAwareAuthorizer{store: store},
		Now: func() time.Time { return time.Unix(1_700_000_200, 0).UTC() },
	})
	if err != nil {
		t.Fatalf("refresh: %v (incomplete=%t coverage=%#v)", err, report.Incomplete, report.Coverage)
	}
	if report.Incomplete {
		t.Fatalf("a newest-first relay left the workspace permanently incomplete: coverage=%#v", report.Coverage)
	}

	var binding indexstore.IdentityBindingRecord
	var bound bool
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, active, viewErr := tx.ActiveGeneration(ctx, scenario.repository)
		if viewErr != nil || !active {
			return viewErr
		}
		binding, bound, viewErr = tx.IdentityBinding(ctx, indexstore.IdentityBindingKey{
			Repository: scenario.repository, SubjectHash: scenario.subjectHash,
		}, generation)
		return viewErr
	}); err != nil {
		t.Fatal(err)
	}
	if !bound || binding.Binding.PubKey != scenario.boundKey {
		t.Fatalf("the binding was refused because it arrived before its authority: bound=%t record=%#v", bound, binding.Binding)
	}
}

// The authority query must precede the binding query in the plan, because a
// caller scans the plan in order and that order is the whole guarantee above.
func TestTheIdentityAuthorityIsAskedForBeforeTheBindingsItAuthorizes(t *testing.T) {
	scenario := newIdentityScenario(t)
	plan, err := indexer.EntityQueryPlan(scenario.repository, indexer.EntityScopes{}, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	authorityAt, bindingAt := -1, -1
	for index, set := range plan {
		for _, topic := range set.Filters[0].Tags[protocol.TagTopic] {
			switch topic {
			case protocol.EntityIdentityAuthority.Topic():
				authorityAt = index
			case protocol.EntityIdentityBinding.Topic():
				bindingAt = index
			}
		}
	}
	if authorityAt < 0 || bindingAt < 0 {
		t.Fatalf("identity queries missing from the plan: authority=%d binding=%d", authorityAt, bindingAt)
	}
	if authorityAt == bindingAt {
		t.Fatal("one filter set carries both identity families, so relay ordering decides whether a binding resolves")
	}
	if authorityAt > bindingAt {
		t.Fatalf("bindings are scanned before the authority that authorizes them: authority=%d binding=%d", authorityAt, bindingAt)
	}
}

// The plan is what makes the test above pass, so state the mechanism directly:
// a fresh workspace that knows only its repository must already select both
// identity events, because neither family needs any discovery round.
//
// A relay matches the topic tag exactly, so this assertion is the difference
// between the events arriving and the events existing on a relay nobody asked.
func TestFreshWorkspaceIdentityQueriesSelectSignedIdentityState(t *testing.T) {
	scenario := newIdentityScenario(t)
	plan, err := indexer.EntityQueryPlan(scenario.repository, indexer.EntityScopes{}, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	for index, event := range scenario.events {
		family := []string{"identity-authority", "identity-binding"}[index]
		matched := false
		for _, set := range plan {
			for _, filter := range set.Filters {
				if filter.Matches(*event) {
					matched = true
				}
			}
		}
		if !matched {
			t.Fatalf("no query a fresh workspace can run selects the %s entity, so no relay will ever send it", family)
		}
	}
}
