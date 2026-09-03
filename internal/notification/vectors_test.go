package notification

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

var updateVectors = flag.Bool("update-notification-vectors", false, "rewrite the notification golden vectors")

// vector is one frozen cross-language derivation case: a complete question and
// the exact notifications it must produce.
//
// These files are the contract a TypeScript port is proven against. A
// relay-direct client derives its own inbox, so "the same event notifies the
// same people in the browser" cannot be a claim -- it has to be a corpus both
// implementations run, down to the idempotency keys, because those keys are
// what make a client-derived notification and a delivered one the same thing.
type vector struct {
	Name   string            `json:"name"`
	About  string            `json:"about"`
	Input  EvaluationInput   `json:"input"`
	Error  string            `json:"error,omitempty"`
	Result *EvaluationResult `json:"result,omitempty"`
}

const vectorDir = "testdata/v1"

func vectorCorpus(t *testing.T) []vector {
	t.Helper()
	f := newFixture(t)

	subscribed := f.recipient(t, f.bob, func(payload *protocol.NotificationPreferencesV1) {
		payload.TaskSubscriptions = []string{"task-1"}
	})
	follower := f.recipient(t, f.bob, func(payload *protocol.NotificationPreferencesV1) {
		payload.ProjectFollows = []string{f.project}
	})
	muted := f.recipient(t, f.bob, func(payload *protocol.NotificationPreferencesV1) {
		payload.Mutes = []protocol.NotificationMuteV1{{SubjectType: protocol.NotificationMuteTask, Subject: "task-1"}}
	})
	minute := int32(540)
	batched := f.recipient(t, f.carol, func(payload *protocol.NotificationPreferencesV1) {
		payload.Routes = []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelEmail, TargetRef: "digest/carol", Enabled: true,
			Schedule: protocol.NotificationScheduleV1{
				Mode: protocol.NotificationScheduleDaily, TimeZone: "America/Vancouver", Minute: &minute,
			},
		}}
	})

	comment := func(input EvaluationInput) EvaluationInput {
		input.Source.Type = protocol.NotificationSourceComment
		input.Source.Task = nil
		input.Source.Comment = &CommentFact{
			TaskID: "task-1", Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment,
		}
		return input
	}

	viewDelta := f.membershipDelta(t,
		map[string]string{"task-1": "todo", "task-2": "done", "task-3": "todo"},
		map[string]string{"task-1": "done", "task-2": "todo", "task-3": "todo"},
	)
	viewInput := f.input(f.recipient(t, f.bob, nil))
	viewInput.Source.Task.AssigneeAfter = ""
	viewInput.Facts.ViewTransitions = []ViewTransitionFact{f.viewTransition(t, viewDelta)}

	health := f.input(follower, f.recipient(t, f.carol, nil))
	health.Source.Type = protocol.NotificationSourceProjectHealth
	health.Source.Task = nil
	health.Source.ProjectHealth = &ProjectHealthFact{Project: f.project, ProjectEventID: f.policyEvent}

	grant := f.input(f.recipient(t, f.bob, nil))
	grant.Source.Type = protocol.NotificationSourceSecurity
	grant.Source.Task = nil
	grant.Source.Grant = &GrantTransition{
		GrantID: f.grantID, Team: f.team, Principal: f.bob, Changed: true, Complete: true,
	}

	self := f.input(f.recipient(t, f.bob, nil))
	self.Source.ActorRoot = f.bob
	self.Source.Signer = f.bob

	incomplete := f.input(f.recipient(t, f.bob, nil))
	incomplete.Facts.Complete = false
	incomplete.Facts.Reasons = []string{"open-coverage-gaps"}

	unreadable := f.recipient(t, f.carol, nil)
	unreadable.CurrentVisibility = Visibility{Readable: false, Complete: true}
	removed := f.input(unreadable)
	removed.Source.Task.AssigneeAfter = f.carol

	return []vector{
		{
			Name:  "assignee-change-notifies-the-new-assignee",
			About: "The frozen default applies when a principal has published no preferences: enabled, one immediate inbox route. The recipient with no stake in the task is not told.",
			Input: f.input(f.recipient(t, f.bob, nil), f.recipient(t, f.carol, nil)),
		},
		{
			Name:  "comment-notifies-only-subscribers",
			About: "A new threaded comment reaches the principals who subscribed to that task. The default carries no subscriptions, so the second recipient hears nothing.",
			Input: comment(f.input(subscribed, f.recipient(t, f.carol, nil))),
		},
		{
			Name:  "view-membership-entered-and-left",
			About: "Frozen manifest.view-membership-delta.v1 evidence, computed by the saved-view evaluator, becomes one notification per transition. Entering and leaving are different rules and different keys.",
			Input: viewInput,
		},
		{
			Name:  "project-health-notifies-followers",
			About: "A project health update reaches the principals following that project coordinate.",
			Input: health,
		},
		{
			Name:  "grant-change-notifies-the-principal",
			About: "A projected grant change tells the principal whose authority moved; the principal comes from the projection, never from a payload field the signer chose.",
			Input: grant,
		},
		{
			Name:  "self-notification-is-suppressed",
			About: "Assigning yourself is not news. The comparison is between resolved root principals, so acting from a delegated device is still yourself.",
			Input: self,
		},
		{
			Name:  "mute-beats-route-and-batching-defers",
			About: "Precedence, twice over: a task mute silences one recipient before any route is consulted, and a declared daily schedule is a stable omission rather than an immediate delivery.",
			Input: f.input(muted, batched),
		},
		{
			Name:  "removed-member-is-not-told",
			About: "A recipient who could read the source when it happened but cannot now is omitted. Removal cannot unsay what was already delivered; it does stop the next one.",
			Input: removed,
		},
		{
			Name:  "incomplete-evidence-emits-nothing",
			About: "An unsettled recipient enumeration produces no candidates and no omissions at all. The person who is missing from an incomplete enumeration is exactly the person who asked to be told.",
			Input: incomplete,
		},
	}
}

