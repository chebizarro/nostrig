package protocol

import (
	"encoding/json"
	"errors"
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

func TestTaskArtifactExpiresAtJSONShape(t *testing.T) {
	artifact := TaskArtifact{URL: "https://blossom.example/" + strings.Repeat("a", 64), SHA256: strings.Repeat("a", 64)}
	raw, err := json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "expires_at") {
		t.Fatalf("artifact without expires_at changed encoding: %s", raw)
	}
	expiresAt := int64(1_800_000_000)
	artifact.ExpiresAt = &expiresAt
	raw, err = json.Marshal(artifact)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"expires_at":1800000000`) {
		t.Fatalf("artifact expires_at was not encoded: %s", raw)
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

func TestAttachmentEnvelopeV1ExpiryJSONAndValueEquality(t *testing.T) {
	expiresAt := int64(1_800_000_000)
	envelope := validAttachmentEnvelope(t)
	envelope.ExpiresAt = &expiresAt
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"plaintext_digest":"`+strings.Repeat("c", 64)+`","expires_at":1800000000`) {
		t.Fatalf("attachment envelope JSON omitted or reordered expires_at: %s", raw)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	if len(object) != 7 {
		t.Fatalf("expiring attachment envelope has %d JSON keys, want 7: %s", len(object), raw)
	}
	if err := ValidateAttachmentEnvelopeV1(&envelope); err != nil {
		t.Fatalf("valid expiring attachment envelope refused: %v", err)
	}
	var decoded AttachmentEnvelopeV1
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if envelope == decoded {
		t.Fatal("test invariant: JSON decoding unexpectedly preserved expires_at pointer identity")
	}
	if !envelope.Equal(decoded) {
		t.Fatalf("value-equal envelopes disagreed: original=%#v decoded=%#v", envelope, decoded)
	}

	other := validAttachmentEnvelope(t)
	otherRepository := "30617:" + strings.Repeat("d", 64) + ":attachment-tests"
	mutations := []struct {
		name   string
		mutate func(*AttachmentEnvelopeV1)
	}{
		{name: "schema", mutate: func(value *AttachmentEnvelopeV1) { value.Schema += ".changed" }},
		{name: "repository", mutate: func(value *AttachmentEnvelopeV1) { value.Repository = otherRepository }},
		{name: "id", mutate: func(value *AttachmentEnvelopeV1) { value.ID = strings.Repeat("d", 64) }},
		{name: "team", mutate: func(value *AttachmentEnvelopeV1) { value.Team = other.Team + ":changed" }},
		{name: "epoch", mutate: func(value *AttachmentEnvelopeV1) { value.Epoch++ }},
		{name: "plaintext_digest", mutate: func(value *AttachmentEnvelopeV1) { value.PlaintextDigest = strings.Repeat("d", 64) }},
		{name: "expires_at absent", mutate: func(value *AttachmentEnvelopeV1) { value.ExpiresAt = nil }},
		{name: "expires_at different", mutate: func(value *AttachmentEnvelopeV1) {
			different := int64(1_800_000_001)
			value.ExpiresAt = &different
		}},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			changed := decoded
			mutation.mutate(&changed)
			if envelope.Equal(changed) {
				t.Fatalf("Equal accepted changed %s: %#v", mutation.name, changed)
			}
		})
	}
}

func TestValidateAttachmentExpiryBinding(t *testing.T) {
	one, oneCopy, two := int64(1_800_000_000), int64(1_800_000_000), int64(1_800_000_001)
	cases := []struct {
		name      string
		reference *int64
		envelope  *int64
		wantError bool
	}{
		{name: "both absent"},
		{name: "matching values", reference: &one, envelope: &oneCopy},
		{name: "different values", reference: &one, envelope: &two, wantError: true},
		{name: "reference only", reference: &one, wantError: true},
		{name: "envelope only", envelope: &one, wantError: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			err := ValidateAttachmentExpiryBinding(test.reference, test.envelope)
			if test.wantError && !errors.Is(err, ErrAttachmentExpiryBinding) {
				t.Fatalf("binding error = %v, want ErrAttachmentExpiryBinding", err)
			}
			if !test.wantError && err != nil {
				t.Fatalf("valid binding refused: %v", err)
			}
		})
	}

	envelopeValue := validAttachmentEnvelope(t)
	envelopeValue.ExpiresAt = &oneCopy
	if err := ValidateAttachmentEnvelopeV1Binding(&envelopeValue, &one, envelopeValue.Name); err != nil {
		t.Fatalf("matching combined envelope binding refused: %v", err)
	}
	if err := ValidateAttachmentEnvelopeV1Binding(&envelopeValue, nil, envelopeValue.Name); !errors.Is(err, ErrAttachmentExpiryBinding) {
		t.Fatalf("one-sided combined envelope binding error = %v, want ErrAttachmentExpiryBinding", err)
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
	for _, expiresAt := range []int64{0, -1} {
		envelope := validAttachmentEnvelope(t)
		envelope.ExpiresAt = &expiresAt
		if err := ValidateAttachmentEnvelopeV1(&envelope); !errors.Is(err, ErrAttachmentExpiryBinding) {
			t.Fatalf("expires_at %d error = %v, want ErrAttachmentExpiryBinding", expiresAt, err)
		}
	}
}
