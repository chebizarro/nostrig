import { compareGoStrings } from '../wire/canonical-json'
import type { JsonValue } from '../wire/types'
import { digestGoJson, goQuote } from './go'
import { messageOf, parseTemplateCoordinate } from './identity'
import { encodeFormAnswers, encodeRecurrenceRequest } from './encode'
import { templateDigest, validateTemplate } from './template-contract'
import {
  REASON_FACTS_INVALID,
  REASON_TEMPLATE_INVALID,
  SCHEMA_TEMPLATE_EVALUATION_V1,
  refuse,
  type FormAnswer,
  type InstantiationEvidence,
  type PriorInstance,
  type RecurrenceRequest,
  type RecurrenceTemplate,
  type TemplateRevision,
} from './types'

/**
 * Canonical questions and the evidence an answer carries.
 *
 * Canonicalizing a recurrence request rather than demanding canonical input is
 * deliberate, and is the opposite of the rule for signed payloads: a run
 * assembles these facts from whatever order a store returned them in, and the
 * guarantee that matters is that two runners holding the same facts in different
 * orders produce the same plan and the same digest.
 */
export function canonicalRecurrenceRequest(input: RecurrenceRequest): RecurrenceRequest {
  const request: RecurrenceRequest = { ...input }
  if (request.at <= 0) {
    throw refuse(
      REASON_FACTS_INVALID,
      'a recurrence request must name an explicit positive evaluation instant',
    )
  }

  const templates = stableSort(request.templates ?? [], (left, right) =>
    compareGoStrings(left.coordinate, right.coordinate),
  )
  templates.forEach((candidate: RecurrenceTemplate, index: number) => {
    try {
      parseTemplateCoordinate(candidate.coordinate)
    } catch (error) {
      throw refuse(REASON_TEMPLATE_INVALID, `template coordinate: ${messageOf(error)}`)
    }
    if (index > 0 && (templates[index - 1] as RecurrenceTemplate).coordinate === candidate.coordinate) {
      // Two revisions of one coordinate in one run would produce two occurrence
      // series for one template, under two different keys.
      throw refuse(
        REASON_TEMPLATE_INVALID,
        `template ${goQuote(candidate.coordinate)} appears twice; a run considers exactly one revision per coordinate`,
      )
    }
    try {
      validateTemplate(candidate.template)
    } catch (error) {
      throw refuse(
        REASON_TEMPLATE_INVALID,
        `template ${goQuote(candidate.coordinate)}: ${messageOf(error)}`,
      )
    }
  })
  if (templates.length === 0) {
    delete request.templates
  } else {
    request.templates = templates
  }

  const prior = stableSort(request.prior ?? [], (left, right) => {
    if (left.template_coordinate !== right.template_coordinate) {
      return compareGoStrings(left.template_coordinate, right.template_coordinate)
    }
    return left.occurrence_utc - right.occurrence_utc
  })
  prior.forEach((instance: PriorInstance, index: number) => {
    try {
      parseTemplateCoordinate(instance.template_coordinate)
    } catch (error) {
      throw refuse(REASON_FACTS_INVALID, `prior instance coordinate: ${messageOf(error)}`)
    }
    const previous = prior[index - 1]
    if (
      index > 0 &&
      previous !== undefined &&
      previous.template_coordinate === instance.template_coordinate &&
      previous.occurrence_utc === instance.occurrence_utc
    ) {
      throw refuse(
        REASON_FACTS_INVALID,
        `prior instances repeat occurrence ${instance.occurrence_utc} of ${goQuote(instance.template_coordinate)}`,
      )
    }
  })
  if (prior.length === 0) {
    delete request.prior
  } else {
    request.prior = prior
  }
  return request
}

/** The stable identity of one canonical request. */
export function recurrenceRequestDigest(input: RecurrenceRequest): string {
  return digestGoJson(encodeRecurrenceRequest(canonicalRecurrenceRequest(input)))
}

/**
 * Records what an instantiation resolved, against what, and to what, so the
 * answer can be recomputed rather than believed.
 */
export function buildEvidence(
  repository: string,
  revision: TemplateRevision,
  workflowEventId: string,
  input: JsonValue,
  result: JsonValue,
): InstantiationEvidence {
  let digest: string
  try {
    digest = templateDigest(revision.template)
  } catch (error) {
    throw refuse(REASON_TEMPLATE_INVALID, `template digest: ${messageOf(error)}`)
  }
  const evidence: InstantiationEvidence = {
    schema: SCHEMA_TEMPLATE_EVALUATION_V1,
    repository,
    template_coordinate: revision.coordinate,
    template_event_id: revision.event_id,
    template_digest: digest,
    variant: revision.template.variant,
    input_digest: digestGoJson(input),
    result_digest: digestGoJson(result),
  }
  if (workflowEventId !== '') {
    evidence.workflow_event_id = workflowEventId
  }
  return evidence
}

/** The digest of an effective-answer set; an empty set digests `[]`, not `null`. */
export function answersDigest(answers: readonly FormAnswer[]): string {
  return digestGoJson(encodeFormAnswers(answers))
}

/** `sort.SliceStable`: JavaScript's sort is already stable, but say so. */
function stableSort<T>(values: readonly T[], compare: (left: T, right: T) => number): T[] {
  return [...values].sort(compare)
}
