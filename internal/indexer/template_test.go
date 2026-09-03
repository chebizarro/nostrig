package indexer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// templateAuthorizer allows every template entity. Signer authority is proven
// in internal/coordination; this file exercises projection, not policy.
type templateAuthorizer struct{ teamPolicyAuthorizer }

func (a *templateAuthorizer) DecideTemplate(context.Context, AuthorizedEvent, protocol.TemplateV1) (AuthorizationResult, error) {
	return a.decide()
}

type templateScenario struct{ *workflowScenario }

func newTemplateScenario(t *testing.T) *templateScenario {
	t.Helper()
	return &templateScenario{newWorkflowScenario(t)}
}

func (s *templateScenario) issue(previous, title string) protocol.TemplateV1 {
	return protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: s.repository,
		TemplateID: "weekly-report", Variant: protocol.TemplateVariantIssue,
		Policy: s.policy, PolicyEventID: s.policyEvent, PreviousEventID: previous,
		Name:  "Weekly report",
		Issue: &protocol.TemplateIssueV1{TitlePattern: title},
	}
}

func (s *templateScenario) event(t *testing.T, payload protocol.TemplateV1, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildTemplateEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(s.owner); err != nil {
		t.Fatal(err)
	}
	return event
}

func newTemplateIndexer(t *testing.T, path string) (*Indexer, indexstore.Store) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &templateAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store
}

func templateCurrent(t *testing.T, idx *Indexer, repository, scope, templateID string) (indexstore.TemplateRecord, bool) {
	t.Helper()
	record, found, err := idx.Template(context.Background(), indexstore.TemplateKey{
		Repository: repository, Scope: scope, TemplateID: templateID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record, found
}

// TestTemplateRevisionsProjectDeterministically proves the current projection is
// the lineage winner and that every revision stays retrievable by exact event
// ID -- which is what makes a task's provenance and an intake form pin
// verifiable after the template has moved on.
func TestTemplateRevisionsProjectDeterministically(t *testing.T) {
	ctx := context.Background()
	s := newTemplateScenario(t)
	idx, _ := newTemplateIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	first := s.event(t, s.issue("", "Weekly report"), s.at)
	second := s.event(t, s.issue(first.ID.Hex(), "Weekly status report"), s.at.Add(time.Minute))
	ingestAll(t, idx, []*gonostr.Event{first, second})

	current, found := templateCurrent(t, idx, s.repository, s.repository, "weekly-report")
	if !found || current.EventID != second.ID.Hex() || current.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("current=%#v found=%t", current, found)
	}
	if current.Template.Issue.TitlePattern != "Weekly status report" {
		t.Fatalf("current template = %#v", current.Template.Issue)
	}
	if current.Variant != protocol.TemplateVariantIssue {
		t.Fatalf("variant column = %q", current.Variant)
	}
	revision, found, err := idx.TemplateRevision(ctx, s.repository, first.ID.Hex())
	if err != nil || !found || revision.Template.Issue.TitlePattern != "Weekly report" {
		t.Fatalf("retained revision=%#v found=%t err=%v", revision, found, err)
	}

	result, err := idx.Ingest(ctx, SourceEnvelope{Event: second})
	if err != nil || result.Status != IngestDuplicate {
		t.Fatalf("duplicate ingest status=%q err=%v", result.Status, err)
	}
}

// A successor that arrives before its predecessor is retained and pending, not
// installed; the predecessor's later arrival releases it with no special replay
// path.
func TestTemplateRevisionWaitsForItsPredecessor(t *testing.T) {
	ctx := context.Background()
	s := newTemplateScenario(t)
	idx, _ := newTemplateIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	first := s.event(t, s.issue("", "Weekly report"), s.at)
	second := s.event(t, s.issue(first.ID.Hex(), "Weekly status report"), s.at.Add(time.Minute))

	result, err := idx.Ingest(ctx, SourceEnvelope{Event: second})
	if err != nil || result.Status != IngestQuarantined || result.Reason != indexstore.ReasonMissingParent {
		t.Fatalf("orphan successor status=%q reason=%q err=%v", result.Status, result.Reason, err)
	}
	if _, found := templateCurrent(t, idx, s.repository, s.repository, "weekly-report"); found {
		t.Fatal("a pending successor must not install a projection on its own")
	}

	ingestAll(t, idx, []*gonostr.Event{first})
	current, found := templateCurrent(t, idx, s.repository, s.repository, "weekly-report")
	if !found || current.EventID != second.ID.Hex() || current.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("after predecessor arrival current=%#v found=%t", current, found)
	}
}

