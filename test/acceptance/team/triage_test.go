package team

import (
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Criterion (f): triage can accept, decline, merge, snooze, route, and convert
// intake into a canonical task.
//
// The narrative proof is `TestIntakeStoryEndToEnd`
// (internal/taskfabric/intake_acceptance_test.go, `nostrig-n75`): an outside
// contributor's submission, an owner-signed admission rule, quarantine
// visibility, all five decisions, conversion through the ordinary signed
// creation path, and rebuild equivalence over the whole story. This suite does
// not restate it — restating a 600-line narrative in a second place produces a
// second thing to keep true, not a second proof.
//
// What it does add is the phase-gate check that story cannot make about itself:
// that the five decisions are still five *distinct, individually observable*
// outcomes when they arrive as ordinary signed events at an ordinary indexer
// with no service in the loop, and that each leaves its own evidence in the
// projection a reader consumes. A regression that collapsed two decisions into
// one disposition would pass a suite that only asserted "the story completed".
func TestEveryTriageDecisionFoldsToItsOwnObservableOutcome(t *testing.T) {
	f := newTeamFixture(t)

	converted := "task-converted"
	cases := []struct {
		name   string
		op     protocol.OperationName
		mutate func(*protocol.IntakeDecisionV1, time.Time)
		assert func(*testing.T, indexstore.IntakeTriageRecord)
	}{
		{
			name: "accept", op: protocol.OpTriageAccept,
			mutate: func(d *protocol.IntakeDecisionV1, _ time.Time) {
				d.Reason, d.LinkedTask = protocol.IntakeReasonActionable, converted
			},
			assert: func(t *testing.T, record indexstore.IntakeTriageRecord) {
				if record.State != protocol.IntakeStateAccepted {
					t.Fatalf("state = %q", record.State)
				}
				// Conversion is the criterion's last clause: an accepted intake
				// names the canonical task it became.
				if record.LinkedTask != converted {
					t.Fatalf("accepted intake linked task = %q, want %q", record.LinkedTask, converted)
				}
			},
		},
		{
			name: "decline", op: protocol.OpTriageDecline,
			mutate: func(d *protocol.IntakeDecisionV1, _ time.Time) { d.Reason = protocol.IntakeReasonOutOfScope },
			assert: func(t *testing.T, record indexstore.IntakeTriageRecord) {
				if record.State != protocol.IntakeStateDeclined {
					t.Fatalf("state = %q", record.State)
				}
			},
		},
		{
			name: "merge", op: protocol.OpTriageMerge,
			mutate: func(d *protocol.IntakeDecisionV1, _ time.Time) {
				d.Reason = protocol.IntakeReasonDuplicate
				d.MergeTarget = &protocol.IntakeMergeTargetV1{Type: protocol.IntakeMergeIntoTask, Task: converted}
			},
			assert: func(t *testing.T, record indexstore.IntakeTriageRecord) {
				if record.State != protocol.IntakeStateMerged {
					t.Fatalf("state = %q", record.State)
				}
				if record.MergeTarget == nil || record.MergeTarget.Task != converted {
					t.Fatalf("merge target = %+v", record.MergeTarget)
				}
			},
		},
		{
			name: "snooze", op: protocol.OpTriageSnooze,
			mutate: func(d *protocol.IntakeDecisionV1, at time.Time) {
				d.Reason, d.SnoozeUntil = protocol.IntakeReasonDeferred, at.Add(time.Hour).Unix()
			},
			assert: func(t *testing.T, record indexstore.IntakeTriageRecord) {
				if record.State != protocol.IntakeStateSnoozed {
					t.Fatalf("state = %q", record.State)
				}
				if record.SnoozeUntil == 0 {
					t.Fatal("a snooze recorded no wake time")
				}
			},
		},
		{
			name: "route", op: protocol.OpTriageRoute,
			mutate: func(d *protocol.IntakeDecisionV1, _ time.Time) {
				d.Reason = protocol.IntakeReasonOwnedElsewhere
				d.RouteTarget = &protocol.IntakeRouteTargetV1{Type: protocol.IntakeRouteToQueue, Queue: "platform"}
			},
			assert: func(t *testing.T, record indexstore.IntakeTriageRecord) {
				if record.State != protocol.IntakeStateRouted {
					t.Fatalf("state = %q", record.State)
				}
				if record.RouteTarget == nil || record.RouteTarget.Queue != "platform" {
					t.Fatalf("route target = %+v", record.RouteTarget)
				}
			},
		},
	}

	states := map[protocol.IntakeStateV1]string{}
	for index, test := range cases {
		at := f.at.Add(time.Duration(index) * time.Minute)
		coordinate := f.submitIntake("Request "+test.name, at)
		f.decideIntake(test.op, coordinate, at.Add(10*time.Second), test.mutate)

		record := f.triage(coordinate)
		test.assert(t, record)
		// Admission has to have actually resolved, against a named policy
		// revision. Without this the rebuild-equality check at the end would be
		// comparing one empty disposition to another and reporting agreement.
		if record.Disposition != protocol.IntakeDispositionAdmitted {
			t.Fatalf("%s: disposition = %q, want an admitted request", test.name, record.Disposition)
		}
		if record.AppliedPolicyEventID != f.policyEvent {
			t.Fatalf("%s: admission derived against policy %q, want %q",
				test.name, record.AppliedPolicyEventID, f.policyEvent)
		}
		if record.DispositionEventID == "" && record.StateEventID == "" {
			t.Fatalf("%s left no attributable evidence: %+v", test.name, record)
		}
		// Distinctness, stated as a property rather than assumed from the five
		// separate assertions above.
		if previous, clash := states[record.State]; clash {
			t.Fatalf("%s and %s folded to the same state %q", test.name, previous, record.State)
		}
		states[record.State] = test.name
	}
	if len(states) != 5 {
		t.Fatalf("five decisions produced %d distinct states", len(states))
	}

	// And the whole set re-derives: the states are folded from retained signed
	// events, not accumulated in the row they happened to update.
	before := f.triageFingerprint()
	f.rebuild()
	if after := f.triageFingerprint(); after != before {
		t.Fatalf("a rebuild changed triage state:\nbefore %s\n after %s", before, after)
	}
}

// submitIntake publishes one outside contributor's signed request.
func (f *teamFixture) submitIntake(title string, at time.Time) string {
	f.t.Helper()
	payload := protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: f.stranger},
		Title:     title,
	}
	canonical, err := protocol.CanonicalIntakeRequestV1(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	event, err := nip34.BuildIntakeRequestEntityEvent(canonical, f.stranger, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.strangerKey))
	coordinate, err := protocol.IntakeRequestCoordinate(f.stranger, f.repository, canonical.IntakeID)
	if err != nil {
		f.t.Fatal(err)
	}
	return coordinate
}

