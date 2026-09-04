import { compareGoStrings } from '../wire/canonical-json'
import { assertRepositoryCoordinate } from '../protocol/coordinates'
import { canonicalRecurrenceRequest } from './canonical'
import { digestGoJson, goQuote } from './go'
import { messageOf } from './identity'
import { encodeRecurrenceRequest, encodeRecurrenceResultBody } from './encode'
import { resolveTitle } from './instantiate'
import { canonicalRecurrenceRule, recurrenceOccurrenceKey, recurrenceTaskId } from './recurrence-contract'
import { nextInSeries, resolveSeries, type SeriesPoint } from './series'
import {
  MAX_RECURRENCE_PLAN_OCCURRENCES,
  REASON_FACTS_INVALID,
  REASON_OCCURRENCE_INVALID,
  REASON_SKIP_DISABLED,
  REASON_SKIP_NOT_RECURRING,
  REASON_SKIP_SERIES_EXHAUSTED,
  REASON_TEMPLATE_INVALID,
  REASON_TEMPLATE_SCOPE,
  RECURRENCE_EVALUATOR_REVISION_V1,
  RECURRENCE_MISSED_LATEST_ONLY,
  SCHEMA_TEMPLATE_EVALUATION_V1,
  TEMPLATE_VARIANT_ISSUE,
  refuse,
  type Occurrence,
  type RecurrencePlan,
  type RecurrenceRequest,
  type SkippedTemplate,
} from './types'

/**
 * Computes every occurrence that is due at an explicit UTC instant, in one
 * deterministic order.
 *
 * It is at-least-once by construction and says so. Identity is derived -- the
 * occurrence key is a digest of the template revision, the instant, and the
 * index, and the task ID is derived from the key -- so two runners that evaluate
 * the same facts create the same task rather than two. That is convergence, not
 * exactly-once: nothing here prevents two coordinators from each publishing an
 * operation history for the same task ID, and the materializer, not this
 * function, is what makes them one task.
 *
 * The evaluation instant is a parameter. This module never reads a clock -- not
 * because purity is tidy, but because a rerun, a replay, a second runner, and a
 * relay-direct client have to compute the same plan from the same facts.
 */
