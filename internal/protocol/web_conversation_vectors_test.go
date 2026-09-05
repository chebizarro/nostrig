package protocol

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var updateWebConversationVectors = flag.Bool("update-web-conversation-vectors", false, "update browser conversation fold vectors")

const webConversationVectorPath = "testdata/web/v1/conversation-fold.json"

type webConversationVector struct {
	Name   string                   `json:"name"`
	About  string                   `json:"about"`
	Input  ConversationFoldInputV1  `json:"input"`
	Result ConversationFoldResultV1 `json:"result"`
}

type webConversationCorpus struct {
	Schema  string                  `json:"schema"`
	Vectors []webConversationVector `json:"vectors"`
}

func webConversationVectors(t *testing.T) webConversationCorpus {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	intakeD, err := EntityDValue(EntityIntake, repository, strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	target := "30910:" + owner + ":" + intakeD
	id := func(b byte) string { return strings.Repeat(string(rune(b)), 64) }
	reference := func(url, label string) (ConversationReferenceV1, string) {
		t.Helper()
		canonical, err := CanonicalConversationReferenceV1(ConversationReferenceV1{Kind: ConversationKindSlack, Label: label, URL: url})
		if err != nil {
			t.Fatal(err)
		}
		referenceID, err := ConversationReferenceID(canonical)
		if err != nil {
			t.Fatal(err)
		}
		return canonical, referenceID
	}
	slack, slackID := reference("https://support.slack.com/archives/C42/p7", "Support thread")
	relinked, _ := reference("https://support.slack.com/archives/C42/p7", "Support thread reopened")
	mail, mailID := reference("https://mail.example.com/messages/9", "Customer email")
	link := func(eventID string, at int64, ref ConversationReferenceV1, refID string, parents ...string) ConversationFoldEventV1 {
		return ConversationFoldEventV1{EventID: eventID, CreatedAt: at, Op: OpConversationLink, Parents: parents,
			Payload: ConversationMutationV1{Schema: SchemaConversationMutationV1, TargetKind: ConversationTargetIntake, Target: target, ReferenceID: refID, Reference: &ref}}
	}
	unlink := func(eventID string, at int64, refID string, parents ...string) ConversationFoldEventV1 {
		return ConversationFoldEventV1{EventID: eventID, CreatedAt: at, Op: OpConversationUnlink, Parents: parents,
			Payload: ConversationMutationV1{Schema: SchemaConversationMutationV1, TargetKind: ConversationTargetIntake, Target: target, ReferenceID: refID}}
	}
	base := func(events []ConversationFoldEventV1, evidence map[string]ConversationEvidenceVerdict) ConversationFoldInputV1 {
		return ConversationFoldInputV1{TargetKind: ConversationTargetIntake, Target: target, TargetFound: true, Events: events, Evidence: evidence}
	}

	orSet := base([]ConversationFoldEventV1{
		link(id('b'), 100, slack, slackID),
		unlink(id('c'), 200, slackID, id('b')),
		// A concurrent re-link that never observed the unlink survives it: the
		// unlink removes exactly the dots in its ancestry.
		link(id('d'), 150, relinked, slackID),
		link(id('e'), 300, mail, mailID, id('c'), id('d')),
	}, map[string]ConversationEvidenceVerdict{id('b'): ConversationEvidenceReady, id('d'): ConversationEvidenceReady, id('e'): ConversationEvidenceReady})

	evidence := base([]ConversationFoldEventV1{
		link(id('b'), 100, slack, slackID),
		link(id('d'), 200, mail, mailID),
	}, map[string]ConversationEvidenceVerdict{id('b'): ConversationEvidenceDenied, id('d'): ConversationEvidenceMissing})

	orphan := base([]ConversationFoldEventV1{
		unlink(id('c'), 100, slackID),
		link(id('b'), 200, slack, slackID, id('f')),
	}, map[string]ConversationEvidenceVerdict{id('b'): ConversationEvidenceReady})

	absent := base([]ConversationFoldEventV1{link(id('b'), 100, slack, slackID)},
		map[string]ConversationEvidenceVerdict{id('b'): ConversationEvidenceReady})
	absent.TargetFound = false

	return webConversationCorpus{Schema: "manifest.web-conversation-fold.v1", Vectors: []webConversationVector{
		{Name: "observed-remove-set", About: "link, unlink of its ancestry, a concurrent surviving re-link, and a second reference", Input: orSet},
		{Name: "evidence-verdicts", About: "a denied origin rejects; missing evidence pends and marks the fold incomplete", Input: evidence},
		{Name: "unlink-without-ancestry-and-missing-parent", About: "an unlink that removes nothing rejects; a link with an unknown parent pends", Input: orphan},
		{Name: "target-absent", About: "every operation pends until the target itself is observed", Input: absent},
	}}
}

func TestWebConversationGoldenVectors(t *testing.T) {
	corpus := webConversationVectors(t)
	for index := range corpus.Vectors {
		corpus.Vectors[index].Result = FoldConversationHistory(corpus.Vectors[index].Input)
	}
	want, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateWebConversationVectors {
		if err := os.MkdirAll(filepath.Dir(webConversationVectorPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(webConversationVectorPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(webConversationVectorPath)
	if err != nil {
		t.Fatalf("read web conversation vectors: %v; run with -update-web-conversation-vectors", err)
	}
	if string(got) != string(want) {
		t.Fatalf("web conversation corpus drifted:\n%s", want)
	}
	for _, vector := range corpus.Vectors {
		permuted := vector.Input
		permuted.Events = append([]ConversationFoldEventV1(nil), vector.Input.Events...)
		for left, right := 0, len(permuted.Events)-1; left < right; left, right = left+1, right-1 {
			permuted.Events[left], permuted.Events[right] = permuted.Events[right], permuted.Events[left]
		}
		if !reflect.DeepEqual(FoldConversationHistory(vector.Input), FoldConversationHistory(permuted)) {
			t.Fatalf("%s changes under arrival permutation", vector.Name)
		}
	}
}
