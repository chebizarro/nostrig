/**
 * The browser port of the Go analytics series derivation
 * (internal/analytics): the same closed measure/dimension vocabulary, the
 * same instant semantics, and byte-identical facts digests over the same
 * corpus.
 *
 * The browser derives from ITS OWN projections at its own qualified frontier.
 * A facts digest computed here agrees with a CLI derivation only when the two
 * workspaces stand at an EQUAL frontier — the same retained signed events.
 * Two workspaces at different frontiers legitimately derive different
 * digests; that is the evidence frontier doing its job, not a port defect.
 * (docs/designs/analytics-rollout.md states this boundary.)
 *
 * The customer_tier dimension was a stated CLI-only boundary in v1 and is no
 * longer one (nostrig-50k). It attributes through applied triage/accept
 * decisions at each intake's admission cut, exactly as the customer report
 * does, from the intake and customer revisions the corpus carries as signed
 * events.
 */
import { frontierDigest } from '../protocol/validate'
import { deriveTierAttributions, type TierAttribution } from './customer-tier'
import { encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonValue } from '../wire/types'
import {
  BUCKET_WIDTHS,
  SERIES_BUCKETS,
  bucketGrid,
  deriveTimeline,
  entryByEvent,
  sortedUnique,
  stateAt,
  taskEventsByTask,
  type SeriesBucket,
  type TimelineEntry,
} from './timeline'

export { SERIES_BUCKETS, type SeriesBucket }

export const SERIES_MEASURES = ['cycle_time', 'lead_time', 'points', 'scope_change', 'throughput', 'wip'] as const
export type SeriesMeasure = (typeof SERIES_MEASURES)[number]

export const SERIES_DIMENSIONS = ['assignee', 'customer_tier', 'cycle', 'project', 'state_category', 'team'] as const
export type SeriesDimension = (typeof SERIES_DIMENSIONS)[number]

export interface SeriesRequest {
  readonly repository: string
  readonly measure: SeriesMeasure
  readonly dimension: SeriesDimension
  readonly windowFrom: number
  readonly windowTo: number
  readonly bucket: SeriesBucket
}

export interface TaskFact {
  task_id: string
  created_at: number
  created_event_id: string
  first_started_at?: number
  first_started_event_id?: string
  last_completed_at?: number
  last_completed_event_id?: string
  completions?: number
  final_category?: string
  deleted?: boolean
  archived?: boolean
  estimate_points?: number
  estimate_at_completion?: number
  frontier_digest: string
}

export interface BucketAggregate {
  tasks: number
  estimated_tasks: number
  points: number
  samples: number
  sum_seconds: number
  points_added: number
  points_removed: number
}

export interface BucketFact {
  from: number
  to: number
  task_ids?: string[]
  aggregate: BucketAggregate
}

export interface GroupSeries {
  value: string
  buckets: BucketFact[]
  aggregate: BucketAggregate
}

export interface SeriesFacts {
  schema: 'manifest.analytics-series.v1'
  repository: string
  measure: SeriesMeasure
  dimension: SeriesDimension
  window_from: number
  window_to: number
  bucket: SeriesBucket
  completeness: 'complete' | 'bounded_incomplete'
  completeness_reasons?: string[]
  task_facts?: TaskFact[]
  groups?: GroupSeries[]
  totals: GroupSeries
  evidence_frontier?: string[]
  evidence_frontier_digest: string
  facts_digest: string
}

interface Sample {
  readonly taskId: string
  readonly bucket: number
  readonly values: readonly string[]
  readonly aggregate: BucketAggregate
}

const emptyAggregate = (): BucketAggregate => ({
  tasks: 0, estimated_tasks: 0, points: 0, samples: 0, sum_seconds: 0, points_added: 0, points_removed: 0,
})

function mergeAggregate(into: BucketAggregate, from: BucketAggregate): void {
  into.tasks += from.tasks
  into.estimated_tasks += from.estimated_tasks
  into.points += from.points
  into.samples += from.samples
  into.sum_seconds += from.sum_seconds
  into.points_added += from.points_added
  into.points_removed += from.points_removed
}

function bucketIndex(request: SeriesRequest, at: number): number {
  if (at < request.windowFrom || at >= request.windowTo) return -1
  const width = BUCKET_WIDTHS[request.bucket]
  if (width === 0) return 0
  return Math.floor((at - request.windowFrom) / width)
}

interface TaskDerivation {
  readonly fact: TaskFact
  readonly timeline: readonly TimelineEntry[]
  readonly frontier: readonly string[]
  readonly pending: boolean
}

/**
 * One task's series facts, built from the shared replay: the timeline itself
 * is derived once, in timeline.ts, so burnup and the project trend count the
 * same history this does.
 */
