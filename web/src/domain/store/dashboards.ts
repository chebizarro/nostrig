/**
 * Dashboard reads: signed questions from projection entities, answers derived
 * at render — all inside the Worker, at one qualified frontier per render.
 *
 * The browser derives from ITS OWN projections. A widget's facts digest
 * agrees with a CLI derivation only when the two workspaces stand at an equal
 * frontier; at different frontiers they legitimately differ, and the evidence
 * qualification carried on every render is what makes that visible instead
 * of confusing.
 */
import type {
  DashboardRenderModel,
  DashboardSummary,
  DashboardVelocityPointModel,
  DashboardWidgetModel,
} from '../../worker/messages'
import type { FreshnessEvidence } from './evidence'
import { deriveBurnup } from '../analytics/burnup'
import { deriveProjectTrend } from '../analytics/project-trend'
import { deriveSeries, type SeriesBucket, type SeriesDimension, type SeriesMeasure } from '../analytics/series'
import { validateDashboardData, type DashboardWidget } from '../entities/dashboard-entities'
import { KIND_COLLABORATION_ENTITY, KIND_OPERATION } from '../protocol/coordinates'
import { canonicalSavedViewV1 } from '../savedview/canonical'
import { evaluate } from '../savedview/evaluator'
import type { SavedViewV1 } from '../savedview/types'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonObject, JsonValue } from '../wire/types'
import { factSnapshotForDashboards } from './boards'
import type { EntityProjection, ManifestDatabase, StoredEvent, TaskProjection } from './schema'

/** Lists the dashboard entities this workspace has proven. */
export function buildDashboards(entities: readonly EntityProjection[]): DashboardSummary[] {
  const out: DashboardSummary[] = []
  for (const entity of entities) {
    if (entity.type !== 'dashboard') continue
    let name: string | null = null
    let scope: string | null = null
    let owner: string | null = null
    let widgets = 0
    let deleted = false
    let valid = true
    let policy: string | null = null
    let policyEventId: string | null = null
    try {
      const payload = validateDashboardData(entity.data, entity.scope, entity.entityId).value
      name = payload.name
      scope = payload.scope
      owner = payload.owner
      widgets = payload.widgets?.length ?? 0
      deleted = payload.action === 'delete'
      policy = payload.policy
      policyEventId = payload.policy_event_id
    } catch {
      // A projected entity this validator refuses is shown as invalid rather
      // than hidden: hiding it would make a refusal invisible.
      valid = false
    }
    out.push({
      coordinate: entity.coordinate,
      entityId: entity.entityId,
      eventId: entity.sourceEventId,
      name, scope, owner, widgets, deleted, valid, policy, policyEventId,
    })
  }
  return out.sort((left, right) => (left.entityId < right.entityId ? -1 : 1))
}

interface RenderParams {
  readonly windowFrom?: number
  readonly windowTo?: number
  readonly evaluatedAt: number
}

function readObject(text: string): JsonObject | null {
  try {
    const value = JSON.parse(text) as JsonValue
    if (value === null || typeof value !== 'object' || Array.isArray(value)) return null
    return value as JsonObject
  } catch {
    return null
  }
}

function toNumber(value: JsonValue | undefined): number {
  return typeof value === 'number' ? value : 0
}

function scopeAggregate(value: JsonValue | undefined): { tasks: number; points: number } {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return { tasks: 0, points: 0 }
  }
  const aggregate = value as JsonObject
  return { tasks: toNumber(aggregate['tasks']), points: toNumber(aggregate['points']) }
}

/**
 * The velocity chain from signed close snapshots: closed points are read from
 * the cycle entities' own close_snapshot — signed aggregates, NEVER
 * recomputed. The open tip is counted from the qualified task projections and
 * says so; its live points stay a CLI derivation in v1.
 */