// Identity is what succession freezes. A revision that renames its template, or
// changes its variant, could never have been the thing existing provenance
// pointed at.
func TestTemplateSuccessionRefusesIdentityChanges(t *testing.T) {
	ctx := context.Background()
	s := newTemplateScenario(t)
	idx, _ := newTemplateIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	first := s.event(t, s.issue("", "Weekly report"), s.at)
	ingestAll(t, idx, []*gonostr.Event{first})

	retyped := s.issue(first.ID.Hex(), "Weekly report")
	retyped.Variant = protocol.TemplateVariantIntakeForm
	retyped.Issue = nil
	retyped.IntakeForm = &protocol.TemplateIntakeFormV1{Fields: []protocol.TemplateFormFieldV1{
		{Key: "severity", Name: "Severity", Type: protocol.TemplateFormFieldString},
	}}
	event := s.event(t, retyped, s.at.Add(time.Minute))
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: event})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestRejected || result.Reason != indexstore.ReasonTemplateSuccessionInvalid {
		t.Fatalf("variant change status=%q reason=%q", result.Status, result.Reason)
	}
	current, found := templateCurrent(t, idx, s.repository, s.repository, "weekly-report")
	if !found || current.EventID != first.ID.Hex() {
		t.Fatalf("a refused successor must not displace the current revision: %#v", current)
	}
}

// Two templates in one scope are two rows, not competing revisions of one. The
// id is in the key precisely so that publishing `bug-report` cannot overwrite
// `weekly-report`.
func TestTemplatesInOneScopeAreIndependent(t *testing.T) {
	s := newTemplateScenario(t)
	idx, _ := newTemplateIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	first := s.issue("", "Weekly report")
	second := s.issue("", "Bug triage")
	second.TemplateID = "bug-triage"
	ingestAll(t, idx, []*gonostr.Event{
		s.event(t, first, s.at), s.event(t, second, s.at.Add(time.Minute)),
	})

	for id, title := range map[string]string{"weekly-report": "Weekly report", "bug-triage": "Bug triage"} {
		record, found := templateCurrent(t, idx, s.repository, s.repository, id)
		if !found || record.Template.Issue.TitlePattern != title {
			t.Fatalf("template %q = %#v found=%t", id, record, found)
		}
	}
	records, err := idx.ListTemplates(context.Background(), indexstore.TemplateQuery{Repository: s.repository})
	if err != nil || len(records) != 2 {
		t.Fatalf("list = %d records err=%v", len(records), err)
	}
}

// A recurring template is selectable from an indexed column, so a runner asks
// a question the index can answer rather than decoding every row.
func TestRecurringTemplatesAreSelectable(t *testing.T) {
	s := newTemplateScenario(t)
	idx, _ := newTemplateIndexer(t, filepath.Join(t.TempDir(), "index.db"))

	plain := s.issue("", "Weekly report")
	recurring := s.issue("", "Daily report ${occurrence.date}")
	recurring.TemplateID = "daily-report"
	count := int32(5)
	recurring.Issue.Recurrence = &protocol.RecurrenceScheduleV1{
		Enabled: true, Frequency: protocol.RecurrenceDaily, Interval: 1,
		StartDate: "2026-01-01", LocalTime: "09:00", TimeZone: "UTC",
		Count: &count, Missed: protocol.RecurrenceMissedCatchUp,
	}
	ingestAll(t, idx, []*gonostr.Event{
		s.event(t, plain, s.at), s.event(t, recurring, s.at.Add(time.Minute)),
	})

	records, err := idx.ListTemplates(context.Background(), indexstore.TemplateQuery{
		Repository: s.repository, Recurring: true,
	})
	if err != nil || len(records) != 1 || records[0].Key.TemplateID != "daily-report" {
		t.Fatalf("recurring listing = %#v err=%v", records, err)
	}
}

