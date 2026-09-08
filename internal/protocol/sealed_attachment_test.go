package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func validAttachmentEnvelope(t *testing.T) AttachmentEnvelopeV1 {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":attachment-tests"
	organization, err := EntityCoordinate(EntityOrganization, owner, repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	team, err := EntityCoordinate(EntityTeam, owner, organization, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	return AttachmentEnvelopeV1{
		Schema: SchemaAttachmentEnvelopeV1, Repository: repository,
		ID: strings.Repeat("b", 64), Team: team, Epoch: 7,
		PlaintextDigest: strings.Repeat("c", 64),
	}
}

func TestAttachmentEnvelopeV1JSONShape(t *testing.T) {
	envelope := validAttachmentEnvelope(t)
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	wantKeys := []string{"schema", "repository", "id", "team", "epoch", "plaintext_digest"}
	if len(object) != len(wantKeys) {
		t.Fatalf("attachment envelope JSON keys = %v, want exactly %v", object, wantKeys)
	}
	for _, key := range wantKeys {
		if _, ok := object[key]; !ok {
			t.Fatalf("attachment envelope JSON is missing %q: %s", key, raw)
		}
	}
	if err := ValidateAttachmentEnvelopeV1(&envelope); err != nil {
		t.Fatalf("valid attachment envelope refused: %v", err)
	}
}

func TestValidateAttachmentEnvelopeV1RejectsMalformedBindings(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*AttachmentEnvelopeV1)
	}{
		{name: "schema", mutate: func(e *AttachmentEnvelopeV1) { e.Schema = "manifest.attachment-envelope.v2" }},
		{name: "repository", mutate: func(e *AttachmentEnvelopeV1) { e.Repository = "not-a-repository" }},
		{name: "id", mutate: func(e *AttachmentEnvelopeV1) { e.ID = strings.Repeat("A", 64) }},
		{name: "team", mutate: func(e *AttachmentEnvelopeV1) { e.Team = "not-a-team" }},
		{name: "epoch", mutate: func(e *AttachmentEnvelopeV1) { e.Epoch = 0 }},
		{name: "plaintext_digest", mutate: func(e *AttachmentEnvelopeV1) { e.PlaintextDigest = strings.Repeat("G", 64) }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			envelope := validAttachmentEnvelope(t)
			test.mutate(&envelope)
			if err := ValidateAttachmentEnvelopeV1(&envelope); err == nil {
				t.Fatalf("malformed %s accepted: %#v", test.name, envelope)
			}
		})
	}
	if err := ValidateAttachmentEnvelopeV1(nil); err == nil {
		t.Fatal("nil attachment envelope accepted")
	}
}
