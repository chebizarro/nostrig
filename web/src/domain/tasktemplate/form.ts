import { compareGoStrings } from '../wire/canonical-json'
import { answersDigest } from './canonical'
import { messageOf } from './identity'
import { formField, templateDigest, validateTemplateFormAnswer } from './template-contract'
import {
  FORM_COMPLETE,
  FORM_INCOMPLETE,
  FORM_INVALID,
  REASON_FORM_CONFORMS,
  REASON_FORM_COORDINATE,
  REASON_FORM_FIELD_INVALID,
  REASON_FORM_MISSING_FIELD,
  REASON_FORM_REVISION_STALE,
  REASON_FORM_REVISION_UNSEEN,
  REASON_FORM_UNKNOWN_FIELD,
  REASON_FORM_UNPINNED,
  REASON_FORM_VARIANT,
  REVISION_INCOMPLETE,
  REVISION_RESOLVED,
  REVISION_UNRESOLVED,
  TEMPLATE_VARIANT_INTAKE_FORM,
  type FormAnswer,
  type FormValidation,
  type IntakeRequestV1,
  type TemplateRevisionResult,
} from './types'

/**
 * Decides whether one signed intake request conforms to the exact form
 * definition it pinned.
 *
 * There is no current-revision fallback anywhere in this function. Validating a
 * request against a revision the requester never read would let a later edit
 * retroactively decide whether already-signed words were well formed -- which is
 * the one property the intake audit trail exists to have.
 *
 * The request's bytes are never touched. Defaults appear only in the derived
 * effective-answer view, labelled as defaults.
 */
export function validateIntakeForm(
  result: TemplateRevisionResult,
  request: IntakeRequestV1,
): FormValidation {
  const stated: FormAnswer[] = (request.form.fields ?? []).map((field) => ({
    key: field.key,
    value: field.value,
  }))
  const templateRef = request.form.template_ref ?? ''
  const templateEventId = request.form.template_event_id ?? ''

  if (templateRef === '') {
    // No definition was named, so no definition can be violated. Saying
    // "complete" here is not a claim the answers are meaningful; it is the
    // accurate statement that nothing constrains them.
    return {
      outcome: FORM_COMPLETE,
      reason: REASON_FORM_UNPINNED,
      effective_answers: stated,
      answers_digest: answersDigest(stated),
    }
  }

  switch (result.status) {
    case REVISION_RESOLVED:
      break
    case REVISION_UNRESOLVED:
      return {
        outcome: FORM_INCOMPLETE,
        reason: REASON_FORM_REVISION_UNSEEN,
        detail: 'the pinned template revision is unavailable; conformance is unproven, never assumed',
        template_coordinate: templateRef,
        template_event_id: templateEventId,
      }
    case REVISION_INCOMPLETE:
      return {
        outcome: FORM_INCOMPLETE,
        reason: REASON_FORM_REVISION_STALE,
        detail: 'the template projection is qualified, so the pinned revision could still be superseded',
        template_coordinate: templateRef,
        template_event_id: templateEventId,
      }
    default:
      return {
        outcome: FORM_INCOMPLETE,
        reason: REASON_FORM_REVISION_UNSEEN,
        detail: 'unknown revision status',
        template_coordinate: templateRef,
        template_event_id: templateEventId,
      }
  }
  if (result.revision === undefined) {
    return {
      outcome: FORM_INCOMPLETE,
      reason: REASON_FORM_REVISION_UNSEEN,
      detail: 'a resolved revision carries no template',
      template_coordinate: templateRef,
      template_event_id: templateEventId,
    }
  }
  const revision = result.revision

  // A resolver that returned some other revision has not answered the question
  // that was asked. That is unproven, not invalid: nothing about the request has
  // been shown to be wrong.
  if (revision.coordinate !== templateRef || revision.event_id !== templateEventId) {
    return {
      outcome: FORM_INCOMPLETE,
      reason: REASON_FORM_COORDINATE,
      detail: 'the supplied revision is not the one the request pinned',
      template_coordinate: templateRef,
      template_event_id: templateEventId,
    }
  }

  const validation: FormValidation = {
    outcome: '',
    template_coordinate: revision.coordinate,
    template_event_id: revision.event_id,
  }
  let digest: string
  try {
    digest = templateDigest(revision.template)
  } catch {
    validation.outcome = FORM_INVALID
    validation.reason = REASON_FORM_VARIANT
    validation.detail = 'the pinned revision is not a valid template'
    return validation
  }
  validation.template_digest = digest

  if (revision.template.variant !== TEMPLATE_VARIANT_INTAKE_FORM || revision.template.intake_form === undefined) {
    validation.outcome = FORM_INVALID
    validation.reason = REASON_FORM_VARIANT
    validation.detail = `the pinned template is a ${revision.template.variant} template, not an intake form`
    return validation
  }
  if (revision.template.repository !== request.repository) {
    validation.outcome = FORM_INVALID
    validation.reason = REASON_FORM_COORDINATE
    validation.detail = 'the pinned form belongs to a different repository'
    return validation
  }

  const definition = revision.template.intake_form
  const answered = new Set<string>()
  for (const field of request.form.fields ?? []) {
    const defined = formField(definition, field.key)
    if (defined === undefined) {
      validation.outcome = FORM_INVALID
      validation.reason = REASON_FORM_UNKNOWN_FIELD
      validation.field_key = field.key
      validation.detail = 'the pinned form defines no field with this key'
      return validation
    }
    try {
      validateTemplateFormAnswer(defined, field.value)
    } catch (error) {
      validation.outcome = FORM_INVALID
      validation.reason = REASON_FORM_FIELD_INVALID
      validation.field_key = field.key
      validation.detail = messageOf(error)
      return validation
    }
    answered.add(field.key)
  }

  const effective = [...stated]
  for (const field of definition.fields ?? []) {
    if (answered.has(field.key)) {
      continue
    }
    if (field.required === true) {
      validation.outcome = FORM_INVALID
      validation.reason = REASON_FORM_MISSING_FIELD
      validation.field_key = field.key
      validation.detail = 'the pinned form requires an answer for this field'
      return validation
    }
    if ((field.default ?? '') !== '') {
      effective.push({ key: field.key, value: field.default as string, defaulted: true })
    }
  }
  effective.sort((left, right) => compareGoStrings(left.key, right.key))

  validation.outcome = FORM_COMPLETE
  validation.reason = REASON_FORM_CONFORMS
  validation.effective_answers = effective
  validation.answers_digest = answersDigest(effective)
  return validation
}