function deriveTask(taskId: string, repository: string, events: readonly NostrEvent[], windowTo: number): TaskDerivation | undefined {
  const derived = deriveTimeline(taskId, repository, events, windowTo)
  if (derived === undefined) return undefined
  const timeline = derived.timeline
  const created = timeline[0] as TimelineEntry
  const final = timeline[timeline.length - 1] as TimelineEntry
  const fact: TaskFact = {
    task_id: taskId, created_at: created.at, created_event_id: created.eventId,
    frontier_digest: '',
  }
  let previous = ''
  let completions = 0
  for (const entry of timeline) {
    if (entry.category === 'started' && previous !== 'started' && fact.first_started_at === undefined) {
      fact.first_started_at = entry.at
      fact.first_started_event_id = entry.eventId
    }
    if (entry.category === 'completed' && previous !== 'completed') {
      completions += 1
      fact.last_completed_at = entry.at
      fact.last_completed_event_id = entry.eventId
      fact.estimate_at_completion = entry.estimate
    }
    previous = entry.category
  }
  if (completions > 0) fact.completions = completions
  if (final.category !== '') fact.final_category = final.category
  if (final.deleted) fact.deleted = true
  if (final.archived) fact.archived = true
  if (final.estimate !== undefined) fact.estimate_points = final.estimate
  fact.frontier_digest = frontierDigest(derived.frontier)
  return { fact, timeline, frontier: derived.frontier, pending: derived.pending }
}

function completedAtCut(fact: TaskFact): boolean {
  return fact.final_category === 'completed' && fact.deleted !== true && fact.archived !== true &&
    (fact.last_completed_at ?? 0) > 0
}

function dimensionValues(
  dimension: SeriesDimension, entry: TimelineEntry | undefined, tier: string,
): readonly string[] {
  if (entry === undefined) return []
  switch (dimension) {
    case 'team': return [entry.team]
    case 'project': return [...entry.projects]
    case 'cycle': return [entry.cycleId]
    case 'state_category': return [entry.category]
    case 'assignee': return [entry.assignee]
    // The tier is a property of the TASK's attribution, not of the timeline
    // entry: it is read once at the intake's admission cut and does not move
    // with the task's own state.
    case 'customer_tier': return [tier]
  }
}

function estimateDelta(before: number | undefined, after: number | undefined): { added: number; removed: number } {
  const from = before ?? 0
  const to = after ?? 0
  if (to > from) return { added: to - from, removed: 0 }
  if (from > to) return { added: 0, removed: from - to }
  return { added: 0, removed: 0 }
}

function measureSamples(request: SeriesRequest, gridLength: number, derivation: TaskDerivation, tier: string): Sample[] {
  const { fact, timeline } = derivation
  const out: Sample[] = []
  const completionEntry = entryByEvent(timeline, fact.last_completed_event_id)
  const instantSample = (at: number, aggregate: BucketAggregate): void => {
    const bucket = bucketIndex(request, at)
    if (bucket < 0) return
    out.push({ taskId: fact.task_id, bucket, values: dimensionValues(request.dimension, completionEntry, tier), aggregate })
  }
  switch (request.measure) {
    case 'throughput': {
      if (!completedAtCut(fact)) return out
      const aggregate = emptyAggregate()
      aggregate.tasks = 1
      if (fact.estimate_at_completion !== undefined) aggregate.estimated_tasks = 1
      instantSample(fact.last_completed_at as number, aggregate)
      return out
    }
    case 'points': {
      if (!completedAtCut(fact)) return out
      const aggregate = emptyAggregate()
      aggregate.tasks = 1
      if (fact.estimate_at_completion !== undefined) {
        aggregate.estimated_tasks = 1
        aggregate.points = fact.estimate_at_completion
      }
      instantSample(fact.last_completed_at as number, aggregate)
      return out
    }
    case 'cycle_time': {
      if (!completedAtCut(fact) || fact.first_started_at === undefined ||
        (fact.last_completed_at as number) < fact.first_started_at) return out
      const aggregate = emptyAggregate()
      aggregate.samples = 1
      aggregate.sum_seconds = (fact.last_completed_at as number) - fact.first_started_at
      instantSample(fact.last_completed_at as number, aggregate)
      return out
    }
    case 'lead_time': {
      if (!completedAtCut(fact) || (fact.last_completed_at as number) < fact.created_at) return out
      const aggregate = emptyAggregate()
      aggregate.samples = 1
      aggregate.sum_seconds = (fact.last_completed_at as number) - fact.created_at
      instantSample(fact.last_completed_at as number, aggregate)
      return out
    }
    case 'wip': {
      const width = BUCKET_WIDTHS[request.bucket]
      for (let index = 0; index < gridLength; index += 1) {
        const boundary = width === 0 ? request.windowTo : Math.min(request.windowFrom + (index + 1) * width, request.windowTo)
        const entry = stateAt(timeline, boundary)
        if (entry === undefined || entry.category !== 'started' || entry.deleted || entry.archived) continue
        const aggregate = emptyAggregate()
        aggregate.tasks = 1
        if (entry.estimate !== undefined) {
          aggregate.estimated_tasks = 1
          aggregate.points = entry.estimate
        }
        out.push({ taskId: fact.task_id, bucket: index, values: dimensionValues(request.dimension, entry, tier), aggregate })
      }
      return out
    }
    case 'scope_change': {
      if (fact.deleted === true) return out
      const perBucket = new Map<number, { aggregate: BucketAggregate; values: readonly string[] }>()
      let previous: number | undefined
      for (const entry of timeline) {
        const { added, removed } = estimateDelta(previous, entry.estimate)
        previous = entry.estimate
        if (added === 0 && removed === 0) continue
        const bucket = bucketIndex(request, entry.at)
        if (bucket < 0) continue
        let slot = perBucket.get(bucket)
        if (slot === undefined) {
          const aggregate = emptyAggregate()
          aggregate.tasks = 1
          slot = { aggregate, values: [] }
          perBucket.set(bucket, slot)
        }
        slot.aggregate.points_added += added
        slot.aggregate.points_removed += removed
        slot.values = dimensionValues(request.dimension, entry, tier)
      }
      for (const bucket of [...perBucket.keys()].sort((a, b) => a - b)) {
        const slot = perBucket.get(bucket) as { aggregate: BucketAggregate; values: readonly string[] }
        out.push({ taskId: fact.task_id, bucket, values: slot.values, aggregate: slot.aggregate })
      }
      return out
    }
  }
}

