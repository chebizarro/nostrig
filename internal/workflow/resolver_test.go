package workflow

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type resolverFixture struct {
	repository   string
	owner        string
	policy       string
	policyEvent  string
	organization string
	team         string
	generation   string
	store        indexstore.Store
	resolver     *Resolver
}

func newResolverFixture(t *testing.T) *resolverFixture {
	t.Helper()
	ctx := context.Background()
	f := &resolverFixture{owner: strings.Repeat("a", 64), policyEvent: strings.Repeat("c", 64), generation: "live-v1"}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.store = store
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: f.repository, GenerationID: f.generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(f.generation)),
			StartedAt: time.Unix(100, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, f.repository, f.generation, "")
	}); err != nil {
		t.Fatal(err)
	}
	if f.resolver, err = NewResolver(store); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *resolverFixture) configuration(team, previous string) protocol.WorkflowConfigurationV1 {
	return protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: f.repository, Team: team,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous, InitialStateID: "backlog",
		States: []protocol.WorkflowStateDefinition{
			{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
			{ID: "started", Name: "Started", Category: protocol.StatusStarted},
		},
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
	}
}

func (f *resolverFixture) record(t *testing.T, team, eventID, previous string, createdAt int64, completeness indexstore.Completeness) indexstore.WorkflowConfigurationRecord {
	t.Helper()
	configuration := f.configuration(team, previous)
	scope, err := configuration.Scope()
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalWorkflowConfigurationRecord(indexstore.WorkflowConfigurationRecord{
		Key: indexstore.WorkflowConfigurationKey{Repository: f.repository, Scope: scope}, ProjectionGeneration: f.generation,
		Configuration: configuration, EventID: eventID, Author: f.owner, CreatedAt: createdAt,
		Completeness: completeness,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f *resolverFixture) project(t *testing.T, record indexstore.WorkflowConfigurationRecord, expected uint64) {
	t.Helper()
	if err := f.store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.PutWorkflowConfigurationRevision(context.Background(), record); err != nil {
			return err
		}
		_, err := tx.ReplaceWorkflowConfigurationProjection(context.Background(), record, expected)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *resolverFixture) projectTeam(t *testing.T, completeness indexstore.Completeness) {
	t.Helper()
	record, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{
		Key: indexstore.TeamKey{Repository: f.repository, Coordinate: f.team}, ProjectionGeneration: f.generation,
		Team: protocol.OrganizationTeamV1{
			Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
			AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
			Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
			Policy: f.policy, PolicyEventID: f.policyEvent,
		},
		HierarchyDepth: 1, EventID: strings.Repeat("7", 64), Author: f.owner, CreatedAt: 1_700_000_000,
		Completeness: completeness, Reason: indexstore.ReasonCode(""),
	})
	if err != nil {
		t.Fatal(err)
	}
	if completeness != indexstore.CompletenessComplete {
		record.Reason = indexstore.ReasonTeamHierarchyUnresolved
		if record, err = indexstore.CanonicalTeamRecord(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		_, e := tx.ReplaceTeamProjection(context.Background(), record, 0)
		return e
	}); err != nil {
		t.Fatal(err)
	}
}

// TestResolveCurrentSelectsExactlyOneScope proves the precedence rule: a teamed
// task reads its team's configuration and never falls back to the repository's.
func TestResolveCurrentSelectsExactlyOneScope(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	f.projectTeam(t, indexstore.CompletenessComplete)
	repositoryEvent, teamEvent := strings.Repeat("1", 64), strings.Repeat("2", 64)
	f.project(t, f.record(t, "", repositoryEvent, "", 1_700_000_000, indexstore.CompletenessComplete), 0)

	// Before the team publishes anything, a teamed task has no configuration —
	// it does not inherit the repository's.
	decision, err := f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: f.repository, Team: f.team, RequireComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Found || decision.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("team fell back to the repository configuration: %#v", decision)
	}

	f.project(t, f.record(t, f.team, teamEvent, "", 1_700_000_100, indexstore.CompletenessComplete), 0)
	decision, err = f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: f.repository, Team: f.team, RequireComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || decision.Record.EventID != teamEvent || decision.Scope != f.team {
		t.Fatalf("team decision=%#v", decision)
	}
	decision, err = f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: f.repository, RequireComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Record.EventID != repositoryEvent || decision.Scope != f.repository {
		t.Fatalf("repository decision=%#v", decision)
	}
}

