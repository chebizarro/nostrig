package intake

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

var updateWebIntakeVectors = flag.Bool("update-web-intake-vectors", false, "update browser intake fold vectors")

const webIntakeVectorPath = "testdata/web/v1/intake-fold.json"

type webIntakeInput struct {
	Coordinate            string                             `json:"coordinate"`
	Revisions             []RequestRevision                  `json:"revisions"`
	Decisions             []Decision                         `json:"decisions"`
	Policy                protocol.AppliedRepositoryPolicyV1 `json:"policy"`
	PolicyResolved        bool                               `json:"policy_resolved"`
	Configuration         protocol.IntakeConfigurationV1     `json:"configuration"`
	ConfigurationEventID  string                             `json:"configuration_event_id,omitempty"`
	ConfigurationResolved bool                               `json:"configuration_resolved"`
	KnownRevisions        map[string]KnownRevision           `json:"known_revisions"`
	KnownDecisionIntake   map[string]string                  `json:"known_decision_intake"`
	EvaluationInstant     int64                              `json:"evaluation_instant"`
}

type webIntakeResult struct {
	Fold         Fold                           `json:"fold"`
	Dispositions map[string]DecisionDisposition `json:"dispositions"`
	Reasons      map[string]ReasonCode          `json:"reasons"`
}

type webIntakeVector struct {
	Name   string          `json:"name"`
	About  string          `json:"about"`
	Input  webIntakeInput  `json:"input"`
	Result webIntakeResult `json:"result"`
}

type webIntakeCorpus struct {
	Schema  string            `json:"schema"`
	Vectors []webIntakeVector `json:"vectors"`
}

func webInput(input Input) webIntakeInput {
	return webIntakeInput{
		Coordinate: input.Coordinate, Revisions: input.Revisions, Decisions: input.Decisions,
		Policy: input.Policy, PolicyResolved: input.PolicyResolved,
		Configuration: input.Configuration, ConfigurationEventID: input.ConfigurationEventID,
		ConfigurationResolved: input.ConfigurationResolved, KnownRevisions: input.KnownRevisions,
		KnownDecisionIntake: input.KnownDecisionIntake, EvaluationInstant: input.EvaluationInstant,
	}
}

func (input webIntakeInput) foldInput() Input {
	return Input{
		Coordinate: input.Coordinate, Revisions: input.Revisions, Decisions: input.Decisions,
		Policy: input.Policy, PolicyResolved: input.PolicyResolved,
		Configuration: input.Configuration, ConfigurationEventID: input.ConfigurationEventID,
		ConfigurationResolved: input.ConfigurationResolved, KnownRevisions: input.KnownRevisions,
		KnownDecisionIntake: input.KnownDecisionIntake, EvaluationInstant: input.EvaluationInstant,
	}
}

func webResult(input webIntakeInput) webIntakeResult {
	fold := FoldIntake(input.foldInput())
	return webIntakeResult{Fold: fold, Dispositions: fold.Dispositions, Reasons: fold.Reasons}
}