// decideIntake signs one triage decision against the intake's observed frontier
// and indexes it.
func (f *teamFixture) decideIntake(op protocol.OperationName, coordinate string, at time.Time, mutate func(*protocol.IntakeDecisionV1, time.Time)) *gonostr.Event {
	f.t.Helper()
	record := f.triage(coordinate)
	payload := protocol.IntakeDecisionV1{Intake: coordinate, IntakeEventID: record.CurrentEventID}
	if mutate != nil {
		mutate(&payload, at)
	}
	event, err := nip34.BuildIntakeDecisionEvent(op, payload, f.policy, f.policyEvent, "", record.ObservedFrontier, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

func (f *teamFixture) triage(coordinate string) indexstore.IntakeTriageRecord {
	f.t.Helper()
	record, found, err := taskfabric.IndexstoreIntakeStateRepository{Store: f.store}.LoadIntakeTriage(f.ctx, f.repository, coordinate)
	if err != nil {
		f.t.Fatal(err)
	}
	if !found {
		f.t.Fatalf("no triage projection for %s", coordinate)
	}
	return record
}

// triageFingerprint is a stable digest of every intake's decided outcome.
func (f *teamFixture) triageFingerprint() string {
	f.t.Helper()
	var out string
	records, err := taskfabric.IndexstoreIntakeStateRepository{Store: f.store}.ListIntakeTriage(f.ctx, indexstore.IntakeRequestQuery{
		Repository: f.repository, Disposition: indexstore.IntakeDispositionFilterAll,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	for _, record := range records {
		out += record.Coordinate + "=" + string(record.State) + "/" + string(record.Disposition) + ";"
	}
	return out
}
