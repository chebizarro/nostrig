/**
 * The shared replay machinery every browser analytics derivation stands on:
 * one task's signed operations folded through the certified materializer port
 * into a timeline of derived states, plus the bucket grid and the cycle
 * boundary resolution the sampled derivations index into.
 *
 * This was extracted from series.ts when burnup and project-trend landed
 * (nostrig-3uc). Three derivations sharing one replay is not a tidiness
 * argument: a task that regressed or was deleted has to be counted the same
 * way by all of them, and two copies of a fold are two chances to disagree
 * with the CLI in different directions.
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
import { KIND_OPERATION } from '../protocol/coordinates'
import { validateOperationEvent } from '../protocol/validate'
import type { NostrEvent } from '../wire/nostr-event'

export const SERIES_BUCKETS = ['day', 'week', 'window'] as const
export type SeriesBucket = (typeof SERIES_BUCKETS)[number]

export const BUCKET_WIDTHS: Readonly<Record<SeriesBucket, number>> = { day: 86_400, week: 604_800, window: 0 }
export const MAX_SERIES_BUCKETS = 1_000

export interface BucketBounds {
  readonly from: number
  readonly to: number
}

/** One derived state, at the signed instant of the operation that effected it. */
export interface TimelineEntry {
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

export interface TaskTimeline {
  readonly timeline: readonly TimelineEntry[]
  readonly frontier: readonly string[]
  readonly pending: boolean
}

export function sortedUnique(values: readonly string[]): string[] | undefined {
  if (values.length === 0) return undefined
  return [...new Set(values)].sort()
}

export function bucketGrid(windowFrom: number, windowTo: number, bucket: SeriesBucket): BucketBounds[] {
  const width = BUCKET_WIDTHS[bucket]
  if (width === 0) return [{ from: windowFrom, to: windowTo }]
  const span = windowTo - windowFrom
  const count = Math.ceil(span / width)
  if (count > MAX_SERIES_BUCKETS) {
    throw new Error(`window spans ${count} ${bucket} buckets, more than the ${MAX_SERIES_BUCKETS} one series can carry`)
  }
  const grid: BucketBounds[] = []
  for (let from = windowFrom; from < windowTo; from += width) {
    grid.push({ from, to: Math.min(from + width, windowTo) })
  }
  return grid
}

/** The last timeline entry effected strictly before an instant. */
export function stateAt(timeline: readonly TimelineEntry[], at: number): TimelineEntry | undefined {
  let current: TimelineEntry | undefined
  for (const entry of timeline) {
    if (entry.at >= at) break
    current = entry
  }
  return current
}

/**
 * Resolves a cycle's signed civil date in its signed IANA zone to the instant
 * the CLI resolves it to.
 *
 * A cycle boundary is a working day, not a moment: the signed value is a date
 * and a zone, so the instant has to be computed rather than carried. The
 * two-pass correction converges because the zone offset is itself a function
 * of the instant.
 */
export function cycleBoundaryInstant(timeZone: string, date: string): number {
  if (timeZone === '' || timeZone === 'Local') throw new Error('cycle time_zone must name an IANA zone')
  if (!/^\d{4}-\d{2}-\d{2}$/.test(date)) throw new Error(`cycle date "${date}" must be YYYY-MM-DD`)
  const [year, month, day] = date.split('-').map(Number) as [number, number, number]
  let formatter: Intl.DateTimeFormat
  try {
    formatter = new Intl.DateTimeFormat('en-US', {
      timeZone, year: 'numeric', month: '2-digit', day: '2-digit',
      hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
    })
  } catch {
    throw new Error(`cycle time_zone: unknown time zone ${timeZone}`)
  }
  const wanted = Date.UTC(year, month - 1, day)
  let instant = wanted
  for (let attempt = 0; attempt < 2; attempt += 1) {
    const parts = Object.fromEntries(formatter.formatToParts(instant).map((part) => [part.type, part.value]))
    const represented = Date.UTC(
      Number(parts['year']), Number(parts['month']) - 1, Number(parts['day']),
      Number(parts['hour']), Number(parts['minute']), Number(parts['second']),
    )
    instant = wanted - (represented - instant)
  }
  return Math.floor(instant / 1000)
}

/** Groups signed operation events by the task they materialize. */
export function taskEventsByTask(events: readonly NostrEvent[]): Map<string, NostrEvent[]> {
  const byTask = new Map<string, NostrEvent[]>()
  for (const event of events) {
    if (event.kind !== KIND_OPERATION) continue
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
  return byTask
}

/**
 * Folds one task's operations through the certified materializer port in
 * causal (created_at, event_id) order, capturing the derived state after
 * every applied operation — every instant is the signed created_at of the
 * operation that effected the transition, never arrival order.
 */
export function deriveTimeline(
  taskId: string, repository: string, events: readonly NostrEvent[], cut: number,
): TaskTimeline | undefined {
  const ordered = [...events].sort((left, right) =>
    left.created_at !== right.created_at ? left.created_at - right.created_at : left.id < right.id ? -1 : 1)
  let state: MaterializerState = createMaterializer(
    { repository, task_id: taskId },
    { protocol_version: 'v3', materializer_version: 'analytics-series-v1' },
  )
  const timeline: TimelineEntry[] = []
  for (const event of ordered) {
    if (event.created_at >= cut) continue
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
  return {
    timeline,
    frontier: sortedUnique(materializerFrontier(state)) ?? [],
    pending: pendingOperations(state).length > 0,
  }
}

/** The timeline entry one exact operation effected. */
export function entryByEvent(
  timeline: readonly TimelineEntry[], eventId: string | undefined,
): TimelineEntry | undefined {
  if (eventId === undefined) return undefined
  return timeline.find((entry) => entry.eventId === eventId)
}
