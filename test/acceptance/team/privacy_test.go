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
// tags.
//
// This is the criterion most easily reported dishonestly, because the sentence
// is about *tags* while the thing anyone actually wants is confidentiality. So
// the suite settles both, separately, and reports the second as the boundary it
// is:
//
//   - The literal criterion HOLDS on the native V3 path. A task's title never
//     enters a tag; neither do its labels, its assignee, or its identifier. The
//     tag set is structural only: schema, domain, operation, repository, policy.
//   - The substance DOES NOT hold, and this suite refuses to let that be
//     inferred from the sentence above. A task's title travels in plaintext
//     event content. Any relay that stores the event can read it. Task content
//     encryption is deferred; the epoch-key groundwork in epoch_test.go is the
//     key distribution that a future consumer would use, and no consumer has
//     adopted it yet.
//   - On the `bd` compatibility path, labels ARE public tags by design, because
//     that path exists to be readable by Beads-shaped tooling. It is named here
//     so nobody discovers it later and calls it a regression.
//   - Two families really are sealed today, and this suite proves it rather
//     than asserting it: notification delivery and team epoch-key distribution
//     disclose nothing on the wire but the one recipient they are for.
//
// The epic row for this criterion is therefore PARTIAL-by-design, and the
// reason is written down here in executable form.
func TestPrivateTitlesAndLabelsAreAbsentFromPublicTagsButNotEncrypted(t *testing.T) {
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

	t.Run("but the title is plaintext on the wire", func(t *testing.T) {
		event := f.taskFieldOperation("task-plain", "title", secretTitle, f.at.Add(2*time.Minute))
		if !strings.Contains(event.Content, secretTitle) {
			t.Fatal("the title was not in plaintext content; task content encryption may have landed, " +
				"in which case the ledger entry for criterion (h) must be upgraded from PARTIAL")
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
