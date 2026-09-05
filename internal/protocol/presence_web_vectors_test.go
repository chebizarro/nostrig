package protocol

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

var updateWebPresenceVectors = flag.Bool("update-web-presence-vectors", false, "rewrite the local web presence golden vector")

const webPresenceVectorPath = "testdata/web/v1/presence.json"

type webPresenceCorpus struct {
	Schema  string              `json:"schema"`
	Vectors []webPresenceVector `json:"vectors"`
}

type webPresenceVector struct {
	Name                 string        `json:"name"`
	About                string        `json:"about"`
	Event                gonostr.Event `json:"event"`
	Accepted             bool          `json:"accepted"`
	Canonical            string        `json:"canonical,omitempty"`
	Error                string        `json:"error,omitempty"`
	ReceiptAt            int64         `json:"receipt_at"`
	ConfiguredRepository string        `json:"configured_repository"`
	ReadableRoots        []string      `json:"readable_roots"`
	VisibleTasks         []string      `json:"visible_tasks"`
	Display              bool          `json:"display"`
	DisplayReason        string        `json:"display_reason"`
}

func TestWebPresenceGoldenVectors(t *testing.T) {
	corpus := webPresenceCorpus{Schema: "manifest.web-presence-corpus.v1", Vectors: webPresenceVectors()}
	for index := range corpus.Vectors {
		vector := &corpus.Vectors[index]
		body, err := ValidatePresenceEvent(&vector.Event)
		vector.Accepted = err == nil
		if err != nil {
			vector.Error = err.Error()
			vector.Canonical = ""
			continue
		}
		canonical, marshalErr := json.Marshal(body)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		vector.Canonical = string(canonical)
		vector.Error = ""
	}
	want, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateWebPresenceVectors {
		if err := os.MkdirAll(filepath.Dir(webPresenceVectorPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(webPresenceVectorPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(webPresenceVectorPath)
	if err != nil {
		t.Fatalf("read web presence vectors: %v; run go test ./internal/protocol -run TestWebPresenceGoldenVectors -update-web-presence-vectors", err)
	}
	if string(got) != string(want) {
		t.Fatalf("web presence corpus drifted:\n%s", want)
	}
}

func webPresenceVectors() []webPresenceVector {
	const (
		root = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		peer = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		repo = "30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest"
		task = "task-1"
		now  = int64(1700000100)
	)
	base := func(op PresenceOperation, target string, recipients, frontier []string, createdAt, expiresAt int64) gonostr.Event {
		body := Presence{Schema: SchemaPresenceV1, Op: op, Scope: repo, Target: target, Recipients: recipients, Frontier: frontier, ExpiresAt: expiresAt}
		content, err := json.Marshal(body)
		if err != nil {
			panic(err)
		}
		tags := gonostr.Tags{{TagSchema, SchemaPresenceV1}, {TagTopic, "manifest:presence"}, {TagOp, string(op)}, {TagAddress, repo}}
		for _, recipient := range recipients {
			tags = append(tags, gonostr.Tag{TagPubKey, recipient})
		}
		pubkey, err := gonostr.PubKeyFromHexCheap(root)
		if err != nil {
			panic(err)
		}
		return gonostr.Event{PubKey: pubkey, CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(KindPresence), Tags: tags, Content: string(content)}
	}
	context := func(name, about string, event gonostr.Event, display bool, reason string) webPresenceVector {
		return webPresenceVector{Name: name, About: about, Event: event, ReceiptAt: now, ConfiguredRepository: repo, ReadableRoots: []string{root, peer}, VisibleTasks: []string{task}, Display: display, DisplayReason: reason}
	}
	frontier := []string{"1111111111111111111111111111111111111111111111111111111111111111"}
	vectors := []webPresenceVector{
		context("viewing-displays", "Fresh viewing presence for a visible task is displayable.", base(PresenceViewing, task, []string{root, peer}, nil, now-1, now+74), true, "display"),
		context("typing-displays", "Typing takes part in the same canonical contract with a shorter lifetime.", base(PresenceTyping, task, []string{peer, root}, nil, now, now+15), true, "display"),
		context("frontier-valid-not-displayed", "A frontier hint is valid transport but never UI presence.", base(PresenceFrontier, "", []string{root}, frontier, now, now+30), false, "frontier-not-displayable"),
		context("empty-frontier-refused", "Frontier hints require at least one event id.", base(PresenceFrontier, "", []string{root}, nil, now, now+30), false, "malformed"),
		context("viewing-target-required", "Viewing requires a target.", base(PresenceViewing, "", []string{root}, nil, now, now+30), false, "malformed"),
		context("typing-target-required", "Typing requires a target.", base(PresenceTyping, "", []string{root}, nil, now, now+15), false, "malformed"),
		context("recipient-malformed", "Recipients are lowercase public keys.", base(PresenceViewing, task, []string{"not-a-key"}, nil, now, now+30), false, "malformed"),
		context("recipient-duplicate", "Recipients are a set, never duplicate roots.", base(PresenceViewing, task, []string{root, root}, nil, now, now+30), false, "malformed"),
		context("expiry-positive", "The canonical validator refuses a non-positive expiry.", base(PresenceViewing, task, []string{root}, nil, now, 0), false, "malformed"),
		context("tag-equivalence", "Recipient tag order may differ while preserving exact set equivalence.", base(PresenceViewing, task, []string{root, peer}, nil, now, now+30), true, "display"),
	}
	vectors[len(vectors)-1].Event.Tags = gonostr.Tags{{TagSchema, SchemaPresenceV1}, {TagTopic, "manifest:presence"}, {TagOp, string(PresenceViewing)}, {TagAddress, repo}, {TagPubKey, peer}, {TagPubKey, root}}
	mismatch := context("tag-recipient-mismatch", "Relay-indexed recipient tags must exactly equal content.", base(PresenceViewing, task, []string{root, peer}, nil, now, now+30), false, "malformed")
	mismatch.Event.Tags = gonostr.Tags{{TagSchema, SchemaPresenceV1}, {TagTopic, "manifest:presence"}, {TagOp, string(PresenceViewing)}, {TagAddress, repo}, {TagPubKey, root}}
	vectors = append(vectors, mismatch)
	future := context("future-valid-not-displayed", "Canonical validity does not make an event over thirty seconds in the future displayable.", base(PresenceViewing, task, []string{root}, nil, now+31, now+60), false, "created-at-future")
	old := context("old-valid-not-displayed", "Canonical validity does not make an event over two minutes old displayable.", base(PresenceViewing, task, []string{root}, nil, now-121, now-1), false, "created-at-past")
	expired := context("expired-valid-not-displayed", "An expired event remains canonically valid but is never displayed.", base(PresenceViewing, task, []string{root}, nil, now-10, now-1), false, "expired")
	backwards := context("expiry-before-creation-valid-not-displayed", "Display policy requires expiry strictly after creation.", base(PresenceViewing, task, []string{root}, nil, now+10, now+5), false, "expiry-not-after-created-at")
	long := context("long-expiry-valid-not-displayed", "Canonical validity does not make an overlong presence lease displayable.", base(PresenceViewing, task, []string{root}, nil, now, now+121), false, "expiry-too-long")
	wrongScope := context("wrong-scope-valid-not-displayed", "Valid presence for another repository is not displayed.", base(PresenceViewing, task, []string{root}, nil, now, now+30), false, "repository-mismatch")
	otherRepo := "30617:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb:other"
	var body Presence
	_ = json.Unmarshal([]byte(wrongScope.Event.Content), &body)
	body.Scope = otherRepo
	raw, _ := json.Marshal(body)
	wrongScope.Event.Content = string(raw)
	wrongScope.Event.Tags = gonostr.Tags{{TagSchema, SchemaPresenceV1}, {TagTopic, "manifest:presence"}, {TagOp, string(PresenceViewing)}, {TagAddress, otherRepo}, {TagPubKey, root}}
	unreadable := context("unreadable-root-valid-not-displayed", "A signer not resolved to a currently readable root is hidden.", base(PresenceViewing, task, []string{root}, nil, now, now+30), false, "signer-not-readable")
	unreadable.ReadableRoots = []string{peer}
	invisible := context("invisible-target-valid-not-displayed", "Presence for a task outside the qualified visible set is hidden.", base(PresenceViewing, "task-hidden", []string{root}, nil, now, now+30), false, "target-not-visible")
	missingSelf := context("recipient-root-required-for-display", "Canonical validity permits transport recipients, but display requires the active root exactly once.", base(PresenceViewing, task, []string{peer}, nil, now, now+30), false, "active-root-not-recipient")
	return append(vectors, future, old, expired, backwards, long, wrongScope, unreadable, invisible, missingSelf)
}
