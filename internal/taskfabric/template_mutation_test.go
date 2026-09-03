package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type stubTemplateState struct {
	current   indexstore.TemplateRecord
	found     bool
	revisions map[string]indexstore.TemplateRecord
	list      []indexstore.TemplateRecord
	err       error
}

func (s *stubTemplateState) LoadTemplate(context.Context, indexstore.TemplateKey) (indexstore.TemplateRecord, bool, error) {
	return s.current, s.found, s.err
}

func (s *stubTemplateState) LoadTemplateRevision(_ context.Context, _, eventID string) (indexstore.TemplateRecord, bool, error) {
	if s.err != nil {
		return indexstore.TemplateRecord{}, false, s.err
	}
	record, ok := s.revisions[eventID]
	return record, ok, nil
}

func (s *stubTemplateState) ListTemplates(context.Context, indexstore.TemplateQuery) ([]indexstore.TemplateRecord, error) {
	return s.list, s.err
}

type templateFixture struct {
	*workflowFixture
	templates *stubTemplateState
}

func newTemplateFixture(t *testing.T) *templateFixture {
	t.Helper()
	return &templateFixture{
		workflowFixture: newWorkflowFixture(t),
		templates:       &stubTemplateState{revisions: map[string]indexstore.TemplateRecord{}},
	}
}

func (f *templateFixture) preparer() *TemplateMutationPreparer {
	return &TemplateMutationPreparer{State: f.templates}
}

func (f *templateFixture) template(team, previous, title string) protocol.TemplateV1 {
	return protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: f.repository, Team: team,
		TemplateID: "weekly-report", Variant: protocol.TemplateVariantIssue,
		Policy: f.policy, PolicyEventID: f.policyEvent, PreviousEventID: previous,
		Name: "Weekly report",
		Issue: &protocol.TemplateIssueV1{
			TitlePattern: title, WorkflowStateID: "backlog", LabelIDs: []string{"kind-bug"},
		},
	}
}

func (f *templateFixture) signedTemplate(t *testing.T, payload protocol.TemplateV1, key gonostr.SecretKey, at time.Time) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildTemplateEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *templateFixture) publishRequest(event *gonostr.Event, expected string) TemplateEntityPublishRequest {
	return TemplateEntityPublishRequest{
		Repository: f.repository, ExpectedEventID: expected, SignedEntity: *event,
		CommandID: strings.Repeat("1", 64), CommandSigner: event.PubKey.Hex(),
	}
}

