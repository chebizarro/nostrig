package tasktemplate

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestIntakeFormConformance(t *testing.T) {
	f := newFixture(t)
	definition := f.formTemplate(t, nil)
	resolved := f.revision(t, definition, 1000)

	t.Run("a conforming request is complete and defaults are derived", func(t *testing.T) {
		request := f.intakeRequest(t, nil)
		result := ValidateIntakeForm(resolved, request)
		if result.Outcome != FormComplete || result.Reason != ReasonFormConforms {
			t.Fatalf("outcome = %q/%q", result.Outcome, result.Reason)
		}
		if len(result.EffectiveAnswers) != 2 {
			t.Fatalf("effective answers = %+v", result.EffectiveAnswers)
		}
		if result.EffectiveAnswers[0].Key != "regression" || !result.EffectiveAnswers[0].Defaulted ||
			result.EffectiveAnswers[0].Value != "false" {
			t.Fatalf("the definition default was not derived: %+v", result.EffectiveAnswers[0])
		}
		if result.EffectiveAnswers[1].Key != "severity" || result.EffectiveAnswers[1].Defaulted {
			t.Fatalf("a stated answer must not be marked defaulted: %+v", result.EffectiveAnswers[1])
		}
		// The request's own signed bytes are untouched: the default exists only
		// in the derived view.
		if len(request.Form.Fields) != 1 {
			t.Fatal("validation must not add fields to the signed request")
		}
		if result.AnswersDigest == "" || result.TemplateDigest == "" {
			t.Fatal("a complete conformance result must carry its digests")
		}
	})

	t.Run("an unpinned request violates no definition", func(t *testing.T) {
		request := f.intakeRequest(t, func(r *protocol.IntakeRequestV1) {
			r.Form = protocol.IntakeFormV1{Fields: []protocol.IntakeFormFieldV1{{Key: "note", Value: "hello"}}}
		})
		result := ValidateIntakeForm(TemplateRevisionResult{Status: RevisionUnresolved}, request)
		if result.Outcome != FormComplete || result.Reason != ReasonFormUnpinned {
			t.Fatalf("outcome = %q/%q", result.Outcome, result.Reason)
		}
	})

	incomplete := []struct {
		name     string
		revision TemplateRevisionResult
		reason   string
	}{
		{"unresolved revision", TemplateRevisionResult{Status: RevisionUnresolved, Reason: "not seen"}, ReasonFormRevisionUnseen},
		{"qualified revision", TemplateRevisionResult{Status: RevisionIncomplete, Reason: "pending"}, ReasonFormRevisionStale},
		{"resolved but empty", TemplateRevisionResult{Status: RevisionResolved}, ReasonFormRevisionUnseen},
	}
	for _, testCase := range incomplete {
		t.Run(testCase.name+" is incomplete, never a fallback", func(t *testing.T) {
			result := ValidateIntakeForm(testCase.revision, f.intakeRequest(t, nil))
			if result.Outcome != FormIncomplete || result.Reason != testCase.reason {
				t.Fatalf("outcome = %q/%q, want incomplete/%s", result.Outcome, result.Reason, testCase.reason)
			}
		})
	}

	// The structural proof that no current-revision fallback exists: hand the
	// validator a revision of the same coordinate that would accept the request,
	// but under a different event ID. It must refuse to answer rather than
	// validate against a revision the requester never read.
	t.Run("a different revision of the same coordinate is not a substitute", func(t *testing.T) {
		other := f.revision(t, definition, 2000)
		other.Revision.EventID = "6666666666666666666666666666666666666666666666666666666666666666"
		result := ValidateIntakeForm(other, f.intakeRequest(t, nil))
		if result.Outcome != FormIncomplete || result.Reason != ReasonFormCoordinate {
			t.Fatalf("outcome = %q/%q; validating against another revision would make an edit retroactive",
				result.Outcome, result.Reason)
		}
	})

	invalid := []struct {
		name    string
		mutate  func(*protocol.IntakeRequestV1)
		holder  TemplateRevisionResult
		reason  string
		fieldID string
	}{
		{
			name: "unknown field",
			mutate: func(r *protocol.IntakeRequestV1) {
				r.Form.Fields = append(r.Form.Fields, protocol.IntakeFormFieldV1{Key: "unlisted", Value: "x"})
			},
			holder: resolved, reason: ReasonFormUnknownField, fieldID: "unlisted",
		},
		{
			name: "missing required field",
			mutate: func(r *protocol.IntakeRequestV1) {
				r.Form.Fields = []protocol.IntakeFormFieldV1{{Key: "affected", Value: "3"}}
			},
			holder: resolved, reason: ReasonFormMissingField, fieldID: "severity",
		},
		{
			name: "value outside the enum",
			mutate: func(r *protocol.IntakeRequestV1) {
				r.Form.Fields = []protocol.IntakeFormFieldV1{{Key: "severity", Value: "critical"}}
			},
			holder: resolved, reason: ReasonFormFieldInvalid, fieldID: "severity",
		},
		{
			name: "value of the wrong type",
			mutate: func(r *protocol.IntakeRequestV1) {
				r.Form.Fields = []protocol.IntakeFormFieldV1{
					{Key: "affected", Value: "many"}, {Key: "severity", Value: "high"},
				}
			},
			holder: resolved, reason: ReasonFormFieldInvalid, fieldID: "affected",
		},
		{
			name: "value below its bound",
			mutate: func(r *protocol.IntakeRequestV1) {
				r.Form.Fields = []protocol.IntakeFormFieldV1{
					{Key: "affected", Value: "-1"}, {Key: "severity", Value: "high"},
				}
			},
			holder: resolved, reason: ReasonFormFieldInvalid, fieldID: "affected",
		},
	}
	for _, testCase := range invalid {
		t.Run(testCase.name+" is invalid", func(t *testing.T) {
			request := f.intakeRequest(t, testCase.mutate)
			result := ValidateIntakeForm(testCase.holder, request)
			if result.Outcome != FormInvalid || result.Reason != testCase.reason {
				t.Fatalf("outcome = %q/%q, want invalid/%s", result.Outcome, result.Reason, testCase.reason)
			}
			if result.FieldKey != testCase.fieldID {
				t.Fatalf("field = %q, want %q", result.FieldKey, testCase.fieldID)
			}
		})
	}

	t.Run("a pin that resolves to a non-form template is invalid", func(t *testing.T) {
		// The pin resolved and the revision is simply not a form, which is a
		// settled fact about the request rather than a gap in the reader's
		// evidence.
		issue := f.issueTemplate(t, func(p *protocol.TemplateV1) { p.TemplateID = "bug-report" })
		wrong := f.revision(t, issue, 1000)
		result := ValidateIntakeForm(wrong, f.intakeRequest(t, nil))
		if result.Outcome != FormInvalid || result.Reason != ReasonFormVariant {
			t.Fatalf("outcome = %q/%q", result.Outcome, result.Reason)
		}
	})
}