/** Marshals one aggregate in Go struct field order. */
function aggregateJson(aggregate: BucketAggregate): JsonValue {
  return {
    tasks: aggregate.tasks, estimated_tasks: aggregate.estimated_tasks, points: aggregate.points,
    samples: aggregate.samples, sum_seconds: aggregate.sum_seconds,
    points_added: aggregate.points_added, points_removed: aggregate.points_removed,
  }
}

function bucketJson(bucket: BucketFact): JsonValue {
  const out: Record<string, JsonValue> = { from: bucket.from, to: bucket.to }
  if (bucket.task_ids !== undefined && bucket.task_ids.length > 0) out.task_ids = [...bucket.task_ids]
  out.aggregate = aggregateJson(bucket.aggregate)
  return out
}

function groupJson(group: GroupSeries): JsonValue {
  return { value: group.value, buckets: group.buckets.map(bucketJson), aggregate: aggregateJson(group.aggregate) }
}

function factJson(fact: TaskFact): JsonValue {
  const out: Record<string, JsonValue> = {
    task_id: fact.task_id, created_at: fact.created_at, created_event_id: fact.created_event_id,
  }
  if (fact.first_started_at !== undefined) out.first_started_at = fact.first_started_at
  if (fact.first_started_event_id !== undefined) out.first_started_event_id = fact.first_started_event_id
  if (fact.last_completed_at !== undefined) out.last_completed_at = fact.last_completed_at
  if (fact.last_completed_event_id !== undefined) out.last_completed_event_id = fact.last_completed_event_id
  if (fact.completions !== undefined && fact.completions !== 0) out.completions = fact.completions
  if (fact.final_category !== undefined && fact.final_category !== '') out.final_category = fact.final_category
  if (fact.deleted === true) out.deleted = true
  if (fact.archived === true) out.archived = true
  if (fact.estimate_points !== undefined) out.estimate_points = fact.estimate_points
  if (fact.estimate_at_completion !== undefined) out.estimate_at_completion = fact.estimate_at_completion
  out.frontier_digest = fact.frontier_digest
  return out
}

/**
 * The facts digest, byte-identical with Go's: the digest payload is built in
 * the exact field order internal/analytics marshals, with the same
 * nil-versus-empty semantics, and hashed over the same canonical encoding.
 */
export function seriesFactsDigest(series: Omit<SeriesFacts, 'facts_digest'>): string {
  const payload: Record<string, JsonValue> = {
    repository: series.repository, measure: series.measure, dimension: series.dimension,
    window_from: series.window_from, window_to: series.window_to, bucket: series.bucket,
    facts: series.task_facts === undefined ? null : series.task_facts.map(factJson),
    groups: series.groups === undefined ? null : series.groups.map(groupJson),
    totals: groupJson(series.totals),
    frontier: series.evidence_frontier === undefined ? null : [...series.evidence_frontier],
  }
  return sha256HexOfString(encodeGoJson(payload))
}

