/**
 * The browser port of the Go burnup/burndown derivation
 * (internal/analytics/burnup.go): one cycle sampled at each bucket boundary,
 * with scope and completed scope read from the derived state at that instant.
 *
 * There is deliberately no window parameter. The window is the cycle's OWN
 * signed start and end dates resolved in its OWN signed time zone, so the
 * derivation is a pure function of the corpus and the coordinate, never of
 * the wall clock — and the browser has to resolve the zone itself rather than
 * be handed the instants.
 *
 * The browser derives from its own projections at its own qualified frontier.
 * A facts digest computed here agrees with a CLI derivation only when the two
 * workspaces stand at an EQUAL frontier; at different frontiers they
 * legitimately differ, and that is the evidence frontier doing its job.
 */
import { KIND_OPERATION } from '../protocol/coordinates'
import { frontierDigest, validateOperationEvent } from '../protocol/validate'
import { encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonValue } from '../wire/types'
import { currentRevision, entityRevisions, entityText } from './entities'
import {
  SERIES_BUCKETS,
  bucketGrid,
  cycleBoundaryInstant,
  deriveTimeline,
  sortedUnique,
  stateAt,
  taskEventsByTask,
  type SeriesBucket,
} from './timeline'

/** The same bound the Go derivation refuses past. */
export const MAX_SERIES_TASKS = 20_000

export interface BurnupRequest {
  readonly repository: string
  readonly cycle: string
  readonly bucket: SeriesBucket
}

export interface BurnupTaskFact {
  task_id: string
  member_at_end: boolean
  final_category?: string
  estimate_points?: number
  deleted?: boolean
  archived?: boolean
  frontier_digest: string
}

export interface BurnupBucket {
  from: number
  to: number
  scope_tasks: number
  scope_estimated: number
  scope_points: number
  completed_tasks: number
  completed_points: number
  remaining_tasks: number
  remaining_points: number
  member_task_ids?: string[]
  completed_task_ids?: string[]
}

export interface BurnupFacts {
  schema: 'manifest.analytics-burnup.v1'
  repository: string
  cycle: string
  cycle_event_id: string
  time_zone: string
  start_date: string
  end_date: string
  window_from: number
  window_to: number
  bucket: SeriesBucket
  completeness: 'complete' | 'bounded_incomplete'
  completeness_reasons?: string[]
  task_facts?: BurnupTaskFact[]
  buckets: BurnupBucket[]
  evidence_frontier?: string[]
  evidence_frontier_digest: string
  facts_digest: string
}

function factJson(fact: BurnupTaskFact): JsonValue {
  const out: Record<string, JsonValue> = { task_id: fact.task_id, member_at_end: fact.member_at_end }
  if (fact.final_category !== undefined && fact.final_category !== '') out.final_category = fact.final_category
  if (fact.estimate_points !== undefined) out.estimate_points = fact.estimate_points
  if (fact.deleted === true) out.deleted = true
  if (fact.archived === true) out.archived = true
  out.frontier_digest = fact.frontier_digest
  return out
}

function bucketJson(bucket: BurnupBucket): JsonValue {
  const out: Record<string, JsonValue> = {
    from: bucket.from, to: bucket.to,
    scope_tasks: bucket.scope_tasks, scope_estimated: bucket.scope_estimated, scope_points: bucket.scope_points,
    completed_tasks: bucket.completed_tasks, completed_points: bucket.completed_points,
    remaining_tasks: bucket.remaining_tasks, remaining_points: bucket.remaining_points,
  }
  if (bucket.member_task_ids !== undefined && bucket.member_task_ids.length > 0) {
    out.member_task_ids = [...bucket.member_task_ids]
  }
  if (bucket.completed_task_ids !== undefined && bucket.completed_task_ids.length > 0) {
    out.completed_task_ids = [...bucket.completed_task_ids]
  }
  return out
}

/**
 * The facts digest, byte-identical with Go's: the digest payload is built in
 * the exact field order internal/analytics marshals, with the same
 * nil-versus-empty semantics, and hashed over the same canonical encoding.
 * Completeness and evidence_generation are workspace-local and outside it.
 */
export function burnupFactsDigest(facts: Omit<BurnupFacts, 'facts_digest'>): string {
  const payload: Record<string, JsonValue> = {
    repository: facts.repository, cycle: facts.cycle, cycle_event_id: facts.cycle_event_id,
    window_from: facts.window_from, window_to: facts.window_to, bucket: facts.bucket,
    facts: facts.task_facts === undefined ? null : facts.task_facts.map(factJson),
    buckets: facts.buckets.map(bucketJson),
    frontier: facts.evidence_frontier === undefined ? null : [...facts.evidence_frontier],
  }
  return sha256HexOfString(encodeGoJson(payload))
}

/**
 * Candidate discovery, the same rule the CLI's start-scope replay uses: every
 * task whose signed membership operation ever pointed at this cycle. Whether
 * one counts at a given instant is decided later, by re-deriving the task and
 * reading its signed cycle_id at that instant — the operation only nominates.
 */
function cycleCandidates(events: readonly NostrEvent[], cycle: string): Set<string> {
  const candidates = new Set<string>()
  for (const event of events) {
    if (event.kind !== KIND_OPERATION) continue
    try {
      const operation = validateOperationEvent(event)
      if (operation.op !== 'field/set' && operation.op !== 'field/clear') continue
      if (operation.field !== 'cycle_id') continue
      if ((operation.targets ?? []).length !== 1 || (operation.targets as string[])[0] !== cycle) continue
      if (operation.task_id === undefined || operation.task_id === '') continue
      candidates.add(operation.task_id)
    } catch {
      continue
    }
  }
  return candidates
}

