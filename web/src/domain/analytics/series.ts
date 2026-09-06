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
 * The customer_tier dimension is deliberately not derivable here in v1: it
 * needs the intake and customer revision projections, which the browser
 * consumes through a different surface. A customer_tier question is refused
 * with a stated message rather than answered wrongly.
 */
import {
  applyEvent,
  createMaterializer,
  frontier as materializerFrontier,
  materializedTask,
  pendingOperations,
  type MaterializerState,
} from '../materializer'
import type { TaskStateV3 } from '../protocol/task-state'
import { frontierDigest, validateOperationEvent } from '../protocol/validate'
import { encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonValue } from '../wire/types'

export const SERIES_MEASURES = ['cycle_time', 'lead_time', 'points', 'scope_change', 'throughput', 'wip'] as const
export type SeriesMeasure = (typeof SERIES_MEASURES)[number]

export const SERIES_DIMENSIONS = ['assignee', 'customer_tier', 'cycle', 'project', 'state_category', 'team'] as const
export type SeriesDimension = (typeof SERIES_DIMENSIONS)[number]

export const SERIES_BUCKETS = ['day', 'week', 'window'] as const
export type SeriesBucket = (typeof SERIES_BUCKETS)[number]

const BUCKET_WIDTHS: Readonly<Record<SeriesBucket, number>> = { day: 86_400, week: 604_800, window: 0 }
const MAX_SERIES_BUCKETS = 1_000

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