/**
 * Derives one series from a set of signed task operations — the browser-side
 * equivalent of internal/analytics.Derive over one corpus at one frontier.
 */
export function deriveSeries(events: readonly NostrEvent[], request: SeriesRequest): SeriesFacts {
  if (!SERIES_MEASURES.includes(request.measure)) {
    throw new Error(`"${request.measure}" is not a v1 analytics measure; the vocabulary is closed and an extension is a new schema name`)
  }
  if (!SERIES_DIMENSIONS.includes(request.dimension)) {
    throw new Error(`"${request.dimension}" is not a v1 analytics dimension; the vocabulary is closed and an extension is a new schema name`)
  }
  if (request.windowFrom <= 0 || request.windowTo <= request.windowFrom) {
    throw new Error('an analytics series requires a from..to window')
  }
  const grid = bucketGrid(request.windowFrom, request.windowTo, request.bucket)

  const byTask = taskEventsByTask(events)
  const tiers = request.dimension === 'customer_tier'
    ? deriveTierAttributions(events, request.repository, request.windowTo)
    : new Map<string, TierAttribution>()

  const reasons: string[] = []
  let completeness: SeriesFacts['completeness'] = 'complete'
  const facts: TaskFact[] = []
  const samples: Sample[] = []
  const frontier: string[] = []
  for (const taskId of [...byTask.keys()].sort()) {
    const derivation = deriveTask(taskId, request.repository, byTask.get(taskId) as NostrEvent[], request.windowTo)
    if (derivation === undefined) continue
    if (derivation.pending) {
      completeness = 'bounded_incomplete'
      reasons.push(`task-replay-pending:${taskId}`)
    }
    facts.push(derivation.fact)
    frontier.push(...derivation.frontier)
    const attribution = tiers.get(taskId)
    // The attribution's own evidence joins the frontier only when the
    // question asked for it, so a team series never cites intake events it
    // did not read.
    if (request.dimension === 'customer_tier' && attribution !== undefined && attribution.tier !== '') {
      frontier.push(...attribution.evidence)
    }
    samples.push(...measureSamples(request, grid.length, derivation, attribution?.tier ?? ''))
  }
  facts.sort((left, right) => (left.task_id < right.task_id ? -1 : 1))

  const newGroup = (value: string): GroupSeries => ({
    value,
    buckets: grid.map((bucket) => ({ from: bucket.from, to: bucket.to, aggregate: emptyAggregate() })),
    aggregate: emptyAggregate(),
  })
  const totals = newGroup('')
  const byValue = new Map<string, GroupSeries>()
  const apply = (group: GroupSeries, sample: Sample): void => {
    const bucket = group.buckets[sample.bucket] as BucketFact
    bucket.task_ids = [...(bucket.task_ids ?? []), sample.taskId]
    mergeAggregate(bucket.aggregate, sample.aggregate)
    mergeAggregate(group.aggregate, sample.aggregate)
  }
  for (const sample of samples) {
    if (sample.bucket < 0 || sample.bucket >= grid.length) continue
    apply(totals, sample)
    for (const value of sortedUnique(sample.values) ?? []) {
      if (value === '') continue
      let group = byValue.get(value)
      if (group === undefined) {
        group = newGroup(value)
        byValue.set(value, group)
      }
      apply(group, sample)
    }
  }
  const finish = (group: GroupSeries): void => {
    for (const bucket of group.buckets) {
      bucket.task_ids = bucket.task_ids === undefined ? undefined : sortedUnique(bucket.task_ids)
    }
  }
  finish(totals)
  const groups = [...byValue.keys()].sort().map((value) => {
    const group = byValue.get(value) as GroupSeries
    finish(group)
    return group
  })

  const evidenceFrontier = sortedUnique(frontier)
  const series: Omit<SeriesFacts, 'facts_digest'> = {
    schema: 'manifest.analytics-series.v1', repository: request.repository,
    measure: request.measure, dimension: request.dimension,
    window_from: request.windowFrom, window_to: request.windowTo, bucket: request.bucket,
    completeness,
    ...(reasons.length > 0 ? { completeness_reasons: sortedUnique(reasons) as string[] } : {}),
    ...(facts.length > 0 ? { task_facts: facts } : {}),
    ...(groups.length > 0 ? { groups } : {}),
    totals,
    ...(evidenceFrontier === undefined ? {} : { evidence_frontier: evidenceFrontier }),
    evidence_frontier_digest: frontierDigest(evidenceFrontier ?? []),
  }
  return { ...series, facts_digest: seriesFactsDigest(series) }
}
