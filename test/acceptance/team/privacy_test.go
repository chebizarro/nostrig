package team

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Criterion (h): private task titles and labels do not appear in public relay
// tags -- and, since nostrig-4tlr, what confidentiality does and does not mean
// beyond that sentence.
//
// This is the criterion most easily reported dishonestly, because the sentence
// is about *tags* while the thing anyone actually wants is confidentiality. So
// the suite settles both, separately, and reports the second as the boundary it
// is:
//
//   - The literal criterion HOLDS on the native V3 path. A task's title never
//     enters a tag; neither do its labels, its assignee, or its identifier. The
//     tag set is structural only: schema, domain, operation, repository, policy.
//   - The substance now holds for exactly ONE content family. Memory content is
//     sealed under the team epoch key, so a relay storing the event cannot read
//     it and a removed member cannot either -- proved end to end in
//     content_encryption_test.go, designed in
//     docs/designs/content-encryption-boundary.md.
//   - Task content is now sealable but is NOT sealed by default, and the
//     difference matters. Since nostrig-bs6q a task's prose fields --
//     description, notes, acceptance_criteria, blocker_description, design --
//     MAY carry ciphertext, and a removed member cannot read it
//     (task_content_encryption_test.go). Nothing writes one yet: no CLI flag
//     seals a task field, so every task this suite builds is plaintext and any
//     relay storing it can read the title. The assertion below therefore
//     asserts the DEFAULT, not a limit of the protocol.
//   - The TITLE specifically is not sealable at all, and that is a finding.
//     internal/taskmodel -- the frozen Beads-compatible projection -- requires
//     a plaintext title and holds no epoch key, so sealing one would break a
//     compatibility contract rather than a privacy one.
//   - Task STRUCTURE is not sealable at all, and that is a finding rather than
//     an omission. Labels and every other OR-set field are refused because
//     sealing them destroys set identity: NIP-44 draws a fresh nonce per
//     message, so two members adding one label produce two ciphertexts, two
//     element ids, and a set holding the same label twice forever. See
//     docs/designs/task-content-encryption.md.
//   - The substance DOES NOT hold for attachment or search content, and for
//     attachments that is asserted below rather than merely written here.
//     nostrig-f25a found the byte pipeline is greenfield -- nothing in this
//     tree uploads, downloads, or stores a blob, and no first-party code
//     imports the vendored Blossom client -- so attachment bytes live wherever
//     the URL points, in the clear, and the reference that names them leaks
//     the filename too. See docs/designs/attachment-encryption.md.
//   - On the `bd` compatibility path, labels ARE public tags by design, because
//     that path exists to be readable by Beads-shaped tooling. It is named here
//     so nobody discovers it later and calls it a regression.
//   - Two more families really are sealed today, and this suite proves it rather
//     than asserting it: notification delivery and team epoch-key distribution
//     disclose nothing on the wire but the one recipient they are for.
//
// The epic row for this criterion is therefore still PARTIAL, but partial in a
// smaller way than it was, and the reason is written down here in executable
// form.
func TestPrivateTagsHoldAndOnlyMemoryContentIsEncrypted(t *testing.T) {
	f := newTeamFixture(t)
	const secretTitle = "Acquire Northgate Holdings before the announcement"
	const secretLabel = "project-northgate"

	t.Run("a native task operation puts nothing sensitive in a tag", func(t *testing.T) {
		event := f.taskFieldOperation("task-private", "title", secretTitle, f.at)
		assertNoTagContains(t, event, secretTitle, "the task title")
		assertNoTagContains(t, event, "task-private", "the task identifier")

		// Positive control: the tag set really is what a relay indexes on, and
		// the structural facts really are there. Without this, "no tag contains
		// the title" could be true of an event with no tags at all.
		if !hasTag(event, "t", "manifest:task") {
			t.Fatalf("the operation carried no domain tag: %v", event.Tags)
		}
	})

	t.Run("a native label set operation puts the label in no tag", func(t *testing.T) {
		event := f.taskLabelOperation("task-private", secretLabel, f.at.Add(time.Minute))
		assertNoTagContains(t, event, secretLabel, "the label")
	})

	t.Run("a task title written the ordinary way is still plaintext on the wire", func(t *testing.T) {
		// This asserts the DEFAULT, not a limit. Sealing a task title is
		// possible since nostrig-bs6q; nothing writes one, because no CLI flag
		// seals a task field yet. The day one does, this assertion should be
		// narrowed to "a task written without --sensitivity is plaintext"
		// rather than deleted: the plaintext default is itself a fact worth
		// holding, since a caller who forgets the flag must not believe they
		// got confidentiality.
		event := f.taskFieldOperation("task-plain", "title", secretTitle, f.at.Add(2*time.Minute))
		if !strings.Contains(event.Content, secretTitle) {
			t.Fatal("a task title written without sealing was not plaintext; if task sealing became " +
				"the default, the ledger entry for criterion (h) must be upgraded")
		}
	})

	t.Run("but the same prose sealed as a description is unreadable without the epoch key", func(t *testing.T) {
		// The capability the assertion above must not be read as denying.
		// It is a description rather than a title because title turned out NOT
		// to be sealable: the frozen Beads-compatible projection requires a
		// plaintext title and holds no epoch key. See
		// docs/designs/task-content-encryption.md.
		epochKey, err := nip34.GenerateTeamEpochKey()
		if err != nil {
			t.Fatal(err)
		}
		event := f.publishSealedTaskField("task-sealed", "description", epochKey, 1, secretTitle,
			f.at.Add(2*time.Minute+30*time.Second))
		if strings.Contains(event.Content, secretTitle) {
			t.Fatalf("sealed task content travelled in the clear: %s", event.Content)
		}
		assertNoTagContains(t, event, secretTitle, "the sealed task description")
		content, err := nip34.OpenTaskFieldContent(epochKey, sealedTaskRecordOf(t, event),
			nip34.TaskContentBinding{Repository: f.repository, TaskID: "task-sealed",
				Team: f.team, Epoch: 1, Field: "description"})
		if err != nil || content.Text != secretTitle {
			t.Fatalf("the epoch key holder read %v %q", err, content.Text)
		}
	})

	t.Run("an attachment is a plaintext reference, and the reference leaks", func(t *testing.T) {
		// nostrig-f25a, deferred: the byte pipeline is greenfield, so an
		// attachment is a URL and a digest in the clear. This asserts the
		// deferred state instead of describing it, so the day encrypted blobs
		// land, this fails and forces the ledger row to be upgraded rather
		// than the change to be noticed later.
		const secretFile = "northgate-term-sheet.pdf"
		event := f.taskEvidenceAttach("task-private", protocol.TaskArtifact{
			Kind: "evidence", URL: "https://blossom.example/" + strings.Repeat("ab", 32),
			SHA256: strings.Repeat("ab", 32), MediaType: "application/pdf",
			SizeBytes: 84213, Name: secretFile,
		}, f.at.Add(4*time.Minute))

		if !strings.Contains(event.Content, secretFile) {
			t.Fatal("the attachment filename was not plaintext; encrypted attachments may have " +
				"landed, in which case docs/designs/attachment-encryption.md and the ledger row " +
				"for criterion (h) must be upgraded and this assertion replaced")
		}
		if !strings.Contains(event.Content, "https://blossom.example/") {
			t.Fatal("the attachment URL was not plaintext")
		}
		// And the sealing vocabulary refuses to pretend otherwise: evidence is
		// not a sealable field, so nothing can claim to have hidden it.
		if protocol.TaskFieldSealable("evidence") {
			t.Fatal("evidence is marked sealable while the byte pipeline does not exist")
		}
	})

	t.Run("and a label cannot be sealed at all, by design", func(t *testing.T) {
		epochKey, err := nip34.GenerateTeamEpochKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := nip34.SealTaskFieldContent(epochKey, nip34.TaskContentBinding{
			Repository: f.repository, TaskID: "task-private", Team: f.team, Epoch: 1, Field: "labels",
		}, secretLabel); err == nil {
			t.Fatal("a label was sealed; sealing an OR-set value destroys set identity")
		}
	})

	t.Run("while memory content is sealed and unreadable without the epoch key", func(t *testing.T) {
		// The confidentiality assertion the plaintext one above used to stand in
		// for. It is deliberately in the same suite as its opposite, so the two
		// families cannot be confused for one another by a reader who only
		// remembers that "private team data" has a test.
		epochKey, err := nip34.GenerateTeamEpochKey()
		if err != nil {
			t.Fatal(err)
		}
		event := f.publishSealedMemory("northgate/holdings", epochKey, 1, secretTitle, f.at.Add(3*time.Minute))
		if strings.Contains(event.Content, secretTitle) {
			t.Fatalf("sealed memory content travelled in the clear: %s", event.Content)
		}
		assertNoTagContains(t, event, secretTitle, "the memory body")

		// Positive control, so "absent" is confidentiality rather than an empty
		// event: the holder of the epoch key reads exactly what was written.
		if got := f.openSealedMemory(epochKey, event, 1); got != secretTitle {
			t.Fatalf("the epoch key holder read %q", got)
		}
		// And a key that was never distributed reads nothing.
		stranger, err := nip34.GenerateTeamEpochKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := nip34.OpenMemoryContent(stranger, sealedRecordOf(t, event), nip34.MemoryContentBinding{
			Repository: f.repository, MemoryID: memoryIDOf(t, event), Team: f.team, Epoch: 1,
		}); err == nil {
			t.Fatal("an unrelated key opened sealed memory content")
		}
	})

	t.Run("the bd compatibility path publishes labels as public tags", func(t *testing.T) {
		event, err := nip34.BuildTaskStateEvent(&beadspb.Issue{
			Id: "task-private", Title: secretTitle, Status: beadspb.Status_STATUS_OPEN,
			Labels: []string{secretLabel},
		}, f.ownerPub, f.at)
		if err != nil {
			t.Fatal(err)
		}
		if !hasTag(event, "t", secretLabel) {
			t.Fatalf("the compatibility path stopped publishing labels as tags: %v", event.Tags)
		}
		// The title still is not a tag, even here.
		assertNoTagContains(t, event, secretTitle, "the task title")
	})

	t.Run("a notification wrap discloses only its recipient", func(t *testing.T) {
		wrap := f.oneNotificationWrap(secretTitle)
		for _, tag := range wrap.Tags {
			if len(tag) < 2 {
				continue
			}
			if tag[0] != protocol.TagPubKey || tag[1] != f.memberA {
				t.Fatalf("a gift wrap carried tag %v", tag)
			}
		}
		if strings.Contains(wrap.Content, secretTitle) {
			t.Fatal("a gift wrap carried the task title in the clear")
		}
	})

	t.Run("an epoch key envelope discloses only its recipient", func(t *testing.T) {
		f.publishOrganizationAndTeam()
		f.publishGrants()
		set := f.recipientSetForNextEpoch()
		rotation := f.publishRotation(set, "", f.at.Add(10*time.Minute), f.grants...)
		key, deliveries := f.distribute(rotation, set, f.at.Add(11*time.Minute))
		material := key.Bytes()
		for _, delivery := range deliveries {
			for _, tag := range delivery.GiftWrap.Tags {
				if len(tag) >= 2 && (tag[0] != protocol.TagPubKey || tag[1] != delivery.Recipient) {
					t.Fatalf("an epoch envelope carried tag %v", tag)
				}
			}
			if strings.Contains(delivery.GiftWrap.Content, string(material[:])) {
				t.Fatal("an epoch envelope carried raw key material")
			}
		}
	})
}

