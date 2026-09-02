package taskfabric

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubHealthState struct {
	record indexstore.ProjectHealthProjectionRecord
	found  bool
	err    error
}

func (s *stubHealthState) LoadProjectHealth(context.Context, string, string) (indexstore.ProjectHealthProjectionRecord, bool, error) {
	return s.record, s.found, s.err
}

// signHealth builds and signs one health update against the given frontier.
func (f *projectFixture) signHealth(t *testing.T, revision string, health protocol.ProjectHealth, at time.Time, parents ...string) *gonostr.Event {
	t.Helper()
	sorted := append([]string(nil), parents...)
	sort.Strings(sorted)
	value, err := json.Marshal(protocol.ProjectHealthAppendV1{
		Schema: protocol.SchemaProjectHealthAppendV1, Project: f.coordinate,
		ProjectEventID: revision, Health: health, Narrative: "integration slipped a week",
		RecordedAt: at.Unix(), PreviousFrontierDigest: protocol.FrontierDigest(sorted),
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := nostrig.BuildManifestOperationEvent(protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainProjectHealth,
		Op: protocol.OpProjectHealthAppend, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Targets: []string{f.coordinate}, Parents: sorted, Value: value,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(f.ownerKey); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *projectFixture) healthPreparer(health *stubHealthState) *ProjectHealthMutationPreparer {
	return &ProjectHealthMutationPreparer{Projects: f.state, Health: health}
}

func (f *projectFixture) healthRequest(event *gonostr.Event, expected string, now time.Time) ProjectHealthPublishRequest {
	return ProjectHealthPublishRequest{
		Repository: f.repository, ExpectedFrontierDigest: expected, SignedOperation: *event,
		CommandID: "command-1", CommandSigner: event.PubKey.Hex(), Now: now,
	}
}

// A health update extends the current fold: the bundle carries the caller's
// exact signed operation, and nothing about it is re-authored.
func TestProjectHealthAppendCarriesTheSignedOperation(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	revision := strings.Repeat("1", 64)
	f.state.revision, f.state.found = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete), true
	f.state.revision.EventID = revision

	event := f.signHealth(t, revision, protocol.ProjectHealthAtRisk, f.at)
	preparer := f.healthPreparer(&stubHealthState{})
	bundle, err := preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(event, "", f.at))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindProjectHealth || bundle.ResourceID != f.coordinate {
		t.Fatalf("bundle = %#v", bundle)
	}
	if len(bundle.Operations) != 1 {
		t.Fatalf("operations = %#v", bundle.Operations)
	}
	carried := bundle.Operations[0].Event
	if carried.ID != event.ID || carried.Sig != event.Sig || carried.Content != event.Content {
		t.Fatal("the bundle did not carry the caller's exact bytes")
	}
	// A health update grants nothing and asserts no lease, so it is an ordinary
	// authorized mutation rather than a coordination act.
	for _, capability := range bundle.Operations[0].Authorization.Capabilities {
		if capability != "mutation" {
			t.Fatalf("health carried capability %q", capability)
		}
	}
}

// The update's parents must be the project's current health frontier. Landing
// beside the current head rather than after it would fork the stream for no
// reason the author intended.
func TestProjectHealthAppendRequiresTheCurrentFrontier(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	revision := strings.Repeat("1", 64)
	f.state.revision, f.state.found = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete), true
	f.state.revision.EventID = revision

	head := strings.Repeat("7", 64)
	fold := indexstore.ProjectHealthProjectionRecord{
		Key:            indexstore.ProjectHealthKey{Repository: f.repository, Project: f.coordinate},
		FrontierDigest: protocol.FrontierDigest([]string{head}),
		Completeness:   indexstore.CompletenessComplete,
	}
	health := &stubHealthState{record: fold, found: true}
	preparer := f.healthPreparer(health)

	// Parents that ignore the head are refused.
	rootless := f.signHealth(t, revision, protocol.ProjectHealthAtRisk, f.at)
	_, err := preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(rootless, "", f.at))
	if reason := conflictReason(t, err); reason != ProjectHealthConflictStaleFrontier {
		t.Fatalf("stale frontier reason = %q", reason)
	}

	// Extending the head is accepted.
	extending := f.signHealth(t, revision, protocol.ProjectHealthAtRisk, f.at, head)
	if _, err := preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(extending, fold.FrontierDigest, f.at)); err != nil {
		t.Fatalf("an update extending the head was refused: %v", err)
	}

	// A caller-supplied expectation that disagrees with the fold is also a
	// conflict; both claims must hold.
	_, err = preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(extending, protocol.FrontierDigest(nil), f.at))
	if reason := conflictReason(t, err); reason != ProjectHealthConflictStaleFrontier {
		t.Fatalf("expectation reason = %q", reason)
	}
}

