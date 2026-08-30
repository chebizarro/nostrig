package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCanonicalCommentAppendPayloadValidShapes(t *testing.T) {
	parent := strings.Repeat("1", 64)
	stamp := int64(42)
	hash := strings.Repeat("a", 64)
	tests := []struct {
		name     string
		payload  CommentAppendPayload
		parents  []string
		imported *ImportMetadata
		wantFmt  CommentFormat
		wantBody string
	}{
		{name: "comment create defaults plain", payload: CommentAppendPayload{Action: CommentActionCreate, Mode: CommentModeComment, Body: "body"}, wantFmt: CommentFormatPlain, wantBody: "body"},
		{name: "threaded markdown create", payload: CommentAppendPayload{Action: CommentActionCreate, Mode: CommentModeComment, ParentID: parent, Body: "**body**", Format: CommentFormatMarkdown}, parents: []string{parent}, wantFmt: CommentFormatMarkdown, wantBody: "**body**"},
		{name: "note create", payload: CommentAppendPayload{Action: CommentActionCreate, Mode: CommentModeNote, Body: "progress"}, wantFmt: CommentFormatPlain, wantBody: "progress"},
		{name: "comment edit", payload: CommentAppendPayload{Action: CommentActionEdit, Mode: CommentModeComment, CommentID: parent, Body: "edited", Evidence: []TaskArtifact{{URL: "https://example.test/" + hash, SHA256: hash}}}, parents: []string{parent}, wantFmt: CommentFormatPlain, wantBody: "edited"},
		{name: "comment delete", payload: CommentAppendPayload{Action: CommentActionDelete, Mode: CommentModeComment, CommentID: parent}, parents: []string{parent}},
		{name: "import assertions", payload: CommentAppendPayload{Action: CommentActionCreate, Mode: CommentModeComment, Body: "legacy", AssertedAuthor: "Legacy User", AssertedCreatedAt: &stamp}, imported: &ImportMetadata{BatchID: "batch", Source: "cascadia.task-state.v2", SourceID: "legacy-1"}, wantFmt: CommentFormatPlain, wantBody: "legacy"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw, err := json.Marshal(test.payload)
			if err != nil {
				t.Fatal(err)
			}
			operation := &Operation{Domain: DomainComment, Op: OpCommentAppend, Parents: test.parents, Value: raw, Import: test.imported}
			got, canonical, err := CanonicalCommentAppendPayload(operation)
			if err != nil {
				t.Fatal(err)
			}
			if got.Format != test.wantFmt || got.Body != test.wantBody {
				t.Fatalf("payload = %#v", got)
			}
			var roundTrip CommentAppendPayload
			if err := json.Unmarshal(canonical, &roundTrip); err != nil {
				t.Fatal(err)
			}
			if roundTrip.Format != test.wantFmt || roundTrip.Body != test.wantBody {
				t.Fatalf("canonical = %s", canonical)
			}
		})
	}
}

func TestCanonicalCommentAppendPayloadRejectsInvalidShapes(t *testing.T) {
	id := strings.Repeat("1", 64)
	hash := strings.Repeat("a", 64)
	tests := []struct {
		name     string
		value    string
		parents  []string
		imported *ImportMetadata
	}{
		{name: "unknown field", value: `{"action":"create","mode":"comment","body":"x","future":true}`},
		{name: "missing action", value: `{"mode":"comment","body":"x"}`},
		{name: "missing mode", value: `{"action":"create","body":"x"}`},
		{name: "unknown action", value: `{"action":"replace","mode":"comment","body":"x"}`},
		{name: "unknown mode", value: `{"action":"create","mode":"status","body":"x"}`},
		{name: "blank body", value: `{"action":"create","mode":"comment","body":"  "}`},
		{name: "create target", value: `{"action":"create","mode":"comment","comment_id":"` + id + `","body":"x"}`},
		{name: "note parent", value: `{"action":"create","mode":"note","parent_id":"` + id + `","body":"x"}`, parents: []string{id}},
		{name: "edit note", value: `{"action":"edit","mode":"note","comment_id":"` + id + `","body":"x"}`, parents: []string{id}},
		{name: "edit missing target", value: `{"action":"edit","mode":"comment","body":"x"}`},
		{name: "edit indirect target", value: `{"action":"edit","mode":"comment","comment_id":"` + id + `","body":"x"}`},
		{name: "edit parent selector", value: `{"action":"edit","mode":"comment","comment_id":"` + id + `","parent_id":"` + id + `","body":"x"}`, parents: []string{id}},
		{name: "delete note", value: `{"action":"delete","mode":"note","comment_id":"` + id + `"}`, parents: []string{id}},
		{name: "delete body", value: `{"action":"delete","mode":"comment","comment_id":"` + id + `","body":""}`, parents: []string{id}},
		{name: "delete format", value: `{"action":"delete","mode":"comment","comment_id":"` + id + `","format":"plain"}`, parents: []string{id}},
		{name: "invalid format", value: `{"action":"create","mode":"comment","body":"x","format":"html"}`},
		{name: "invalid evidence", value: `{"action":"create","mode":"comment","body":"x","evidence":[{"url":"https://example.test/x","sha256":"bad"}]}`},
		{name: "too much evidence", value: commentPayloadWithEvidence(t, hash, MaxCommentEvidence+1)},
		{name: "native assertion", value: `{"action":"create","mode":"comment","body":"x","asserted_author":"legacy"}`},
		{name: "assertion without source id", value: `{"action":"create","mode":"comment","body":"x","asserted_author":"legacy"}`, imported: &ImportMetadata{BatchID: "batch", Source: "legacy"}},
		{name: "empty asserted author", value: `{"action":"create","mode":"comment","body":"x","asserted_author":""}`, imported: &ImportMetadata{BatchID: "batch", Source: "legacy", SourceID: "one"}},
		{name: "nonpositive asserted time", value: `{"action":"create","mode":"comment","body":"x","asserted_created_at":0}`, imported: &ImportMetadata{BatchID: "batch", Source: "legacy", SourceID: "one"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation := &Operation{Domain: DomainComment, Op: OpCommentAppend, Parents: test.parents, Value: json.RawMessage(test.value), Import: test.imported}
			if _, _, err := CanonicalCommentAppendPayload(operation); err == nil {
				t.Fatalf("invalid payload accepted: %s", test.value)
			}
		})
	}
}

func TestCanonicalCommentAppendPayloadPreservesBodyBytes(t *testing.T) {
	const body = "  leading\ntrailing  "
	raw, _ := json.Marshal(CommentAppendPayload{Action: CommentActionCreate, Mode: CommentModeComment, Body: body})
	payload, _, err := CanonicalCommentAppendPayload(&Operation{Domain: DomainComment, Op: OpCommentAppend, Value: raw})
	if err != nil {
		t.Fatal(err)
	}
	if payload.Body != body {
		t.Fatalf("body = %q, want %q", payload.Body, body)
	}
}

func commentPayloadWithEvidence(t *testing.T, hash string, count int) string {
	t.Helper()
	payload := CommentAppendPayload{Action: CommentActionCreate, Mode: CommentModeComment, Body: "x"}
	for i := 0; i < count; i++ {
		payload.Evidence = append(payload.Evidence, TaskArtifact{URL: "https://example.test/" + hash, SHA256: hash})
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