// TestResolveRequiresProvenTeamEvidence proves a team scope is only as
// trustworthy as the team projection it names.
func TestResolveRequiresProvenTeamEvidence(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	f.project(t, f.record(t, f.team, strings.Repeat("2", 64), "", 1_700_000_100, indexstore.CompletenessComplete), 0)

	decision, err := f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: f.repository, Team: f.team, RequireComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved || decision.Reason != indexstore.ReasonTeamPolicyAbsent {
		t.Fatalf("unprojected team decision=%#v", decision)
	}

	f.projectTeam(t, indexstore.CompletenessPendingParents)
	decision, err = f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: f.repository, Team: f.team, RequireComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved || decision.Reason != indexstore.ReasonIncompleteTeamEvidence {
		t.Fatalf("incomplete team decision=%#v", decision)
	}
}

// TestResolveQualifiedProjection proves a pending projection is unresolved for a
// caller that requires complete evidence and readable for one that does not.
func TestResolveQualifiedProjection(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	f.project(t, f.record(t, "", strings.Repeat("1", 64), "", 1_700_000_000, indexstore.CompletenessPendingParents), 0)

	strict, err := f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: f.repository, RequireComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if strict.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("qualified projection must be unresolved for an enforcing caller: %#v", strict)
	}
	relaxed, err := f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: f.repository})
	if err != nil {
		t.Fatal(err)
	}
	if relaxed.Resolution != indexstore.AuthorizationAllowed || relaxed.Completeness != indexstore.CompletenessPendingParents {
		t.Fatalf("relaxed decision=%#v", relaxed)
	}
}

// TestResolveRevision proves exact lookup, the absent-revision answer, and that
// a revision belonging to another scope is an integrity failure.
func TestResolveRevision(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	f.projectTeam(t, indexstore.CompletenessComplete)
	first := strings.Repeat("1", 64)
	second := strings.Repeat("2", 64)
	f.project(t, f.record(t, "", first, "", 1_700_000_000, indexstore.CompletenessComplete), 0)
	f.project(t, f.record(t, "", second, first, 1_700_000_100, indexstore.CompletenessComplete), 1)
	f.project(t, f.record(t, f.team, strings.Repeat("3", 64), "", 1_700_000_200, indexstore.CompletenessComplete), 0)

	// The superseded revision still resolves: that is what keeps an
	// already-signed pin verifiable.
	decision, err := f.resolver.ResolveRevision(ctx, ResolutionRequest{Repository: f.repository, EventID: first, RequireComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed || decision.Record.EventID != first {
		t.Fatalf("revision decision=%#v", decision)
	}

	missing, err := f.resolver.ResolveRevision(ctx, ResolutionRequest{Repository: f.repository, EventID: strings.Repeat("9", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if missing.Resolution != indexstore.AuthorizationUnresolved {
		t.Fatalf("an unobserved revision is unresolved, not settled: %#v", missing)
	}

	// A revision that exists but belongs to the team scope must not answer a
	// repository-scoped question.
	if _, err := f.resolver.ResolveRevision(ctx, ResolutionRequest{Repository: f.repository, Team: f.team, EventID: first}); err == nil {
		t.Fatal("a cross-scope revision lookup must be an integrity failure")
	}

	if _, err := f.resolver.ResolveRevision(ctx, ResolutionRequest{Repository: f.repository}); err == nil {
		t.Fatal("a revision lookup without an event id must be refused")
	}
}

// TestResolveWithoutGeneration proves an unsynced repository is unresolved
// rather than reported as having no rules.
func TestResolveWithoutGeneration(t *testing.T) {
	ctx := context.Background()
	f := newResolverFixture(t)
	decision, err := f.resolver.ResolveCurrent(ctx, ResolutionRequest{Repository: "30617:" + strings.Repeat("b", 64) + ":other"})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationUnresolved || decision.Reason != indexstore.ReasonProjectionUnavailable {
		t.Fatalf("decision=%#v", decision)
	}
}