func (f *templateFixture) record(t *testing.T, event *gonostr.Event, payload protocol.TemplateV1) indexstore.TemplateRecord {
	t.Helper()
	canonical, err := protocol.CanonicalTemplateV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := canonical.Scope()
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTemplateRecord(indexstore.TemplateRecord{
		Key:      indexstore.TemplateKey{Repository: f.repository, Scope: scope, TemplateID: canonical.TemplateID},
		Template: canonical, EventID: event.ID.Hex(), Author: event.PubKey.Hex(),
		CreatedAt: int64(event.CreatedAt), Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f *templateFixture) project(t *testing.T, event *gonostr.Event, payload protocol.TemplateV1) {
	t.Helper()
	record := f.record(t, event, payload)
	f.templates.current, f.templates.found = record, true
	f.templates.revisions[record.EventID] = record
}

// The preparer carries the caller's exact bytes and re-submitting the identical
// event against its own projection is Unchanged rather than a conflict, so a
// retried command is idempotent.
func TestTemplatePublishIsByteIdenticalAndIdempotent(t *testing.T) {
	ctx := context.Background()
	f := newTemplateFixture(t)
	payload := f.template("", "", "Weekly report")
	event := f.signedTemplate(t, payload, f.ownerKey, f.at)

	first, err := f.preparer().PrepareTemplatePublish(ctx, f.publishRequest(event, ""))
	if err != nil {
		t.Fatal(err)
	}
	if first.Unchanged || first.EntityEvent == nil || first.ResourceKind != ResourceKindTemplate {
		t.Fatalf("bundle=%+v", first)
	}
	coordinate, err := protocol.TemplateCoordinate(f.owner, f.repository, "weekly-report")
	if err != nil {
		t.Fatal(err)
	}
	if first.ResourceID != coordinate {
		t.Fatalf("resource id = %q, want the template coordinate", first.ResourceID)
	}

	f.project(t, event, payload)
	second, err := f.preparer().PrepareTemplatePublish(ctx, f.publishRequest(event, event.ID.Hex()))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Unchanged {
		t.Fatal("re-publishing the identical event must be unchanged")
	}
	submitted, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	for _, bundle := range []*MutationBundle{first, second} {
		carried, err := json.Marshal(bundle.EntityEvent)
		if err != nil {
			t.Fatal(err)
		}
		if string(carried) != string(submitted) {
			t.Fatal("the preparer rewrote the caller's signed bytes")
		}
	}
}

// The three claims a successor makes are checked separately and all must hold:
// the caller's expected revision, the payload's lineage, and the timestamp that
// decides replaceable resolution.
func TestTemplatePublishRefusesStaleAndUnverifiableClaims(t *testing.T) {
	ctx := context.Background()
	f := newTemplateFixture(t)
	first := f.template("", "", "Weekly report")
	firstEvent := f.signedTemplate(t, first, f.ownerKey, f.at)
	f.project(t, firstEvent, first)

	cases := map[string]struct {
		payload  protocol.TemplateV1
		at       time.Time
		expected string
		reason   string
	}{
		"no expected revision": {
			payload: f.template("", firstEvent.ID.Hex(), "Weekly status"), at: f.at.Add(time.Minute),
			expected: "", reason: "stale_projection",
		},
		"wrong expected revision": {
			payload: f.template("", firstEvent.ID.Hex(), "Weekly status"), at: f.at.Add(time.Minute),
			expected: strings.Repeat("9", 64), reason: "stale_projection",
		},
		"lineage names another revision": {
			payload: f.template("", strings.Repeat("8", 64), "Weekly status"), at: f.at.Add(time.Minute),
			expected: firstEvent.ID.Hex(), reason: "stale_revision",
		},
		"timestamp would never win replacement": {
			payload: f.template("", firstEvent.ID.Hex(), "Weekly status"), at: f.at,
			expected: firstEvent.ID.Hex(), reason: "stale_timestamp",
		},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			event := f.signedTemplate(t, test.payload, f.ownerKey, test.at)
			_, err := f.preparer().PrepareTemplatePublish(ctx, f.publishRequest(event, test.expected))
			var conflict *ConflictError
			if !errors.As(err, &conflict) || conflict.Reason != test.reason {
				t.Fatalf("err=%v want conflict %q", err, test.reason)
			}
		})
	}

	// A root revision claiming a predecessor nothing has projected cannot be
	// verified, and an unverifiable lineage claim is refused rather than
	// admitted.
	f.templates.current, f.templates.found = indexstore.TemplateRecord{}, false
	orphan := f.signedTemplate(t, f.template("", strings.Repeat("7", 64), "Weekly report"), f.ownerKey, f.at)
	_, err := f.preparer().PrepareTemplatePublish(ctx, f.publishRequest(orphan, ""))
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != "unknown_previous_revision" {
		t.Fatalf("err=%v", err)
	}
}

// Succession freezes identity. A revision that changes the variant could never
// have been the thing an existing provenance reference or form pin named.
func TestTemplatePublishRefusesIdentityChange(t *testing.T) {
	ctx := context.Background()
	f := newTemplateFixture(t)
	first := f.template("", "", "Weekly report")
	firstEvent := f.signedTemplate(t, first, f.ownerKey, f.at)
	f.project(t, firstEvent, first)

	retyped := f.template("", firstEvent.ID.Hex(), "Weekly report")
	retyped.Variant = protocol.TemplateVariantIntakeForm
	retyped.Issue = nil
	retyped.IntakeForm = &protocol.TemplateIntakeFormV1{Fields: []protocol.TemplateFormFieldV1{
		{Key: "severity", Name: "Severity", Type: protocol.TemplateFormFieldString},
	}}
	event := f.signedTemplate(t, retyped, f.ownerKey, f.at.Add(time.Minute))
	_, err := f.preparer().PrepareTemplatePublish(ctx, f.publishRequest(event, firstEvent.ID.Hex()))
	if err == nil || !strings.Contains(err.Error(), "variant") {
		t.Fatalf("err=%v", err)
	}
}

// The signer of the entity and the signer of the command must be the same
// principal: publication republishes the caller's bytes, so a mismatch would
// let one identity publish under another's name.
func TestTemplatePublishRequiresMatchingSigners(t *testing.T) {
	ctx := context.Background()
	f := newTemplateFixture(t)
	event := f.signedTemplate(t, f.template("", "", "Weekly report"), f.ownerKey, f.at)
	request := f.publishRequest(event, "")
	request.CommandSigner = f.outsider
	if _, err := f.preparer().PrepareTemplatePublish(ctx, request); err == nil {
		t.Fatal("a command signed by another principal must be refused")
	}
}