function velocityFromEntities(
  entities: readonly EntityProjection[],
  cycleCoordinate: string,
  taskCounts: ReadonlyMap<string, { total: number; completed: number }>,
): DashboardWidgetModel['velocity'] {
  const cycles = new Map<string, { payload: JsonObject; entity: EntityProjection }>()
  for (const entity of entities) {
    if (entity.type !== 'cycle') continue
    const payload = readObject(entity.data)
    if (payload !== null) cycles.set(entity.coordinate, { payload, entity })
  }
  const entry = cycles.get(cycleCoordinate)
  if (entry === undefined) return { points: [], missing: true }
  // Walk back to the chain root through the predecessor pins, then forward.
  let root = entry
  const seen = new Set<string>([cycleCoordinate])
  for (;;) {
    const predecessor = root.payload['predecessor_cycle']
    if (typeof predecessor !== 'string' || predecessor === '' || seen.has(predecessor)) break
    const previous = cycles.get(predecessor)
    if (previous === undefined) break
    seen.add(predecessor)
    root = previous
  }
  const chain: Array<{ payload: JsonObject; entity: EntityProjection }> = [root]
  const inChain = new Set<string>([root.entity.coordinate])
  for (;;) {
    const tail = (chain[chain.length - 1] as { entity: EntityProjection }).entity.coordinate
    const successor = [...cycles.values()].find((candidate) =>
      candidate.payload['predecessor_cycle'] === tail && !inChain.has(candidate.entity.coordinate))
    if (successor === undefined) break
    inChain.add(successor.entity.coordinate)
    chain.push(successor)
  }
  const points: DashboardVelocityPointModel[] = []
  for (const link of chain) {
    const snapshot = link.payload['close_snapshot']
    const name = typeof link.payload['name'] === 'string' ? (link.payload['name'] as string) : link.entity.entityId
    const sequence = toNumber(link.payload['sequence'])
    if (snapshot !== null && snapshot !== undefined && typeof snapshot === 'object' && !Array.isArray(snapshot)) {
      const closed = snapshot as JsonObject
      points.push({
        coordinate: link.entity.coordinate, name, sequence, closed: true,
        eventId: link.entity.sourceEventId,
        initial: scopeAggregate(closed['initial_scope']),
        completed: scopeAggregate(closed['completed_scope']),
        factsDigest: typeof closed['facts_digest'] === 'string' ? (closed['facts_digest'] as string) : '',
      })
    } else {
      const counts = taskCounts.get(link.entity.coordinate) ?? { total: 0, completed: 0 }
      points.push({
        coordinate: link.entity.coordinate, name, sequence, closed: false,
        eventId: link.entity.sourceEventId,
        initial: { tasks: counts.total, points: 0 },
        completed: { tasks: counts.completed, points: 0 },
        factsDigest: '',
      })
    }
  }
  return { points, missing: false }
}

/**
 * Renders one dashboard: every widget derived inside ONE call over ONE store
 * generation, so the whole rendering stands at one qualified frontier.
 * Refused widgets state themselves and never hide the rest.
 */
export async function assembleDashboardRender(
  db: ManifestDatabase,
  repository: string,
  coordinate: string,
  evidence: FreshnessEvidence,
  params: RenderParams,
): Promise<DashboardRenderModel | null> {
  const transaction = db.transaction(['projection_tasks', 'projection_entities', 'raw_events'], 'readonly')
  const [tasks, entities, rawEvents] = await Promise.all([
    transaction.objectStore('projection_tasks').index('by-repository').getAll(repository),
    transaction.objectStore('projection_entities').getAll(),
    transaction.objectStore('raw_events').getAll(),
  ])
  await transaction.done

  const entity = entities.find(
    (candidate) => candidate.type === 'dashboard' && (candidate.coordinate === coordinate || candidate.entityId === coordinate),
  )
  if (entity === undefined) return null
  let dashboard
  try {
    dashboard = validateDashboardData(entity.data, entity.scope, entity.entityId).value
  } catch (error) {
    return {
      coordinate: entity.coordinate, eventId: entity.sourceEventId,
      name: entity.entityId, deleted: false,
      invalid: (error as Error).message, widgets: [],
    }
  }
  if (dashboard.action === 'delete') {
    return {
      coordinate: entity.coordinate, eventId: entity.sourceEventId,
      name: dashboard.name, deleted: true, widgets: [],
    }
  }

  const asNostrEvent = (event: StoredEvent): NostrEvent => ({
    id: event.id, kind: event.kind, pubkey: event.pubkey, created_at: event.created_at,
    tags: event.tags.map((tag) => [...tag]), content: event.content, sig: event.sig,
  })
  // Every widget derivation reads the same set. The task operations answer
  // the task-shaped questions; the kind-30910 revisions answer the ones that
  // need an entity's own signed history — a cycle's dates, a project's
  // definition at a past instant, a customer's tier at an admission cut. The
  // projection store keeps only the revision in force now, which cannot
  // answer any of the three.
  const derivationEvents: NostrEvent[] = rawEvents
    .filter((event: StoredEvent) => event.kind === KIND_OPERATION || event.kind === KIND_COLLABORATION_ENTITY)
    .map(asNostrEvent)
  const taskCounts = new Map<string, { total: number; completed: number }>()
  for (const task of tasks) {
    const state = task.state
    if (state.cycle_id === undefined || state.deleted_at !== undefined || state.archived_at !== undefined) continue
    const counts = taskCounts.get(state.cycle_id) ?? { total: 0, completed: 0 }
    counts.total += 1
    if (state.status_category === 'completed') counts.completed += 1
    taskCounts.set(state.cycle_id, counts)
  }

  const widgets: DashboardWidgetModel[] = []
  for (const widget of dashboard.widgets ?? []) {
    widgets.push(renderWidget(widget, {
      repository, entities, derivationEvents, taskCounts, tasks, evidence, params,
    }))
  }
  return {
    coordinate: entity.coordinate, eventId: entity.sourceEventId,
    name: dashboard.name, deleted: false, widgets,
  }
}

