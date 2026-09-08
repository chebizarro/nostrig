package team

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Criterion (b) extended to task content (nostrig-bs6q).
//
// content_encryption_test.go proved the removed-member claim for MEMORY
// content. This file extends the same claim to the task prose the split allows
// to be sealed, and -- just as importantly -- asserts the boundary of that
// split, because the interesting half of this work is what it refuses to
// encrypt.
//
// The refusal is not caution. docs/designs/task-content-encryption.md records a
// scratch experiment showing that sealing a set-valued field's content breaks
// convergence on four independent grounds. The rule tests in
// internal/materializer/sealed_task_content_test.go freeze the split; this file
// proves the sealed half behaves like the memory half did, against a real
// rotation and a real removal.

// publishSealedTaskField signs and indexes one task field/set whose value is
// sealed under the given epoch key.
func (f *teamFixture) publishSealedTaskField(taskID, field string, epochKey nip34.TeamEpochKey,
	epoch uint64, text string, at time.Time, parents ...string) *gonostr.Event {

	f.t.Helper()
	sealed, err := nip34.SealTaskFieldContent(epochKey, nip34.TaskContentBinding{
		Repository: f.repository, TaskID: taskID, Team: f.team, Epoch: epoch, Field: field,
	}, text)
	if err != nil {
		f.t.Fatalf("seal task field: %v", err)
	}
	return f.taskFieldOperation(taskID, field, sealed, at, parents...)
}

// taskEvidenceAttach signs and indexes one evidence/attach operation.
//
// The evidence OR-set is keyed by the ATTACH EVENT'S OWN ID rather than by a
// digest of the artifact (materializer.reduceEvidence passes
// node.context.EventID as the element id). That is why attachments do not
// inherit the defect labels have: identity is fixed by the signature, so a
// nondeterministic ciphertext could not split one attachment into two elements,
// and the element id commits to nothing an attacker could guess.
func (f *teamFixture) taskEvidenceAttach(taskID string, artifact protocol.TaskArtifact,
	at time.Time, parents ...string) *gonostr.Event {

	f.t.Helper()
	value, err := json.Marshal(artifact)
	if err != nil {
		f.t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpEvidenceAttach,
		Repository: f.repository, TaskID: taskID, Policy: f.policy, PolicyEventID: f.policyEvent,
		Value: value, Parents: append([]string(nil), parents...),
	}
	event, err := nip34.BuildManifestOperationEvent(operation, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	return event
}

// sealedTaskRecordOf pulls the sealed record back out of a published operation,
// as a reader with no key would have to.
func sealedTaskRecordOf(t *testing.T, event *gonostr.Event) *protocol.SealedContentV1 {
	t.Helper()
	var operation protocol.Operation
	if err := json.Unmarshal([]byte(event.Content), &operation); err != nil {
		t.Fatal(err)
	}
	var sealed protocol.SealedContentV1
	if err := json.Unmarshal(operation.Value, &sealed); err != nil {
		t.Fatalf("operation value was not a sealed record: %v", err)
	}
	return &sealed
}

func TestRemovedMemberCannotDecryptSealedTaskContentOfTheNextEpoch(t *testing.T) {
	f := newTeamFixture(t)
	f.publishOrganizationAndTeam()
	f.publishGrants()

	const taskID = "task-northgate"
	const epochOneSecret = "Diligence on Northgate is complete and clean"
	const epochTwoSecret = "The board approved 400 million on Tuesday"

	firstSet := f.recipientSetForNextEpoch()
	rotation1 := f.publishRotation(firstSet, "", f.at.Add(time.Minute), f.grants...)
	firstKey, firstDeliveries := f.distribute(rotation1, firstSet, f.at.Add(61*time.Second))

	memberAKey := f.openEpochKey(f.memberAKey, wrapFor(t, firstDeliveries, f.memberA), f.at.Add(2*time.Minute))
	memberBKey := f.openEpochKey(f.memberBKey, wrapFor(t, firstDeliveries, f.memberB), f.at.Add(2*time.Minute))

	firstDescription := f.publishSealedTaskField(taskID, "description", firstKey, 1,
		epochOneSecret, f.at.Add(3*time.Minute))

	binding := func(field string, epoch uint64) nip34.TaskContentBinding {
		return nip34.TaskContentBinding{
			Repository: f.repository, TaskID: taskID, Team: f.team, Epoch: epoch, Field: field,
		}
	}

	// The baseline. A test in which B could never read a sealed task field
	// would prove nothing about removal.
	t.Run("both entitled members read epoch 1", func(t *testing.T) {
		for name, key := range map[string]nip34.TeamEpochKey{"A": memberAKey, "B": memberBKey} {
			content, err := nip34.OpenTaskFieldContent(key, sealedTaskRecordOf(t, firstDescription), binding("description", 1))
			if err != nil || content.Text != epochOneSecret {
				t.Fatalf("member %s could not read epoch 1: %v %q", name, err, content.Text)
			}
		}
	})

	// B is removed by a signed revocation, and the epoch rotates.
	revoke := f.publishRevocation(f.grants[1], rotation1, f.at.Add(4*time.Minute))
	secondSet := f.recipientSetForNextEpoch()
	if !secondSet.Excludes(f.memberB) || secondSet.Epoch != 2 {
		t.Fatalf("epoch 2 recipient set = %#v", secondSet)
	}
	rotation2 := f.publishRotation(secondSet, rotation1.ID.Hex(), f.at.Add(5*time.Minute),
		rotation1.ID.Hex(), revoke.ID.Hex())
	secondKey, secondDeliveries := f.distribute(rotation2, secondSet, f.at.Add(5*time.Minute+time.Second))

	secondDescription := f.publishSealedTaskField(taskID, "description", secondKey, 2,
		epochTwoSecret, f.at.Add(6*time.Minute), firstDescription.ID.Hex())

	t.Run("the key the removed member kept does not open the next epoch's task content", func(t *testing.T) {
		sealed := sealedTaskRecordOf(t, secondDescription)
		if _, err := nip34.OpenTaskFieldContent(memberBKey, sealed, binding("description", 2)); err == nil {
			t.Fatal("the removed member read epoch 2 task content with the epoch 1 key")
		}
		// And it cannot help itself by claiming the record is epoch 1.
		if _, err := nip34.OpenTaskFieldContent(memberBKey, sealed, binding("description", 1)); err == nil {
			t.Fatal("relabelling the record as epoch 1 opened it")
		}
	})

	t.Run("the member who stayed reads it normally", func(t *testing.T) {
		memberAEpochTwo := f.openEpochKey(f.memberAKey, secondDeliveries[0].GiftWrap, f.at.Add(7*time.Minute))
		content, err := nip34.OpenTaskFieldContent(memberAEpochTwo, sealedTaskRecordOf(t, secondDescription),
			binding("description", 2))
		if err != nil || content.Text != epochTwoSecret {
			t.Fatalf("the remaining member could not read epoch 2: %v %q", err, content.Text)
		}
	})

	t.Run("the field binding refuses content moved between fields of one task", func(t *testing.T) {
		// The splice memory content could not suffer and task content can: two
		// prose fields of the SAME task in the SAME epoch share one key, so a
		// member could lift a task's sealed notes into its title and re-sign.
		// The outer signature would be valid and the (repository, task_id,
		// team, epoch) binding would agree in every member. Only the field
		// name catches it.
		sealed := sealedTaskRecordOf(t, secondDescription)
		memberAEpochTwo := f.openEpochKey(f.memberAKey, secondDeliveries[0].GiftWrap, f.at.Add(7*time.Minute))
		if _, err := nip34.OpenTaskFieldContent(memberAEpochTwo, sealed, binding("notes", 2)); err == nil {
			t.Fatal("a description opened as notes")
		}
		if _, err := nip34.OpenTaskFieldContent(memberAEpochTwo, sealed, binding("design", 2)); err == nil {
			t.Fatal("a description opened as design")
		}
		// Positive control: the same key and record open under the right field.
		if _, err := nip34.OpenTaskFieldContent(memberAEpochTwo, sealed, binding("description", 2)); err != nil {
			t.Fatalf("the correct field did not open: %v", err)
		}
	})

	t.Run("the binding refuses content re-attributed to another task", func(t *testing.T) {
		memberAEpochTwo := f.openEpochKey(f.memberAKey, secondDeliveries[0].GiftWrap, f.at.Add(7*time.Minute))
		other := binding("description", 2)
		other.TaskID = "task-somewhere-else"
		if _, err := nip34.OpenTaskFieldContent(memberAEpochTwo, sealedTaskRecordOf(t, secondDescription), other); err == nil {
			t.Fatal("sealed task content opened under a different task")
		}
	})

	t.Run("neither secret is on the wire in any published event", func(t *testing.T) {
		for _, event := range f.published {
			raw, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{epochOneSecret, epochTwoSecret} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("event %s carried sealed task content in the clear", event.ID.Hex())
				}
			}
		}
	})
}