func assertNoTagContains(t *testing.T, event *gonostr.Event, needle, what string) {
	t.Helper()
	for _, tag := range event.Tags {
		for _, value := range tag {
			if strings.Contains(value, needle) {
				t.Fatalf("%s appeared in a public tag %v", what, tag)
			}
		}
	}
}

func hasTag(event *gonostr.Event, name, value string) bool {
	for _, tag := range event.Tags {
		if len(tag) >= 2 && tag[0] == name && tag[1] == value {
			return true
		}
	}
	return false
}

// taskLabelOperation signs and indexes one label set/add.
func (f *teamFixture) taskLabelOperation(taskID, label string, at time.Time) *gonostr.Event {
	f.t.Helper()
	seed := f.taskFieldOperation(taskID, "title", "Labelled work", at)
	return f.taskSetAdd(taskID, "labels", label, at.Add(time.Second), seed.ID.Hex())
}

// oneNotificationWrap produces one real sealed delivery for member A.
func (f *teamFixture) oneNotificationWrap(title string) *gonostr.Event {
	f.t.Helper()
	ctx := context.Background()
	seed := f.taskFieldOperation("task-notify", "title", title, f.at.Add(20*time.Minute))
	started := f.taskLifecycleOperation("task-notify", f.at.Add(21*time.Minute), seed.ID.Hex())
	f.taskFieldOperation("task-notify", "assignee", f.memberA, f.at.Add(22*time.Minute), started.ID.Hex())

	feed := notificationworker.IndexSourceFeed{Store: f.store}
	facts := notificationworker.IndexFactRepository{
		Store: f.store, Roots: notificationworker.SelfRootResolver{},
		Authority: teamReadsEverything{revision: repeatHex(0x22)},
	}
	runAt := f.at.Add(30 * time.Minute)
	rig := f.notificationWorker("fleet-notify-privacy", f.memberBKey, feed, facts, runAt)
	result, err := rig.worker.Run(ctx, notificationworker.RunRequest{
		Repository: f.repository, WorkerIdentity: "fleet-notify-privacy",
		Policy: notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent}, Now: runAt,
	})
	if err != nil {
		f.t.Fatalf("notification worker: %v", err)
	}
	if result.Submitted != 1 || len(rig.publisher.wraps) != 1 {
		f.t.Fatalf("worker produced %d submissions and %d wraps", result.Submitted, len(rig.publisher.wraps))
	}
	return rig.publisher.wraps[0]
}
