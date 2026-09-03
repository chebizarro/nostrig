package tasktemplate

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// ValidateIntakeForm decides whether one signed intake request conforms to the
// exact form definition it pinned.
//
// This closes the boundary the intake workstream deliberately left open. The
// intake canonicalizer proves the pin is structurally a repository-scoped
// template coordinate with an exact event ID; it cannot prove conformance,
// because that needs a revision it has no way to fetch. Here the revision is
// supplied, and the one rule that matters is that it is the pinned revision:
// there is no current-revision fallback anywhere in this function, because
// validating a request against a template revision the requester never read
// would let a later edit retroactively decide whether already-signed words were
// well formed.
//
// The request's bytes are never touched. Defaults appear only in the derived
// effective-answer view, labelled as defaults.
func ValidateIntakeForm(result TemplateRevisionResult, request protocol.IntakeRequestV1) FormValidation {
	stated := make([]FormAnswer, 0, len(request.Form.Fields))
	for _, field := range request.Form.Fields {
		stated = append(stated, FormAnswer{Key: field.Key, Value: field.Value})
	}

	if request.Form.TemplateRef == "" {
		// No definition was named, so no definition can be violated. Saying
		// "complete" here is not a claim the answers are meaningful; it is the
		// accurate statement that nothing constrains them.
		validation := FormValidation{Outcome: FormComplete, Reason: ReasonFormUnpinned, EffectiveAnswers: stated}
		validation.AnswersDigest, _ = answersDigest(stated)
		return validation
	}

	switch result.Status {
	case RevisionResolved:
	case RevisionUnresolved:
		return FormValidation{Outcome: FormIncomplete, Reason: ReasonFormRevisionUnseen,
			Detail:             "the pinned template revision is unavailable; conformance is unproven, never assumed",
			TemplateCoordinate: request.Form.TemplateRef, TemplateEventID: request.Form.TemplateEventID}
	case RevisionIncomplete:
		return FormValidation{Outcome: FormIncomplete, Reason: ReasonFormRevisionStale,
			Detail:             "the template projection is qualified, so the pinned revision could still be superseded",
			TemplateCoordinate: request.Form.TemplateRef, TemplateEventID: request.Form.TemplateEventID}
	default:
		return FormValidation{Outcome: FormIncomplete, Reason: ReasonFormRevisionUnseen,
			Detail:             "unknown revision status",
			TemplateCoordinate: request.Form.TemplateRef, TemplateEventID: request.Form.TemplateEventID}
	}
	if result.Revision == nil {
		return FormValidation{Outcome: FormIncomplete, Reason: ReasonFormRevisionUnseen,
			Detail:             "a resolved revision carries no template",
			TemplateCoordinate: request.Form.TemplateRef, TemplateEventID: request.Form.TemplateEventID}
	}
	revision := *result.Revision

	// A resolver that returned some other revision has not answered the
	// question that was asked. That is unproven, not invalid: nothing about the
	// request has been shown to be wrong.
	if revision.Coordinate != request.Form.TemplateRef || revision.EventID != request.Form.TemplateEventID {
		return FormValidation{Outcome: FormIncomplete, Reason: ReasonFormCoordinate,
			Detail:             "the supplied revision is not the one the request pinned",
			TemplateCoordinate: request.Form.TemplateRef, TemplateEventID: request.Form.TemplateEventID}
	}

	validation := FormValidation{
		TemplateCoordinate: revision.Coordinate,
		TemplateEventID:    revision.EventID,
	}
	digest, digestErr := protocol.TemplateDigest(revision.Template)
	if digestErr != nil {
		validation.Outcome = FormInvalid
		validation.Reason = ReasonFormVariant
		validation.Detail = "the pinned revision is not a valid template"
		return validation
	}
	validation.TemplateDigest = digest

	if revision.Template.Variant != protocol.TemplateVariantIntakeForm || revision.Template.IntakeForm == nil {
		validation.Outcome = FormInvalid
		validation.Reason = ReasonFormVariant
		validation.Detail = "the pinned template is a " + string(revision.Template.Variant) + " template, not an intake form"
		return validation
	}
	if revision.Template.Repository != request.Repository {
		validation.Outcome = FormInvalid
		validation.Reason = ReasonFormCoordinate
		validation.Detail = "the pinned form belongs to a different repository"
		return validation
	}

	definition := *revision.Template.IntakeForm
	answered := make(map[string]string, len(request.Form.Fields))
	for _, field := range request.Form.Fields {
		definedField, known := definition.FormField(field.Key)
		if !known {
			validation.Outcome = FormInvalid
			validation.Reason = ReasonFormUnknownField
			validation.FieldKey = field.Key
			validation.Detail = "the pinned form defines no field with this key"
			return validation
		}
		if err := protocol.ValidateTemplateFormAnswer(definedField, field.Value); err != nil {
			validation.Outcome = FormInvalid
			validation.Reason = ReasonFormFieldInvalid
			validation.FieldKey = field.Key
			validation.Detail = err.Error()
			return validation
		}
		answered[field.Key] = field.Value
	}

	effective := append([]FormAnswer(nil), stated...)
	for _, field := range definition.Fields {
		if _, present := answered[field.Key]; present {
			continue
		}
		if field.Required {
			validation.Outcome = FormInvalid
			validation.Reason = ReasonFormMissingField
			validation.FieldKey = field.Key
			validation.Detail = "the pinned form requires an answer for this field"
			return validation
		}
		if field.Default != "" {
			effective = append(effective, FormAnswer{Key: field.Key, Value: field.Default, Defaulted: true})
		}
	}
	sort.SliceStable(effective, func(i, j int) bool { return effective[i].Key < effective[j].Key })

	answersHash, hashErr := answersDigest(effective)
	if hashErr != nil {
		validation.Outcome = FormInvalid
		validation.Reason = ReasonFormFieldInvalid
		validation.Detail = hashErr.Error()
		return validation
	}
	validation.Outcome = FormComplete
	validation.Reason = ReasonFormConforms
	validation.EffectiveAnswers = effective
	validation.AnswersDigest = answersHash
	return validation
}
