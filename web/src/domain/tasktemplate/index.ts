/**
 * Task templates, intake-form conformance, and recurrence, in the browser.
 *
 * This is a pure peer of `internal/tasktemplate`: it imports the wire codec, the
 * coordinate grammar, and nothing else. No store, no relay, no clock. That is
 * the whole point -- a template is signed state a relay-direct client must be
 * able to act on for itself, so "what does this template produce", "is this
 * request well formed", and "what is due right now" are answered here rather
 * than asked of a coordinator, and every answer is certified byte-for-byte
 * against the Go corpus in `internal/tasktemplate/testdata/v1`.
 */
export * from './types'
export { canonicalRecurrenceRequest, recurrenceRequestDigest, buildEvidence, answersDigest } from './canonical'
export {
  instantiateIssue,
  instantiateProject,
  issueReferences,
  projectReferences,
  requireRevision,
  resolveTitle,
} from './instantiate'
export { validateIntakeForm } from './form'
export { evaluateRecurrence } from './recurrence'
export { resolveSeries, nextInSeries, nextOccurrenceAfter, type SeriesPoint } from './series'
export {
  canonicalRecurrenceRule,
  canonicalRecurrenceSchedule,
  parseRecurrenceRule,
  parseRecurrenceTaskId,
  recurrenceLocalDates,
  recurrenceLocation,
  recurrenceOccurrenceKey,
  recurrenceTaskId,
  resolveRecurrenceInstant,
  validateRecurrenceSchedule,
} from './recurrence-contract'
export {
  buildTemplateTaskReference,
  canonicalTemplate,
  expandTemplateTitlePattern,
  formField,
  isRecurringTemplate,
  isTemplateTaskReference,
  parseTemplateTaskReference,
  templateDigest,
  titlePatternUsesOccurrence,
  validateTemplate,
  validateTemplateFormAnswer,
  validateTemplateTitlePattern,
} from './template-contract'
export { parseTemplateCoordinate, templateAnchor, templateDValue, templateScope } from './identity'
export {
  decodeInstantiationFacts,
  decodeIntakeRequest,
  decodeIssueInstantiationInput,
  decodeProjectInstantiationInput,
  decodeRecurrenceRequest,
  decodeTemplate,
  decodeTemplateRevisionResult,
  decodeWorkflowConfiguration,
} from './decode'
export {
  encodeFormValidation,
  encodeIssueInstantiation,
  encodeIssueInstantiationInput,
  encodeProjectInstantiation,
  encodeProjectInstantiationInput,
  encodeRecurrencePlan,
  encodeRecurrenceRequest,
  encodeTemplate,
} from './encode'