// The other half of the split, stated as an acceptance fact rather than left in
// a design document: the fields a task's merge and routing depend on cannot be
// sealed, and the refusal happens before any key is involved.
func TestTaskStructuralAndSetContentCannotBeSealed(t *testing.T) {
	f := newTeamFixture(t)
	key, err := nip34.GenerateTeamEpochKey()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("set-valued content is refused at the sealing API", func(t *testing.T) {
		// labels is the field 4tlr named. It is refused because sealing it
		// destroys set identity -- NIP-44 draws a fresh nonce per message, so
		// two members adding one label produce two ciphertexts, two element
		// ids, and a set that holds the same label twice forever.
		for _, field := range []string{"labels", "skills", "spec_ids", "label_ids",
			"project_ids", "commits", "pull_requests", "aliases", "evidence"} {
			if _, err := nip34.SealTaskFieldContent(key, nip34.TaskContentBinding{
				Repository: f.repository, TaskID: "task-x", Team: f.team, Epoch: 1, Field: field,
			}, "secret"); err == nil {
				t.Fatalf("the sealing API accepted set field %q", field)
			}
		}
	})

	t.Run("routing and identity content is refused at the sealing API", func(t *testing.T) {
		for _, field := range []string{"title", "assignee", "owner", "created_by", "status",
			"priority", "team_id", "parent_id", "cycle_id", "queue", "due_at"} {
			if _, err := nip34.SealTaskFieldContent(key, nip34.TaskContentBinding{
				Repository: f.repository, TaskID: "task-x", Team: f.team, Epoch: 1, Field: field,
			}, "secret"); err == nil {
				t.Fatalf("the sealing API accepted structural field %q", field)
			}
		}
	})

	t.Run("and prose content is accepted, so the refusals mean something", func(t *testing.T) {
		for _, field := range protocol.SealableTaskFields() {
			if _, err := nip34.SealTaskFieldContent(key, nip34.TaskContentBinding{
				Repository: f.repository, TaskID: "task-x", Team: f.team, Epoch: 1, Field: field,
			}, "secret"); err != nil {
				t.Fatalf("the sealing API refused prose field %q: %v", field, err)
			}
		}
	})
}
