package materializer

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// The plaintext/ciphertext split for task content (nostrig-bs6q).
//
// This file is the rule, not a description of the rule. The split is decided in
// docs/designs/task-content-encryption.md and enforced by
// protocol.TaskFieldSealable; what follows asserts that the two agree, that
// every field the materializer knows about has been classified deliberately,
// and that the classification is enforced where a keyless node can enforce it.
//
// The point of writing it this way is drift. A design document that says
// "labels stay plaintext" is a sentence; a test that fails when someone adds
// labels to the sealable set is a rule.

// sealedTestTeamCoordinate builds a canonical kind-30910 team coordinate, which
// is what the keyless frame check requires a sealed record to name.
func sealedTestTeamCoordinate(t *testing.T) string {
	t.Helper()
	owner := strings.Repeat("ab", 32)
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, owner, "repo", "acme")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, owner, organization, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	return team
}

// sealedValue builds the wire form of a sealed scalar without needing a key.
// Structural validation is keyless by design, so a syntactically valid NIP-44
// frame is all these assertions require.
func sealedValue(t *testing.T) json.RawMessage {
	t.Helper()
	// version byte 2, then 98 more bytes: the shortest well-formed v2 payload.
	raw := make([]byte, 99)
	raw[0] = 2
	for i := 1; i < len(raw); i++ {
		raw[i] = byte(i)
	}
	sealed := protocol.SealedContentV1{
		Schema: protocol.SchemaSealedContentV1,
		Team:   sealedTestTeamCoordinate(t),
		Epoch:  3, Ciphertext: base64.StdEncoding.EncodeToString(raw),
	}
	encoded, err := json.Marshal(sealed)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// TestEveryKnownTaskFieldIsDeliberatelyClassified is the anti-drift rule.
//
// A field that is neither sealable nor recorded as refused has not been thought
// about. Failing here is the correct outcome for a new field: the author has to
// decide, in the same change that adds it, whether its content is prose that
// may be hidden or structure the system reads.
func TestEveryKnownTaskFieldIsDeliberatelyClassified(t *testing.T) {
	unclassified := []string{}
	for field := range scalarFields {
		_, refused := protocol.TaskFieldSealRefusal(field)
		if !protocol.TaskFieldSealable(field) && !refused {
			unclassified = append(unclassified, field)
		}
	}
	sort.Strings(unclassified)
	if len(unclassified) != 0 {
		t.Fatalf("scalar fields with no sealing decision recorded: %v\n"+
			"add each to sealableTaskFields or to taskFieldSealRefusals with its reason",
			unclassified)
	}
}

// TestNoFieldIsBothSealableAndRefused guards the other direction: a field that
// appears in both tables would make TaskFieldSealable and the recorded reason
// contradict each other, and the reason would be the one nobody reads.
func TestNoFieldIsBothSealableAndRefused(t *testing.T) {
	for _, field := range protocol.SealableTaskFields() {
		if reason, refused := protocol.TaskFieldSealRefusal(field); refused {
			t.Fatalf("field %q is sealable and also carries the refusal %q", field, reason)
		}
	}
}

// TestSealableVocabularyIsExactlyTheDesignedSet pins the list itself.
//
// Written out rather than derived, because deriving it from the same map it
// checks would assert nothing. Changing this list is meant to be a deliberate
// edit to a test that names the design document.
func TestSealableVocabularyIsExactlyTheDesignedSet(t *testing.T) {
	want := []string{
		"acceptance_criteria",
		"blocker_description",
		"description",
		"design",
		"notes",
	}
	if got := protocol.SealableTaskFields(); !reflect.DeepEqual(got, want) {
		t.Fatalf("sealable task fields = %v, want %v\n"+
			"see docs/designs/task-content-encryption.md before changing this", got, want)
	}
}

// TestEveryORSetFieldRefusesSealing is the finding from the scratch proof,
// frozen.
//
// Set-valued fields are refused on four independent grounds, any one of which
// is fatal: the ciphertext is nondeterministic so two adds of one value become
// two elements that never converge; element_id is a public sha256 over the
// plaintext, which is a confirmation oracle for a small vocabulary; a remover
// matches by plaintext value and cannot locate a sealed add; and the keyless
// validator rejects an object where a string belongs. This asserts the outcome:
// no set field may be sealed, by any route.
func TestEveryORSetFieldRefusesSealing(t *testing.T) {
	for field := range stringSetFields {
		if protocol.TaskFieldSealable(field) {
			t.Fatalf("OR-set field %q is marked sealable; sealing it destroys set identity", field)
		}
		if err := protocol.ValidateSealedTaskField(field, nil); err == nil {
			t.Fatalf("ValidateSealedTaskField accepted OR-set field %q", field)
		}
	}
	// evidence is an OR-set too, keyed by attach dot rather than by value.
	if protocol.TaskFieldSealable("evidence") {
		t.Fatal("evidence is marked sealable")
	}
}

// TestMaterializerAcceptsASealedValueOnlyForSealableFields is the enforcement
// half: the rule has to hold where a node without a key applies operations.
func TestMaterializerAcceptsASealedValueOnlyForSealableFields(t *testing.T) {
	value := sealedValue(t)

	for _, field := range protocol.SealableTaskFields() {
		t.Run("accepts sealed "+field, func(t *testing.T) {
			m := newTestMaterializer(t)
			event := scalarSetEvent(t, "seal-"+field, 10, field, string(value))
			requireStatus(t, m.Apply(event, allowMutation()), StatusApplied)
			snapshot, _ := snapshotForReducerTest(m)
			held := snapshot.Task.SealedContent[field]
			if held == nil {
				t.Fatalf("field %q applied but no sealed record was projected", field)
			}
			if held.Schema != protocol.SchemaSealedContentV1 || held.Epoch != 3 {
				t.Fatalf("projected sealed record = %#v", held)
			}
		})
	}

	for _, field := range []string{"title", "assignee", "owner", "created_by", "issue_type",
		"team_id", "parent_id", "cycle_id", "queue", "project", "epic", "branch",
		"duplicate_of", "superseded_by", "template_id", "recurrence_rule"} {
		t.Run("refuses sealed "+field, func(t *testing.T) {
			m := newTestMaterializer(t)
			event := scalarSetEvent(t, "seal-bad-"+field, 10, field, string(value))
			result := m.Apply(event, allowMutation())
			if result.Status == StatusApplied {
				t.Fatalf("a sealed value was accepted for %q, which a keyless reader must read", field)
			}
		})
	}
}

// A sealed winner must not leave the plaintext it replaced behind, and a
// plaintext winner must not leave the ciphertext it replaced behind. Either
// residue would leave two answers to "what is this task's title" with no rule
// for choosing, and the stale one is the leak.
func TestSealedAndPlaintextWinnersReplaceEachOther(t *testing.T) {
	m := newTestMaterializer(t)
	plain := scalarSetEvent(t, "plain-desc", 10, "description", `"Northgate diligence"`)
	requireStatus(t, m.Apply(plain, allowMutation()), StatusApplied)
	snapshot, _ := snapshotForReducerTest(m)
	if snapshot.Task.Description != "Northgate diligence" || snapshot.Task.SealedContent != nil {
		t.Fatalf("plaintext baseline wrong: %q %#v", snapshot.Task.Description, snapshot.Task.SealedContent)
	}

	sealed := scalarSetEvent(t, "sealed-desc", 20, "description", string(sealedValue(t)), plain.ID.Hex())
	requireStatus(t, m.Apply(sealed, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.Description != "" {
		t.Fatalf("sealing left the plaintext %q behind", snapshot.Task.Description)
	}
	if snapshot.Task.SealedContent["description"] == nil {
		t.Fatal("sealing recorded no sealed content")
	}

	back := scalarSetEvent(t, "plain-again", 30, "description", `"Public again"`, sealed.ID.Hex())
	requireStatus(t, m.Apply(back, allowMutation()), StatusApplied)
	snapshot, _ = snapshotForReducerTest(m)
	if snapshot.Task.Description != "Public again" {
		t.Fatalf("description = %q", snapshot.Task.Description)
	}
	if snapshot.Task.SealedContent != nil {
		t.Fatalf("unsealing left the ciphertext behind: %#v", snapshot.Task.SealedContent)
	}
}

// The replacement above is only load-bearing when the projection starts from a
// state that already holds the thing being replaced.
//
// A materializer replaying from empty applies one winning version per field to
// a zero-valued task, so neither residue can occur and both clears are dead
// code. Mutation testing said exactly that: removing either clear changed
// nothing. A checkpoint base is the path where residue is real -- the base task
// is restored wholesale, sealed content and plaintext together, and the next
// operation lands on top of it.
func TestCheckpointBaseResidueIsReplacedInBothDirections(t *testing.T) {
	t.Run("a plaintext write clears the checkpoint's sealed content", func(t *testing.T) {
		m := newTestMaterializer(t)
		seedCheckpointableTask(t, m)
		seal := scalarSetEvent(t, "cp-seal", 10, "description", string(sealedValue(t)))
		requireStatus(t, m.Apply(seal, allowMutation()), StatusApplied)
		checkpoint, err := m.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if checkpoint.Task.SealedContent["description"] == nil {
			t.Fatal("fixture checkpoint holds no sealed description")
		}
		restored, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), nil, allowMutation())
		if err != nil {
			t.Fatal(err)
		}
		plain := scalarSetEvent(t, "cp-plain", 20, "description", `"now public"`, checkpoint.Frontier...)
		requireStatus(t, restored.Apply(plain, allowMutation()), StatusApplied)
		after, err := restored.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if after.Task.Description != "now public" {
			t.Fatalf("description = %q", after.Task.Description)
		}
		if after.Task.SealedContent["description"] != nil {
			t.Fatal("the checkpoint's ciphertext survived a plaintext write; " +
				"the task now carries two answers and the stale one is the leak")
		}
	})

	t.Run("a sealed write clears the checkpoint's plaintext", func(t *testing.T) {
		m := newTestMaterializer(t)
		seedCheckpointableTask(t, m)
		plain := scalarSetEvent(t, "cp2-plain", 10, "description", `"Northgate diligence"`)
		requireStatus(t, m.Apply(plain, allowMutation()), StatusApplied)
		checkpoint, err := m.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if checkpoint.Task.Description != "Northgate diligence" {
			t.Fatal("fixture checkpoint holds no plaintext description")
		}
		restored, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), nil, allowMutation())
		if err != nil {
			t.Fatal(err)
		}
		seal := scalarSetEvent(t, "cp2-seal", 20, "description", string(sealedValue(t)), checkpoint.Frontier...)
		requireStatus(t, restored.Apply(seal, allowMutation()), StatusApplied)
		after, err := restored.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if after.Task.SealedContent["description"] == nil {
			t.Fatal("sealing over a checkpoint recorded no sealed content")
		}
		if after.Task.Description != "" {
			t.Fatalf("sealing left the checkpoint's plaintext %q behind, which is the leak "+
				"sealing was asked to prevent", after.Task.Description)
		}
	})

	t.Run("and clearing drops the checkpoint's sealed content", func(t *testing.T) {
		m := newTestMaterializer(t)
		seedCheckpointableTask(t, m)
		seal := scalarSetEvent(t, "cp3-seal", 10, "description", string(sealedValue(t)))
		requireStatus(t, m.Apply(seal, allowMutation()), StatusApplied)
		checkpoint, err := m.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		restored, err := RestoreTask(testConfig(), signedCheckpointFixture(t, checkpoint), nil, allowMutation())
		if err != nil {
			t.Fatal(err)
		}
		clear := scalarClearEvent(t, "cp3-clear", 20, "description", checkpoint.Frontier...)
		requireStatus(t, restored.Apply(clear, allowMutation()), StatusApplied)
		after, err := restored.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		if after.Task.SealedContent["description"] != nil {
			t.Fatal("field/clear left the ciphertext behind; the task still carries " +
				"the content the clear was asked to remove")
		}
	})
}