// A signer the authorizer will not vouch for produces no projection at all. The
// seam is optional and separate, so an indexer configured with an authorizer
// that predates templates leaves them unresolved rather than admitting them.
func TestTemplateAuthorizationFailsClosed(t *testing.T) {
	ctx := context.Background()
	s := newTemplateScenario(t)
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// teamPolicyAuthorizer alone implements no TemplateAuthorizer.
	idx, err := New(store, &teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}, nil,
		Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: s.event(t, s.issue("", "Weekly report"), s.at)})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status == IngestApplied {
		t.Fatalf("an unresolvable template authority admitted the entity: %#v", result)
	}
	if _, found := templateCurrent(t, idx, s.repository, s.repository, "weekly-report"); found {
		t.Fatal("an unauthorized template produced a projection")
	}
}

// TestTemplateLiveAndRebuiltProjectionsAgree is the item acceptance criterion:
// ingesting the same authorized revisions in any order, and rebuilding from the
// retained inputs, reach the same current revision and projection digest, while
// every revision stays individually retrievable by exact event ID.
func TestTemplateLiveAndRebuiltProjectionsAgree(t *testing.T) {
	ctx := context.Background()
	s := newTemplateScenario(t)
	first := s.event(t, s.issue("", "Weekly report"), s.at)
	second := s.event(t, s.issue(first.ID.Hex(), "Weekly status report"), s.at.Add(time.Minute))
	third := s.event(t, s.issue(second.ID.Hex(), "Weekly status digest"), s.at.Add(2*time.Minute))
	events := []*gonostr.Event{first, second, third}

	fingerprints := map[string]string{}
	for index, order := range permuteEvents(events) {
		idx, store := newTemplateIndexer(t, filepath.Join(t.TempDir(), "index.db"))
		ingestAll(t, idx, order)
		live := templateFingerprint(t, store, s.repository)

		result, err := idx.RebuildRepository(ctx, s.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil || !result.Activated {
			t.Fatalf("rebuild: result=%#v err=%v", result, err)
		}
		rebuilt := templateFingerprint(t, store, s.repository)
		if live != rebuilt {
			t.Fatalf("permutation %d: live=%s rebuilt=%s", index, live, rebuilt)
		}
		current, found := templateCurrent(t, idx, s.repository, s.repository, "weekly-report")
		if !found || current.EventID != third.ID.Hex() {
			t.Fatalf("permutation %d current=%#v found=%t", index, current, found)
		}
		for _, event := range events {
			if _, found, err := idx.TemplateRevision(ctx, s.repository, event.ID.Hex()); err != nil || !found {
				t.Fatalf("permutation %d lost revision %s after rebuild: found=%t err=%v", index, event.ID.Hex(), found, err)
			}
		}
		fingerprints[live] = ""
	}
	if len(fingerprints) != 1 {
		t.Fatalf("arrival order changed the projection: %v", fingerprints)
	}
}

func templateFingerprint(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	ctx := context.Background()
	var records []indexstore.TemplateRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		records, err = tx.ListTemplates(ctx, generation, indexstore.TemplateQuery{Repository: repository})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	digests := make([]string, 0, len(records))
	for _, record := range records {
		digests = append(digests, "template:"+record.Key.Scope+":"+record.Key.TemplateID+":"+record.EventID+":"+record.ProjectionDigest)
	}
	sort.Strings(digests)
	body, err := json.Marshal(digests)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}