func TestProjectHealthAppendRefusesStaleRevisionArchiveAndSkew(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	revision := strings.Repeat("1", 64)
	f.state.revision, f.state.found = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete), true
	f.state.revision.EventID = revision
	preparer := f.healthPreparer(&stubHealthState{})

	// A pin naming a revision that is no longer current describes state that
	// may since have changed.
	stale := f.signHealth(t, strings.Repeat("e", 64), protocol.ProjectHealthAtRisk, f.at)
	_, err := preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(stale, "", f.at))
	if reason := conflictReason(t, err); reason != ProjectHealthConflictStaleRevision {
		t.Fatalf("stale revision reason = %q", reason)
	}

	// A signed instant far from now was either replayed or backdated.
	fresh := f.signHealth(t, revision, protocol.ProjectHealthAtRisk, f.at)
	_, err = preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(fresh, "", f.at.Add(time.Hour)))
	if reason := conflictReason(t, err); reason != ProjectHealthConflictClockSkew {
		t.Fatalf("skew reason = %q", reason)
	}

	// An archived project accepts no health.
	archivedAt := f.at.Unix()
	archived := f.payload()
	archived.ArchivedAt = &archivedAt
	f.state.revision = f.revision(f.coordinate, archived, indexstore.CompletenessComplete)
	f.state.revision.EventID = revision
	_, err = preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(fresh, "", f.at))
	if reason := conflictReason(t, err); reason != ProjectConflictArchived {
		t.Fatalf("archived reason = %q", reason)
	}
}

func TestProjectHealthAppendRefusesUnsignedAndMismatchedOperations(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	revision := strings.Repeat("1", 64)
	f.state.revision, f.state.found = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete), true
	f.state.revision.EventID = revision
	preparer := f.healthPreparer(&stubHealthState{})
	event := f.signHealth(t, revision, protocol.ProjectHealthAtRisk, f.at)

	tampered := *event
	tampered.Content = strings.Replace(tampered.Content, "at-risk", "off-track", 1)
	if _, err := preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(&tampered, "", f.at)); err == nil {
		t.Fatal("a tampered health update was accepted")
	}

	mismatched := f.healthRequest(event, "", f.at)
	mismatched.CommandSigner = f.lead
	if _, err := preparer.PrepareProjectHealthAppend(ctx, mismatched); err == nil {
		t.Fatal("a command signed by someone other than the update signer was accepted")
	}

	foreign := f.healthRequest(event, "", f.at)
	foreign.Repository = "30617:" + f.owner + ":other"
	if _, err := preparer.PrepareProjectHealthAppend(ctx, foreign); err == nil {
		t.Fatal("a health update was published into a repository it does not name")
	}

	empty := &ProjectHealthMutationPreparer{}
	if _, err := empty.PrepareProjectHealthAppend(ctx, f.healthRequest(event, "", f.at)); err == nil {
		t.Fatal("a preparer with no state prepared a health update")
	}
}

// Unsettled health evidence is refused: an update signed against a frontier
// that is still moving would be placed by a fold nobody can reproduce.
func TestProjectHealthAppendRefusesUnsettledFolds(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	revision := strings.Repeat("1", 64)
	f.state.revision, f.state.found = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete), true
	f.state.revision.EventID = revision
	preparer := f.healthPreparer(&stubHealthState{
		record: indexstore.ProjectHealthProjectionRecord{
			Key:          indexstore.ProjectHealthKey{Repository: f.repository, Project: f.coordinate},
			Completeness: indexstore.CompletenessPendingParents,
			Reason:       indexstore.ReasonMissingParent,
		},
		found: true,
	})
	event := f.signHealth(t, revision, protocol.ProjectHealthAtRisk, f.at)
	if _, err := preparer.PrepareProjectHealthAppend(ctx, f.healthRequest(event, "", f.at)); err == nil {
		t.Fatal("a health update was accepted against an unsettled fold")
	}
}