/**
 * Derives one cycle's burnup from a set of signed events — the browser-side
 * equivalent of internal/analytics.DeriveBurnup over one corpus at one
 * frontier. `events` carries both the task operations and the kind-30910
 * entity revisions: the cycle's signed dates come from the corpus too.
 */
export function deriveBurnup(events: readonly NostrEvent[], request: BurnupRequest): BurnupFacts {
  if (request.repository === '' || request.cycle === '') {
    throw new Error('a burnup requires a repository and a cycle coordinate')
  }
  if (!SERIES_BUCKETS.includes(request.bucket)) {
    throw new Error(`"${request.bucket}" is not a v1 bucket width`)
  }

  const cycleRevisions = entityRevisions(events).get(request.cycle) ?? []
  const record = currentRevision(cycleRevisions.filter((revision) => revision.type === 'cycle'))
  if (record === undefined) {
    throw new Error(`cycle ${request.cycle} is not projected in repository ${request.repository}`)
  }
  const timeZone = entityText(record.data, 'time_zone')
  const startDate = entityText(record.data, 'start_date')
  const endDate = entityText(record.data, 'end_date')
  const windowFrom = cycleBoundaryInstant(timeZone, startDate)
  const windowTo = cycleBoundaryInstant(timeZone, endDate)
  if (windowTo <= windowFrom) throw new Error(`cycle ${request.cycle} has an empty window`)

  const grid = bucketGrid(windowFrom, windowTo, request.bucket)
  const buckets: BurnupBucket[] = grid.map((bounds) => ({
    from: bounds.from, to: bounds.to,
    scope_tasks: 0, scope_estimated: 0, scope_points: 0,
    completed_tasks: 0, completed_points: 0,
    remaining_tasks: 0, remaining_points: 0,
  }))
  const memberIds: string[][] = grid.map(() => [])
  const completedIds: string[][] = grid.map(() => [])

  const candidates = cycleCandidates(events, request.cycle)
  if (candidates.size > MAX_SERIES_TASKS) {
    throw new Error(`cycle ${request.cycle} has more than ${MAX_SERIES_TASKS} candidate tasks; a burnup over a prefix would not be the truth`)
  }
  const byTask = taskEventsByTask(events)

  const reasons: string[] = []
  let completeness: BurnupFacts['completeness'] = 'complete'
  const taskFacts: BurnupTaskFact[] = []
  const frontier: string[] = []

  for (const taskId of [...candidates].sort()) {
    const derived = deriveTimeline(taskId, request.repository, byTask.get(taskId) ?? [], windowTo)
    if (derived === undefined) continue
    if (derived.pending) {
      completeness = 'bounded_incomplete'
      reasons.push(`task-replay-pending:${taskId}`)
    }
    const timeline = derived.timeline
    const final = timeline[timeline.length - 1] as NonNullable<typeof timeline[number]>
    const fact: BurnupTaskFact = {
      task_id: taskId,
      member_at_end: final.cycleId === request.cycle && !final.deleted && !final.archived,
      frontier_digest: frontierDigest(derived.frontier),
    }
    if (final.category !== '') fact.final_category = final.category
    if (final.estimate !== undefined) fact.estimate_points = final.estimate
    if (final.deleted) fact.deleted = true
    if (final.archived) fact.archived = true
    taskFacts.push(fact)
    frontier.push(...derived.frontier)

    grid.forEach((bounds, index) => {
      const entry = stateAt(timeline, bounds.to)
      if (entry === undefined || entry.cycleId !== request.cycle || entry.deleted || entry.archived) return
      const bucket = buckets[index] as BurnupBucket
      bucket.scope_tasks += 1
      ;(memberIds[index] as string[]).push(taskId)
      let points = 0
      if (entry.estimate !== undefined) {
        bucket.scope_estimated += 1
        points = entry.estimate
        bucket.scope_points += points
      }
      if (entry.category === 'completed') {
        bucket.completed_tasks += 1
        bucket.completed_points += points
        ;(completedIds[index] as string[]).push(taskId)
      } else {
        bucket.remaining_tasks += 1
        bucket.remaining_points += points
      }
    })
  }
  buckets.forEach((bucket, index) => {
    bucket.member_task_ids = sortedUnique(memberIds[index] as string[])
    bucket.completed_task_ids = sortedUnique(completedIds[index] as string[])
  })
  taskFacts.sort((left, right) => (left.task_id < right.task_id ? -1 : 1))
  frontier.push(record.eventId)

  const evidenceFrontier = sortedUnique(frontier)
  const facts: Omit<BurnupFacts, 'facts_digest'> = {
    schema: 'manifest.analytics-burnup.v1', repository: request.repository, cycle: request.cycle,
    cycle_event_id: record.eventId, time_zone: timeZone, start_date: startDate, end_date: endDate,
    window_from: windowFrom, window_to: windowTo, bucket: request.bucket,
    completeness,
    ...(reasons.length > 0 ? { completeness_reasons: sortedUnique(reasons) as string[] } : {}),
    ...(taskFacts.length > 0 ? { task_facts: taskFacts } : {}),
    buckets,
    ...(evidenceFrontier === undefined ? {} : { evidence_frontier: evidenceFrontier }),
    evidence_frontier_digest: frontierDigest(evidenceFrontier ?? []),
  }
  return { ...facts, facts_digest: burnupFactsDigest(facts) }
}