interface WidgetContext {
  readonly repository: string
  readonly entities: readonly EntityProjection[]
  readonly derivationEvents: readonly NostrEvent[]
  readonly taskCounts: ReadonlyMap<string, { total: number; completed: number }>
  readonly tasks: readonly TaskProjection[]
  readonly evidence: FreshnessEvidence
  readonly params: RenderParams
}

function renderWidget(widget: DashboardWidget, context: WidgetContext): DashboardWidgetModel {
  const base: DashboardWidgetModel = {
    id: widget.id, title: widget.title, chart: widget.chart, kind: widget.question.kind,
    complete: true, reasons: [],
  }
  const refuse = (message: string): DashboardWidgetModel => ({
    ...base, complete: false, reasons: [`widget-refused:${widget.id}`], refused: message,
  })
  switch (widget.question.kind) {
    case 'series': {
      const windowFrom = widget.question.window?.from ?? context.params.windowFrom ?? 0
      const windowTo = widget.question.window?.to ?? context.params.windowTo ?? 0
      if (windowFrom <= 0 || windowTo <= windowFrom) {
        return refuse(`widget "${widget.id}" stores no window; render it with an explicit window override`)
      }
      try {
        // The full derivation set, not just the task operations: a
        // customer_tier question attributes through kind-30910 intake and
        // customer revisions. Handing it only operations would produce a
        // series with no tiers and no complaint (nostrig-50k).
        const series = deriveSeries(context.derivationEvents, {
          repository: context.repository,
          measure: widget.question.measure as SeriesMeasure,
          dimension: widget.question.dimension as SeriesDimension,
          windowFrom, windowTo,
          bucket: (widget.question.bucket ?? 'window') as SeriesBucket,
        })
        return {
          ...base,
          complete: series.completeness === 'complete',
          reasons: series.completeness_reasons ?? [],
          series: {
            windowFrom, windowTo, bucket: series.bucket,
            factsDigest: series.facts_digest, frontierDigest: series.evidence_frontier_digest,
            totals: series.totals.buckets.map((bucket) => ({
              from: bucket.from, to: bucket.to,
              tasks: bucket.aggregate.tasks, points: bucket.aggregate.points,
              samples: bucket.aggregate.samples, sumSeconds: bucket.aggregate.sum_seconds,
              pointsAdded: bucket.aggregate.points_added, pointsRemoved: bucket.aggregate.points_removed,
            })),
            groups: (series.groups ?? []).map((group) => ({
              value: group.value,
              buckets: group.buckets.map((bucket) => ({
                from: bucket.from, to: bucket.to,
                tasks: bucket.aggregate.tasks, points: bucket.aggregate.points,
                samples: bucket.aggregate.samples, sumSeconds: bucket.aggregate.sum_seconds,
                pointsAdded: bucket.aggregate.points_added, pointsRemoved: bucket.aggregate.points_removed,
              })),
            })),
          },
        }
      } catch (error) {
        return refuse((error as Error).message)
      }
    }
    case 'saved-view': {
      const view = context.entities.find(
        (candidate) => candidate.type === 'saved-view' && candidate.coordinate === widget.question.view,
      )
      if (view === undefined) {
        return refuse(`saved view ${widget.question.view ?? ''} is not projected in this workspace`)
      }
      try {
        const payload = canonicalSavedViewV1(JSON.parse(view.data) as SavedViewV1)
        const result = evaluate({
          view: payload, view_event_id: view.sourceEventId,
          facts: factSnapshotForDashboards(context.repository, context.tasks, context.evidence),
          evaluated_at: context.params.evaluatedAt,
        }, { allow_incomplete: true, limit: widget.question.mode === 'list' ? 50 : 0 })
        const unknown = result.unknown_task_ids ?? []
        return {
          ...base,
          complete: unknown.length === 0,
          reasons: unknown.map((taskId) => `view-membership-unsettled:${taskId}`),
          view: {
            eventId: view.sourceEventId,
            mode: widget.question.mode === 'list' ? 'list' : 'count',
            count: result.matches.length,
            rows: widget.question.mode === 'list' ? result.matches.map((match) => match.task_id) : [],
            truncated: result.truncated === true,
          },
        }
      } catch (error) {
        return refuse((error as Error).message)
      }
    }
    case 'velocity-chain': {
      const velocity = velocityFromEntities(context.entities, widget.question.cycle ?? '', context.taskCounts)
      if (velocity === undefined || velocity.missing) {
        return refuse(`cycle ${widget.question.cycle ?? ''} is not projected in this workspace`)
      }
      return { ...base, velocity }
    }
    case 'burnup-cycle': {
      // Ported in nostrig-3uc. The window is the cycle's OWN signed dates in
      // its OWN signed zone, so there is deliberately no window override to
      // apply here.
      try {
        const burnup = deriveBurnup(context.derivationEvents, {
          repository: context.repository,
          cycle: widget.question.cycle ?? '',
          bucket: (widget.question.bucket ?? 'window') as SeriesBucket,
        })
        return {
          ...base,
          complete: burnup.completeness === 'complete',
          reasons: burnup.completeness_reasons ?? [],
          burnup: {
            cycle: burnup.cycle, cycleEventId: burnup.cycle_event_id,
            timeZone: burnup.time_zone, startDate: burnup.start_date, endDate: burnup.end_date,
            windowFrom: burnup.window_from, windowTo: burnup.window_to, bucket: burnup.bucket,
            factsDigest: burnup.facts_digest, frontierDigest: burnup.evidence_frontier_digest,
            buckets: burnup.buckets.map((bucket) => ({
              from: bucket.from, to: bucket.to,
              scopeTasks: bucket.scope_tasks, scopePoints: bucket.scope_points,
              completedTasks: bucket.completed_tasks, completedPoints: bucket.completed_points,
              remainingTasks: bucket.remaining_tasks, remainingPoints: bucket.remaining_points,
            })),
          },
        }
      } catch (error) {
        return refuse((error as Error).message)
      }
    }
    case 'project-trend':
    case 'initiative-trend': {
      const windowFrom = widget.question.window?.from ?? context.params.windowFrom ?? 0
      const windowTo = widget.question.window?.to ?? context.params.windowTo ?? 0
      try {
        const trend = deriveProjectTrend(context.derivationEvents, {
          repository: context.repository,
          root: widget.question.project ?? '',
          bucket: (widget.question.bucket ?? 'window') as SeriesBucket,
          windowFrom, windowTo,
        })
        // The two question kinds are not interchangeable, and the refusals
        // are the coordinator's own words.
        if (widget.question.kind === 'initiative-trend' && trend.variant !== 'initiative') {
          return refuse(`widget "${widget.id}" asks an initiative-trend question about a ${trend.variant}`)
        }
        if (widget.question.kind === 'project-trend' && trend.variant === 'initiative') {
          return refuse(`widget "${widget.id}" asks a project-trend question about an initiative`)
        }
        return {
          ...base,
          complete: trend.completeness === 'complete',
          reasons: trend.completeness_reasons ?? [],
          projectTrend: {
            root: trend.root, rootEventId: trend.root_event_id, variant: trend.variant,
            windowFrom: trend.window_from, windowTo: trend.window_to, bucket: trend.bucket,
            factsDigest: trend.facts_digest, frontierDigest: trend.evidence_frontier_digest,
            samples: trend.samples.map((sample) => ({
              from: sample.from, to: sample.to, present: sample.present,
              totalTasks: sample.tasks.total_count,
              completedTasks: sample.tasks.completed_count,
              deletedTasks: sample.tasks.deleted_count,
              progressPPM: sample.tasks.progress_ppm,
              subprojectTotal: sample.subprojects.total_count,
              subprojectCompleted: sample.subprojects.completed_count,
              subprojectProgressPPM: sample.subprojects.progress_ppm,
              complete: sample.complete, gaps: sample.gaps ?? [],
            })),
            health: (trend.health_points ?? []).map((point) => ({
              at: point.at, health: point.health, narrative: point.narrative ?? '', author: point.author,
            })),
          },
        }
      } catch (error) {
        return refuse((error as Error).message)
      }
    }
    default:
      return refuse(`widget "${widget.id}" question kind "${widget.question.kind}" has no renderer`)
  }
}