// A task that seals nothing must serialise exactly as it did before the field
// existed, or every stored digest in the tree moves.
func TestUnsealedTaskSerialisationIsUnchanged(t *testing.T) {
	task := protocol.TaskStateV3{ID: "task-1", Title: "t", Status: "open"}
	raw, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sealed_content") {
		t.Fatalf("an unsealed task serialised a sealed_content key: %s", raw)
	}
}

// A sealed record whose ciphertext is not a NIP-44 v2 payload is plaintext
// wearing a sealed schema, and is the exact bug the keyless frame check exists
// to catch.
func TestSealedScalarWithPlaintextCiphertextIsRefused(t *testing.T) {
	m := newTestMaterializer(t)
	sealed := protocol.SealedContentV1{
		Schema: protocol.SchemaSealedContentV1,
		Team:   sealedTestTeamCoordinate(t),
		Epoch:  1, Ciphertext: "this is just prose",
	}
	encoded, _ := json.Marshal(sealed)
	result := m.Apply(scalarSetEvent(t, "fake-seal", 10, "description", string(encoded)), allowMutation())
	if result.Status == StatusApplied {
		t.Fatal("plaintext wearing the sealed schema was accepted")
	}
}

// title is the field this work expected to seal and could not, and the reason
// is worth an assertion rather than only a paragraph.
//
// Three independent consumers require a task to have a plaintext title. Two are
// Manifest's own checkpoint validators, and those could have been taught that a
// sealed title is still a title -- the invariant is "this task HAS a title",
// and a sealed one is present, singular, and readable by the members holding
// the key. The third could not be taught anything: internal/taskmodel is the
// frozen Beads-compatible projection, and its entire purpose is to be read by
// tooling that knows nothing about Manifest and holds no epoch key. Sealing the
// title leaves it with no title to project, and every way out -- a placeholder
// string, omitting the task, failing the projection -- changes a frozen
// compatibility contract rather than changing encryption.
//
// So title stays plaintext. This freezes both halves of that decision: the
// refusal, and the reason recorded beside it.
func TestTitleIsRefusedForSealingWithItsReasonRecorded(t *testing.T) {
	if protocol.TaskFieldSealable("title") {
		t.Fatal("title is marked sealable; the Beads-compatible projection requires a plaintext title")
	}
	reason, recorded := protocol.TaskFieldSealRefusal("title")
	if !recorded {
		t.Fatal("title carries no recorded refusal reason")
	}
	if !strings.Contains(reason, "Beads") {
		t.Fatalf("title refusal reason = %q, want the compatibility projection named", reason)
	}
	// The vocabulary and the door must agree.
	m := newTestMaterializer(t)
	if m.Apply(scalarSetEvent(t, "seal-title", 10, "title", string(sealedValue(t))), allowMutation()).Status == StatusApplied {
		t.Fatal("a sealed title was accepted")
	}
	// And the requirement it collides with is still enforced, so this is a real
	// collision rather than a rule nobody checks.
	checkpointable := newTestMaterializer(t)
	seedCheckpointableTask(t, checkpointable)
	if _, err := checkpointable.Snapshot(); err != nil {
		t.Fatalf("baseline task is not checkpointable: %v", err)
	}
}

// seedCheckpointableTask gives a fresh materializer the minimum a checkpoint
// requires: a title, a status, and a status category.
func seedCheckpointableTask(t *testing.T, m *TaskMaterializer) {
	t.Helper()
	title := scalarSetEvent(t, "seed-title", 1, "title", `"seed"`)
	requireStatus(t, m.Apply(title, allowMutation()), StatusApplied)
	lifecycle := payloadEvent(t, "seed-lifecycle", 2, protocol.DomainTask, protocol.OpLifecycleTransition,
		LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, title.ID.Hex())
	requireStatus(t, m.Apply(lifecycle, allowMutation()), StatusApplied)
}