// The golden vectors are regenerated from the corpus and then re-verified from
// disk, so a stored file always describes a derivation this implementation
// actually performs -- and a port can be held to the same file.
func TestNotificationGoldenVectors(t *testing.T) {
	corpus := vectorCorpus(t)
	if *updateVectors {
		if err := os.MkdirAll(vectorDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, candidate := range corpus {
			result, err := Evaluate(candidate.Input)
			if err != nil {
				candidate.Error = err.Error()
				candidate.Result = &result
			} else {
				candidate.Result = &result
			}
			canonical, err := CanonicalEvaluationInput(candidate.Input)
			if err != nil {
				t.Fatal(err)
			}
			candidate.Input = canonical
			encoded, err := json.MarshalIndent(candidate, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(vectorDir, candidate.Name+".json"), append(encoded, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	paths, err := filepath.Glob(filepath.Join(vectorDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != len(corpus) {
		t.Fatalf("found %d vectors on disk, want %d; run go test ./internal/notification -update-notification-vectors", len(paths), len(corpus))
	}
	names := map[string]bool{}
	for _, candidate := range corpus {
		names[candidate.Name] = true
	}
	sort.Strings(paths)
	for _, path := range paths {
		path := path
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var stored vector
			decoder := json.NewDecoder(strings.NewReader(string(raw)))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&stored); err != nil {
				t.Fatalf("vector is not a strict %T: %v", stored, err)
			}
			if !names[stored.Name] {
				t.Fatalf("vector %q is not in the corpus", stored.Name)
			}
			if stored.About == "" {
				t.Fatal("a vector must say what it proves")
			}
			if stored.Result == nil {
				t.Fatal("a vector must carry its result, including an empty one")
			}

			result, evaluateErr := Evaluate(stored.Input)
			if stored.Error != "" {
				if evaluateErr == nil || evaluateErr.Error() != stored.Error {
					t.Fatalf("vector error = %v, want %q", evaluateErr, stored.Error)
				}
				if len(result.Candidates) != 0 {
					t.Fatal("an incomplete vector produced candidates")
				}
			} else if evaluateErr != nil {
				t.Fatalf("stored vector no longer evaluates: %v", evaluateErr)
			}
			if !reflect.DeepEqual(result, *stored.Result) {
				got, _ := json.MarshalIndent(result, "", "  ")
				t.Fatalf("derivation drifted from the frozen vector:\n%s", got)
			}

			// The stored input is already canonical, so a port can hash the
			// file's own bytes rather than reproducing the canonicalizer first.
			canonical, err := CanonicalEvaluationInput(stored.Input)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(canonical, stored.Input) {
				t.Fatal("the stored vector input is not canonical")
			}
			digest, err := EvaluationInputDigest(stored.Input)
			if err != nil {
				t.Fatal(err)
			}
			if digest != stored.Result.Evidence.InputDigest {
				t.Fatal("the stored evidence does not name its own input digest")
			}

			// Every set-valued input is reversed and the question asked again.
			// Two readers who assembled the same facts from two stores must
			// derive the same notifications and the same keys.
			permuted, permutedErr := Evaluate(permuteSets(stored.Input))
			if (permutedErr == nil) != (evaluateErr == nil) {
				t.Fatalf("permuting the facts changed the outcome: %v vs %v", evaluateErr, permutedErr)
			}
			if !reflect.DeepEqual(permuted, result) {
				t.Fatal("permuting set-valued facts changed the derivation")
			}
		})
	}
}

// permuteSets reverses every collection the caller could legitimately have
// assembled in another order.
func permuteSets(input EvaluationInput) EvaluationInput {
	permuted := input
	recipients := append([]RecipientFacts(nil), input.Facts.Recipients...)
	for index := range recipients {
		if recipients[index].Preferences == nil {
			continue
		}
		preferences := *recipients[index].Preferences
		preferences.Routes = reverseSlice(preferences.Routes)
		preferences.Mutes = reverseSlice(preferences.Mutes)
		preferences.TaskSubscriptions = reverseSlice(preferences.TaskSubscriptions)
		preferences.ProjectFollows = reverseSlice(preferences.ProjectFollows)
		recipients[index].Preferences = &preferences
	}
	permuted.Facts.Recipients = reverseSlice(recipients)
	permuted.Facts.Reasons = reverseSlice(input.Facts.Reasons)
	permuted.Facts.ViewTransitions = reverseSlice(input.Facts.ViewTransitions)
	return permuted
}

func reverseSlice[T any](values []T) []T {
	if len(values) == 0 {
		return values
	}
	out := make([]T, 0, len(values))
	for index := len(values) - 1; index >= 0; index-- {
		out = append(out, values[index])
	}
	return out
}