func webIntakeVectors(t *testing.T) webIntakeCorpus {
	s := newScenario(t)
	anyone := &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone}
	disabled := &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeDisabled}

	all := []Decision{
		s.decision(key(0x21), 1_700_000_100, protocol.OpTriageSnooze, protocol.IntakeReasonDeferred),
		s.decision(key(0x22), 1_700_000_200, protocol.OpTriageRoute, protocol.IntakeReasonOwnedElsewhere, key(0x21)),
		s.decision(key(0x23), 1_700_000_300, protocol.OpTriageAccept, protocol.IntakeReasonActionable, key(0x22)),
		s.decision(key(0x24), 1_700_000_400, protocol.OpTriageMerge, protocol.IntakeReasonDuplicate, key(0x23)),
		s.decision(key(0x25), 1_700_000_500, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope, key(0x24)),
		s.decision(key(0x26), 1_700_000_600, protocol.OpTriageAdmissionSet, protocol.IntakeReasonFalsePositive, key(0x25)),
		s.decision(key(0x27), 1_700_000_700, protocol.OpTriageWithdraw, protocol.IntakeReasonRequesterWithdrawal, key(0x26)),
	}
	all[3].Payload.MergeTarget = &protocol.IntakeMergeTargetV1{Type: protocol.IntakeMergeIntoTask, Task: "manifest-duplicate"}
	all[5].Payload.Disposition = protocol.IntakeDispositionAdmitted

	corrected := s.revision
	corrected.EventID, corrected.CreatedAt = key(0x12), s.revision.CreatedAt+50
	corrected.Evidence.EventID = corrected.EventID
	uncorrected := s.revision
	uncorrected.Evidence.Author = s.writer
	allInput := s.input(all, anyone)
	allInput.Revisions = []RequestRevision{corrected, uncorrected}
	allInput.KnownRevisions[corrected.EventID] = KnownRevision{Coordinate: s.coordinate, CreatedAt: corrected.CreatedAt, Request: corrected.Request}
	for index := range allInput.Decisions {
		allInput.Decisions[index].Payload.IntakeEventID = corrected.EventID
	}

	concurrent := []Decision{
		s.decision(key(0x31), 1_700_000_100, protocol.OpTriageAccept, protocol.IntakeReasonActionable),
		s.decision(key(0x32), 1_700_000_100, protocol.OpTriageDecline, protocol.IntakeReasonOutOfScope),
		s.decision(key(0x33), 1_700_000_200, protocol.OpTriageAdmissionSet, protocol.IntakeReasonAbuse),
	}
	concurrent[2].Payload.Disposition = protocol.IntakeDispositionQuarantined

	missing := s.input(nil, anyone)
	missing.PolicyResolved = false
	missing.Policy = protocol.AppliedRepositoryPolicyV1{}

	return webIntakeCorpus{Schema: "manifest.web-intake-fold.v1", Vectors: []webIntakeVector{
		{Name: "admitted", About: "outsider admitted by the policy in force", Input: webInput(s.input(nil, anyone))},
		{Name: "quarantined", About: "outsider quarantined by disabled intake", Input: webInput(s.input(nil, disabled))},
		{Name: "unresolved-admission", About: "missing policy remains unresolved rather than quarantined", Input: webInput(missing)},
		{Name: "corrected-identity-and-all-decisions", About: "replaceable correction plus accept decline merge snooze route admission override and V2 withdrawal", Input: webInput(allInput)},
		{Name: "concurrent-decisions", About: "concurrent lifecycle and moderation decisions use deterministic causal tie breaks", Input: webInput(s.input(concurrent, anyone))},
	}}
}

func TestWebIntakeGoldenVectors(t *testing.T) {
	corpus := webIntakeVectors(t)
	for index := range corpus.Vectors {
		corpus.Vectors[index].Result = webResult(corpus.Vectors[index].Input)
	}
	want, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateWebIntakeVectors {
		if err := os.MkdirAll(filepath.Dir(webIntakeVectorPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(webIntakeVectorPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(webIntakeVectorPath)
	if err != nil {
		t.Fatalf("read web intake vectors: %v; run with -update-web-intake-vectors", err)
	}
	if string(got) != string(want) {
		t.Fatalf("web intake corpus drifted:\n%s", want)
	}
	for _, vector := range corpus.Vectors {
		permuted := vector.Input
		permuted.Revisions = append([]RequestRevision(nil), vector.Input.Revisions...)
		permuted.Decisions = append([]Decision(nil), vector.Input.Decisions...)
		for left, right := 0, len(permuted.Revisions)-1; left < right; left, right = left+1, right-1 {
			permuted.Revisions[left], permuted.Revisions[right] = permuted.Revisions[right], permuted.Revisions[left]
		}
		for left, right := 0, len(permuted.Decisions)-1; left < right; left, right = left+1, right-1 {
			permuted.Decisions[left], permuted.Decisions[right] = permuted.Decisions[right], permuted.Decisions[left]
		}
		if !reflect.DeepEqual(webResult(vector.Input), webResult(permuted)) {
			t.Fatalf("%s changes under arrival permutation", vector.Name)
		}
	}
}