export function evaluateRecurrence(request: RecurrenceRequest): RecurrencePlan {
  if (request.repository === '') {
    throw refuse(REASON_FACTS_INVALID, 'a recurrence request must name its repository')
  }
  try {
    assertRepositoryCoordinate(request.repository)
  } catch (error) {
    throw refuse(REASON_FACTS_INVALID, `repository: ${messageOf(error)}`)
  }
  let limit = request.limit ?? 0
  if (limit <= 0 || limit > MAX_RECURRENCE_PLAN_OCCURRENCES) {
    limit = MAX_RECURRENCE_PLAN_OCCURRENCES
  }

  const canonical = canonicalRecurrenceRequest(request)

  // Prior instances are keyed on (template coordinate, occurrence instant)
  // rather than on the occurrence key. A template edit republishes the same
  // schedule under a new event ID, which changes every key; keying on the key
  // alone would make one harmless edit re-create every occurrence the old
  // revision already produced.
  const existing = new Set<string>(
    (canonical.prior ?? []).map((prior) => priorKey(prior.template_coordinate, prior.occurrence_utc)),
  )

  let occurrences: Occurrence[] = []
  let skipped: SkippedTemplate[] = []
  let truncated = false

  for (const candidate of canonical.templates ?? []) {
    const template = candidate.template
    if (
      template.variant !== TEMPLATE_VARIANT_ISSUE ||
      template.issue === undefined ||
      template.issue.recurrence === undefined
    ) {
      skipped.push({
        coordinate: candidate.coordinate,
        event_id: candidate.event_id,
        reason: REASON_SKIP_NOT_RECURRING,
      })
      continue
    }
    if (template.repository !== canonical.repository) {
      throw refuse(
        REASON_TEMPLATE_SCOPE,
        `template ${goQuote(candidate.coordinate)} is not anchored in repository ${canonical.repository}`,
      )
    }
    const schedule = template.issue.recurrence
    if (!schedule.enabled) {
      skipped.push({
        coordinate: candidate.coordinate,
        event_id: candidate.event_id,
        reason: REASON_SKIP_DISABLED,
      })
      continue
    }
    let rule: string
    try {
      rule = canonicalRecurrenceRule(schedule)
    } catch (error) {
      throw refuse(
        REASON_TEMPLATE_INVALID,
        `template ${goQuote(candidate.coordinate)} recurrence: ${messageOf(error)}`,
      )
    }
    const series = resolveSeries(schedule)

    let due: SeriesPoint[] = []
    for (const point of series) {
      if (point.utc > canonical.at) {
        break
      }
      if (point.utc < candidate.created_at) {
        continue
      }
      if (existing.has(priorKey(candidate.coordinate, point.utc))) {
        continue
      }
      due.push(point)
    }
    if (due.length === 0) {
      const last = series[series.length - 1]
      if (series.length === 0 || (last as SeriesPoint).utc <= canonical.at) {
        skipped.push({
          coordinate: candidate.coordinate,
          event_id: candidate.event_id,
          reason: REASON_SKIP_SERIES_EXHAUSTED,
        })
      }
      continue
    }
    if (schedule.missed === RECURRENCE_MISSED_LATEST_ONLY) {
      // Whether an unrun nightly job is seven pieces of work or one is the
      // team's decision, recorded in signed state -- not the worker's.
      due = due.slice(due.length - 1)
    }
    if (due.length > limit) {
      due = due.slice(0, limit)
      truncated = true
    }

    for (const point of due) {
      let key: string
      try {
        key = recurrenceOccurrenceKey(candidate.coordinate, candidate.event_id, point.utc, point.index)
      } catch (error) {
        throw refuse(REASON_OCCURRENCE_INVALID, messageOf(error))
      }
      let taskId: string
      try {
        taskId = recurrenceTaskId(key)
      } catch (error) {
        throw refuse(REASON_OCCURRENCE_INVALID, messageOf(error))
      }
      const context = { utc: point.utc, local: point.local, index: point.index, key }
      const title = resolveTitle(template.issue.title_pattern, undefined, context)
      const occurrence: Occurrence = {
        template_coordinate: candidate.coordinate,
        template_event_id: candidate.event_id,
        occurrence_utc: point.utc,
        occurrence_local: point.local,
        index: point.index,
        occurrence_key: key,
        task_id: taskId,
        title,
        recurrence_rule: rule,
      }
      const next = nextInSeries(series, point.utc)
      if (next !== undefined) {
        occurrence.next_occurrence = next
      }
      occurrences.push(occurrence)
    }
  }

  // One total order, chosen so that a catch-up run replays history forwards and
  // two runners that produced the same set produce the same list.
  occurrences.sort((left, right) => {
    if (left.occurrence_utc !== right.occurrence_utc) {
      return left.occurrence_utc - right.occurrence_utc
    }
    return compareGoStrings(left.occurrence_key, right.occurrence_key)
  })
  if (occurrences.length > limit) {
    occurrences = occurrences.slice(0, limit)
    truncated = true
  }
  skipped.sort((left, right) => compareGoStrings(left.coordinate, right.coordinate))

  const plan: RecurrencePlan = {
    evidence: {
      schema: SCHEMA_TEMPLATE_EVALUATION_V1,
      repository: canonical.repository,
      evaluator_revision: RECURRENCE_EVALUATOR_REVISION_V1,
      evaluated_at: canonical.at,
      template_count: (canonical.templates ?? []).length,
      occurrence_count: occurrences.length,
      input_digest: '',
      result_digest: '',
    },
  }
  if (occurrences.length > 0) {
    plan.occurrences = occurrences
  }
  if (skipped.length > 0) {
    plan.skipped = skipped
  }

  if (truncated) {
    // The cap is on the plan rather than on the schedule, so the remainder stays
    // due: the next run picks up where this one stopped, and the plan says so.
    plan.evidence.truncated = true
  }
  plan.evidence.input_digest = digestGoJson(encodeRecurrenceRequest(canonical))
  plan.evidence.result_digest = digestGoJson(encodeRecurrenceResultBody(plan))
  return plan
}

/** The Go key exactly: a NUL cannot appear in either component; a space could. */
function priorKey(coordinate: string, occurrenceUtc: number): string {
  return `${coordinate}\u0000${occurrenceUtc}`
}
