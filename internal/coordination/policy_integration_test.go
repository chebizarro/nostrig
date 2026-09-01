package coordination

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestRepositoryPolicyAuthorityTransitionsPreservePinnedHistory(t *testing.T) {
	owner := gonostr.Generate()
	authorityA := owner.Public().Hex()
	authorityB := gonostr.Generate().Public().Hex()
	repository := nip34.RepoAddress(owner.Public().Hex(), "repo")

	original := signedPolicyEvent(t, owner, repository, 10, policyWithAuthorities(authorityA))
	// Owner-signed, structurally well-formed, and newer than the current policy
	// -- and still never usable, because it names two coordinators for one epoch.
	added := signedPolicyEvent(t, owner, repository, 20, policyWithAuthorities(authorityA, authorityB))
	changed := signedPolicyEvent(t, owner, repository, 30, policyWithAuthorities(authorityB))
	removed := signedPolicyEvent(t, owner, repository, 40, eventualRepositoryPolicy())
	now := time.Unix(100, 0).UTC()
	fetcher := &fakePolicyFetcher{events: map[string][]*gonostr.Event{"wss://policy": {original}}}
	loader := NewPolicyLoader(PolicyLoaderOptions{
		Fetcher: fetcher, Relays: []string{"wss://policy"}, CurrentTTL: time.Second,
		Now: func() time.Time { return now },
	})
	authorizer := NewPolicyAuthorizer(loader)

	current, err := loader.ResolveCurrent(context.Background(), repository)
	if err != nil || current.EventID != original.ID.Hex() {
		t.Fatalf("original current=%#v err=%v", current, err)
	}
	assertGrantDecision(t, authorizer, current, authorityA, materializer.AuthorizationAllow)

	// Coordinator epoch safety. Publishing a second coordination authority does
	// not widen the epoch: the two-authority revision is not usable policy
	// evidence, so current selection stays on the single-authority revision and
	// the would-be second coordinator never receives coordination capability.
	// This step previously asserted that BOTH A and B were allowed to grant,
	// which is exactly the unsafe behavior the criterion forbids.
	fetcher.events["wss://policy"] = []*gonostr.Event{original, added}
	now = now.Add(2 * time.Second)
	current, err = loader.ResolveCurrent(context.Background(), repository)
	if err != nil || current.EventID != original.ID.Hex() {
		t.Fatalf("two-authority policy became current=%#v err=%v", current, err)
	}
	assertGrantDecision(t, authorizer, current, authorityA, materializer.AuthorizationAllow)
	assertGrantDecision(t, authorizer, current, authorityB, materializer.AuthorizationDeny)

	fetcher.events["wss://policy"] = []*gonostr.Event{original, added, changed}
	now = now.Add(2 * time.Second)
	current, err = loader.ResolveCurrent(context.Background(), repository)
	if err != nil || current.EventID != changed.ID.Hex() {
		t.Fatalf("authority-changed current=%#v err=%v", current, err)
	}
	assertGrantDecision(t, authorizer, current, authorityA, materializer.AuthorizationDeny)
	assertGrantDecision(t, authorizer, current, authorityB, materializer.AuthorizationAllow)

	fetcher.events["wss://policy"] = []*gonostr.Event{original, added, changed, removed}
	now = now.Add(2 * time.Second)
	current, err = loader.ResolveCurrent(context.Background(), repository)
	if err != nil || current.EventID != removed.ID.Hex() || current.Policy.Coordination.Mode != protocol.CoordinationEventual {
		t.Fatalf("authority-removed current=%#v err=%v", current, err)
	}
	assertGrantDecision(t, authorizer, current, authorityB, materializer.AuthorizationDeny)

	// Historical evidence stays immutable and replayable even after the current
	// authority was removed and every policy relay is unavailable.
	fetcher.errors = map[string]error{"wss://policy": errors.New("offline")}
	old, err := loader.ResolveRevision(context.Background(), repository, original.ID.Hex())
	if err != nil || old.EventID != original.ID.Hex() {
		t.Fatalf("historical policy replay=%#v err=%v", old, err)
	}
	assertGrantDecision(t, authorizer, old, authorityA, materializer.AuthorizationAllow)

	// Current policy selection never falls back to cached historical evidence
	// after its TTL, so a relay outage cannot authorize a new publication.
	now = now.Add(2 * time.Second)
	if _, err := loader.ResolveCurrent(context.Background(), repository); !errors.Is(err, ErrPolicyUnresolved) {
		t.Fatalf("policy outage did not fail closed: %v", err)
	}
}

func assertGrantDecision(t *testing.T, authorizer *PolicyAuthorizer, policy ResolvedPolicy, signer string, want materializer.AuthorizationOutcome) {
	t.Helper()
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpClaimGrant,
		Repository: policy.Repository, TaskID: "task-1", Policy: policy.PolicyCoordinate, PolicyEventID: policy.EventID,
	}
	decision, err := authorizer.DecideOperation(context.Background(), indexer.AuthorizedEvent{
		EventID: policy.EventID, PubKey: signer, CreatedAt: int64(policy.Event.CreatedAt),
		Kind: protocol.KindOperation, Repository: policy.Repository, TaskID: "task-1",
	}, operation)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Outcome != want {
		t.Fatalf("policy %s signer %s outcome=%s want=%s reason=%s", policy.EventID, signer, decision.Outcome, want, decision.Reason)
	}
}

func policyWithAuthorities(authorities ...string) protocol.RepositoryPolicy {
	authorities = append([]string(nil), authorities...)
	sort.Strings(authorities)
	return protocol.RepositoryPolicy{
		Schema: protocol.SchemaRepositoryPolicyV1, Writers: append([]string(nil), authorities...), CheckpointPublishers: append([]string(nil), authorities...),
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationCoordinated, Authorities: authorities,
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	}
}

func eventualRepositoryPolicy() protocol.RepositoryPolicy {
	return protocol.RepositoryPolicy{
		Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationEventual, Authorities: []string{},
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	}
}