interface TimelineEntry {
  readonly at: number
  readonly eventId: string
  readonly category: string
  readonly deleted: boolean
  readonly archived: boolean
  readonly estimate: number | undefined
  readonly team: string
  readonly cycleId: string
  readonly assignee: string
  readonly projects: readonly string[]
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

function sortedUnique(values: readonly string[]): string[] | undefined {
  if (values.length === 0) return undefined
  const out = [...new Set(values)].sort()
  return out
}

function bucketGrid(windowFrom: number, windowTo: number, bucket: SeriesBucket): Array<{ from: number; to: number }> {
  const width = BUCKET_WIDTHS[bucket]
  if (width === 0) return [{ from: windowFrom, to: windowTo }]
  const span = windowTo - windowFrom
  const count = Math.ceil(span / width)
  if (count > MAX_SERIES_BUCKETS) {
    throw new Error(`window spans ${count} ${bucket} buckets, more than the ${MAX_SERIES_BUCKETS} one series can carry`)
  }
  const grid: Array<{ from: number; to: number }> = []
  for (let from = windowFrom; from < windowTo; from += width) {
    grid.push({ from, to: Math.min(from + width, windowTo) })
  }
  return grid
}

function bucketIndex(request: SeriesRequest, at: number): number {
  if (at < request.windowFrom || at >= request.windowTo) return -1
  const width = BUCKET_WIDTHS[request.bucket]
  if (width === 0) return 0
  return Math.floor((at - request.windowFrom) / width)
}

/** The last timeline entry effected strictly before an instant. */
function stateAt(timeline: readonly TimelineEntry[], at: number): TimelineEntry | undefined {
  let current: TimelineEntry | undefined
  for (const entry of timeline) {
    if (entry.at >= at) break
    current = entry
  }
  return current
}

function entryByEvent(timeline: readonly TimelineEntry[], eventId: string | undefined): TimelineEntry | undefined {
  if (eventId === undefined) return undefined
  return timeline.find((entry) => entry.eventId === eventId)
}

interface TaskDerivation {
  readonly fact: TaskFact
  readonly timeline: readonly TimelineEntry[]
  readonly frontier: readonly string[]
  readonly pending: boolean
}

/**
 * Folds one task's operations through the certified materializer port in
 * causal (created_at, event_id) order, capturing the derived state after
 * every applied operation — every instant is the signed created_at of the
 * operation that effected the transition, never arrival order.
 */
function deriveTask(taskId: string, repository: string, events: readonly NostrEvent[], windowTo: number): TaskDerivation | undefined {
  const ordered = [...events].sort((left, right) =>
    left.created_at !== right.created_at ? left.created_at - right.created_at : left.id < right.id ? -1 : 1)
  let state: MaterializerState = createMaterializer(
    { repository, task_id: taskId },
    { protocol_version: 'v3', materializer_version: 'analytics-series-v1' },
  )
  const timeline: TimelineEntry[] = []
  for (const event of ordered) {
    if (event.created_at >= windowTo) continue
    const applied = applyEvent(state, event, { outcome: 'allow', capabilities: ['mutation', 'protected-transition'] })
    state = applied.state
    if (applied.result.status !== 'applied') continue
    const task: TaskStateV3 = materializedTask(state)
    timeline.push({
      at: event.created_at, eventId: event.id,
      category: task.status_category ?? '',
      deleted: task.deleted_at !== undefined, archived: task.archived_at !== undefined,
      estimate: task.estimate_points,
      team: task.team_id ?? '', cycleId: task.cycle_id ?? '', assignee: task.assignee ?? '',
      projects: task.project_ids ?? [],
    })
  }
  if (timeline.length === 0) return undefined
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
  const taskFrontier = sortedUnique(materializerFrontier(state)) ?? []
  fact.frontier_digest = frontierDigest(taskFrontier)
  return { fact, timeline, frontier: taskFrontier, pending: pendingOperations(state).length > 0 }
}

function completedAtCut(fact: TaskFact): boolean {
  return fact.final_category === 'completed' && fact.deleted !== true && fact.archived !== true &&
    (fact.last_completed_at ?? 0) > 0
}

function dimensionValues(dimension: SeriesDimension, entry: TimelineEntry | undefined): readonly string[] {
  if (entry === undefined) return []
  switch (dimension) {
    case 'team': return [entry.team]
    case 'project': return [...entry.projects]
    case 'cycle': return [entry.cycleId]
    case 'state_category': return [entry.category]
    case 'assignee': return [entry.assignee]
    case 'customer_tier': return []
  }
}

function estimateDelta(before: number | undefined, after: number | undefined): { added: number; removed: number } {
  const from = before ?? 0
  const to = after ?? 0
  if (to > from) return { added: to - from, removed: 0 }
  if (from > to) return { added: 0, removed: from - to }
  return { added: 0, removed: 0 }
}

function measureSamples(request: SeriesRequest, gridLength: number, derivation: TaskDerivation): Sample[] {
  const { fact, timeline } = derivation
  const out: Sample[] = []
  const completionEntry = entryByEvent(timeline, fact.last_completed_event_id)
  const instantSample = (at: number, aggregate: BucketAggregate): void => {
    const bucket = bucketIndex(request, at)
    if (bucket < 0) return
    out.push({ taskId: fact.task_id, bucket, values: dimensionValues(request.dimension, completionEntry), aggregate })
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
        out.push({ taskId: fact.task_id, bucket: index, values: dimensionValues(request.dimension, entry), aggregate })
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
        slot.values = dimensionValues(request.dimension, entry)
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
  if (request.dimension === 'customer_tier') {
    throw new Error('the customer_tier dimension derives in the CLI only in v1; the browser does not hold its attribution evidence')
  }
  if (request.windowFrom <= 0 || request.windowTo <= request.windowFrom) {
    throw new Error('an analytics series requires a from..to window')
  }
  const grid = bucketGrid(request.windowFrom, request.windowTo, request.bucket)

  const byTask = new Map<string, NostrEvent[]>()
  for (const event of events) {
    if (event.kind !== 1900) continue
    let taskId: string
    try {
      const operation = validateOperationEvent(event)
      if (operation.domain !== 'task' && operation.domain !== 'comment' && operation.domain !== 'gate') continue
      if (operation.task_id === undefined || operation.task_id === '') continue
      taskId = operation.task_id
    } catch {
      continue
    }
    const list = byTask.get(taskId)
    if (list === undefined) byTask.set(taskId, [event])
    else list.push(event)
  }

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
    samples.push(...measureSamples(request, grid.length, derivation))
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
