package localdaemon

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// scopeAuthorizer allows everything; what is under test is which queries the
// daemon runs, not who may write.
type scopeAuthorizer struct{}

func (scopeAuthorizer) decide() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
	}, nil
}

func (a scopeAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a scopeAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a scopeAuthorizer) DecideOrganization(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a scopeAuthorizer) DecideTeam(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

// seedTeamPolicy ingests a signed organization and team so the store holds the
// coordinates the daemon's entity plan has to be told about.
func seedTeamPolicy(t *testing.T, store indexstore.Store) (repository, organization, team string) {
	t.Helper()
	ctx := context.Background()
	var owner gonostr.SecretKey
	owner[31] = 21
	ownerPub := owner.Public().Hex()
	repository = "30617:" + ownerPub + ":daemon-scope"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + ownerPub + ":" + policyD
	policyEvent := "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
	if organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, ownerPub, repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if team, err = protocol.EntityCoordinate(protocol.EntityTeam, ownerPub, organization, "fleet"); err != nil {
		t.Fatal(err)
	}

	idx, err := indexer.New(store, scopeAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_700_000_000, 0).UTC()
	build := []func() (*gonostr.Event, error){
		func() (*gonostr.Event, error) {
			return nostrig.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
				Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
				AuthorityRepository: repository, Visibility: protocol.VisibilityPublic,
				RepositoryScopes: []string{repository}, Policy: policy, PolicyEventID: policyEvent,
			}, at)
		},
		func() (*gonostr.Event, error) {
			return nostrig.BuildTeamEntityEvent(protocol.OrganizationTeamV1{
				Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
				AuthorityRepository: repository, Organization: organization, Parent: organization,
				Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{repository},
				Policy: policy, PolicyEventID: policyEvent,
			}, at)
		},
	}
	for _, make := range build {
		event, err := make()
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(owner); err != nil {
			t.Fatal(err)
		}
		if _, err := idx.Ingest(ctx, indexer.SourceEnvelope{Event: event}); err != nil {
			t.Fatal(err)
		}
	}
	return repository, organization, team
}

// A daemon whose workspace already holds team-policy projections must subscribe
// at those coordinates, not only at its repository.
//
// The live set is where nostrig-cog bites hardest: sync at least runs again, but
// a daemon that planned once at the repository never sees another grant, and
// reports itself perfectly healthy while doing it.
func TestDaemonSubscribesAtDiscoveredOrganizationAndTeamScopes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	repository, organization, team := seedTeamPolicy(t, store)

	relay := "wss://example.com"
	source := &daemonFakeSource{}
	status := NewStatus(StatusConfig{
		Repository: repository, IndexPath: "index.db", LivenessStaleAfter: time.Second,
	}, store)
	errCh := make(chan error, 1)
	go func() {
		errCh <- Run(ctx, Config{
			Repository: repository, Relays: []string{relay}, IndexPath: "index.db",
			RetryBase: time.Second, RetryMax: time.Second, HeartbeatInterval: 10 * time.Millisecond,
			ScopeDiscoveryInterval: 10 * time.Millisecond,
		}, Dependencies{Store: store, Relay: source, Status: status, Authorizer: scopeAuthorizer{}, Jitter: func(value time.Duration) time.Duration { return value }})
	}()

	// Operations, checkpoints, the repository-anchored entity query, the
	// owner-keyed notification query beside it, the intake query beside that,
	// the repository template query beside that, the two identity queries
	// beside that, the enforcement query beside those, one query per
	// organization, and two per team -- the mixed team-anchored round and the
	// template-only round, which is separate so adding templates could not move
	// any landed round's digest.
	want := 12
	waitFor(t, 5*time.Second, func() bool {
		return status.Snapshot().ActiveSubscriptions == want
	})

	scoped, err := indexer.EntityQueryPlan(repository, indexer.EntityScopes{
		Organizations: []string{organization}, Teams: []string{team},
	}, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	subscribed := map[string]bool{}
	for _, session := range status.Snapshot().Sessions {
		subscribed[session.FilterDigest] = true
	}
	for _, query := range scoped {
		if !subscribed[query.Digest] {
			t.Fatalf("the daemon never subscribed to entity query %s", query.Digest)
		}
	}

	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("run error=%v", err)
	}
}
