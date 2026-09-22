/**
 * The browser port of the Go project/initiative trend derivation
 * (internal/analytics/projecttrend.go): the roadmap graph reduced at explicit
 * sampled instants and rolled up by the same rules the CLI uses.
 *
 * NO FORECASTING IN V1. Every number here is a derivation from retained
 * signed history at explicit sampled instants. Projection forward — burn-down
 * forecasts, completion-date estimates, a trend line extrapolated past the
 * last signed instant — rests on assumptions signed history cannot supply, so
 * it is an extension under a new schema name that states them, never a
 * rendering choice made here. Health is a series of discrete signed readings:
 * the value between two readings is UNKNOWN, not interpolated.
 *
 * One schema serves both variants. An initiative differs from a project only
 * in what the roadmap graph nests beneath it, never in the shape of a sample.
 */
import { KIND_OPERATION } from '../protocol/coordinates'
import { decodeOperationEnvelope } from '../protocol/operation-envelope'
import { frontierDigest } from '../protocol/validate'
import { encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import { firstTagValue, type NostrEvent } from '../wire/nostr-event'
import type { JsonObject, JsonValue } from '../wire/types'
import {
  currentRevision, entityRevisions, entityStrings, entityText, revisionAt, type EntityRevision,
} from './entities'
import {
  buildGraph, computeRollup, gapStrings,
  type GraphProject, type GraphTaskMembership, type ProjectRollupPolicy,
  type ProjectVariant, type SubprojectRollup, type TaskRollup,
} from './project-graph'
import {
  SERIES_BUCKETS, bucketGrid, deriveTimeline, sortedUnique, stateAt, taskEventsByTask, type SeriesBucket,
} from './timeline'

/** The same bound the Go derivation refuses past. */
export const MAX_TREND_HEALTH_POINTS = 10_000

export interface ProjectTrendRequest {
  readonly repository: string
  /** A project-family coordinate, or a project ID unique in the repository. */
  readonly root: string
  readonly bucket: SeriesBucket
  readonly windowFrom?: number
  readonly windowTo?: number
}

export interface ProjectHealthPoint {
  at: number
  event_id: string
  health: string
  narrative?: string
  project_event_id: string
  author: string
}

export interface ProjectTrendSample {
  from: number
  to: number
  present: boolean
  tasks: TaskRollup
  subprojects: SubprojectRollup
  included_task_ids?: string[]
  included_projects?: string[]
  gaps?: string[]
  complete: boolean
}

export interface ProjectTrend {
  schema: 'manifest.analytics-project-trend.v1'
  repository: string
  root: string
  root_event_id: string
  variant: ProjectVariant
  window_from: number
  window_to: number
  bucket: SeriesBucket
  completeness: 'complete' | 'bounded_incomplete'
  completeness_reasons?: string[]
  samples: ProjectTrendSample[]
  health_points?: ProjectHealthPoint[]
  evidence_frontier?: string[]
  evidence_frontier_digest: string
  facts_digest: string
}

function sampleJson(sample: ProjectTrendSample): JsonValue {
  const out: Record<string, JsonValue> = {
    from: sample.from, to: sample.to, present: sample.present,
    tasks: sample.tasks as unknown as JsonValue,
    subprojects: sample.subprojects as unknown as JsonValue,
  }
  if (sample.included_task_ids !== undefined && sample.included_task_ids.length > 0) {
    out.included_task_ids = [...sample.included_task_ids]
  }
  if (sample.included_projects !== undefined && sample.included_projects.length > 0) {
    out.included_projects = [...sample.included_projects]
  }
  if (sample.gaps !== undefined && sample.gaps.length > 0) out.gaps = [...sample.gaps]
  out.complete = sample.complete
  return out
}

function healthJson(point: ProjectHealthPoint): JsonValue {
  const out: Record<string, JsonValue> = { at: point.at, event_id: point.event_id, health: point.health }
  if (point.narrative !== undefined && point.narrative !== '') out.narrative = point.narrative
  out.project_event_id = point.project_event_id
  out.author = point.author
  return out
}

/**
 * The facts digest, byte-identical with Go's. Workspace-local statements —
 * relay coverage, this projection's settledness — are OUTSIDE it, while the
 * per-sample gaps are INSIDE: any honest deriver of the same corpus reduces
 * the same graph and declares the same gaps.
 */
export function projectTrendFactsDigest(trend: Omit<ProjectTrend, 'facts_digest'>): string {
  const payload: Record<string, JsonValue> = {
    repository: trend.repository, root: trend.root, root_event_id: trend.root_event_id, variant: trend.variant,
    window_from: trend.window_from, window_to: trend.window_to, bucket: trend.bucket,
    samples: trend.samples.map(sampleJson),
    health: trend.health_points === undefined ? null : trend.health_points.map(healthJson),
    frontier: trend.evidence_frontier === undefined ? null : [...trend.evidence_frontier],
  }
  return sha256HexOfString(encodeGoJson(payload))
}

function rollupPolicy(data: JsonObject): ProjectRollupPolicy {
  const raw = data['rollup_policy']
  const policy = raw !== null && typeof raw === 'object' && !Array.isArray(raw) ? raw as JsonObject : {}
  const mode = typeof policy['subprojects'] === 'string' ? policy['subprojects'] as string : 'none'
  return {
    include_tasks: policy['include_tasks'] === true,
    subprojects: (mode === 'direct' || mode === 'recursive' ? mode : 'none'),
    ...(policy['include_archived_subprojects'] === true ? { include_archived_subprojects: true } : {}),
  }
}

function graphProject(revision: EntityRevision): GraphProject {
  const variant = entityText(revision.data, 'variant')
  return {
    coordinate: entityText(revision.data, 'project_coordinate') === ''
      ? revision.coordinate : entityText(revision.data, 'project_coordinate'),
    variant: (variant === 'initiative' || variant === 'milestone' ? variant : 'project'),
    repository: entityText(revision.data, 'repository'),
    status: entityText(revision.data, 'status'),
    parent: entityText(revision.data, 'parent'),
    dependsOn: entityStrings(revision.data, 'depends_on'),
    archived: revision.data['archived_at'] !== undefined && revision.data['archived_at'] !== null,
    rollupPolicy: rollupPolicy(revision.data),
    eventId: revision.eventId,
    completeness: 'complete',
    reason: '',
  }
}

/** Resolves the root as an exact coordinate first, then as a unique project ID. */
function resolveRoot(
  byCoordinate: Map<string, EntityRevision[]>, requested: string,
): { coordinate: string; revisions: EntityRevision[] } {
  const exact = byCoordinate.get(requested)
  if (exact !== undefined) return { coordinate: requested, revisions: exact }
  const matches: Array<{ coordinate: string; revisions: EntityRevision[] }> = []
  for (const [coordinate, revisions] of byCoordinate) {
    const current = currentRevision(revisions)
    if (current !== undefined && entityText(current.data, 'id') === requested) matches.push({ coordinate, revisions })
  }
  if (matches.length === 1) return matches[0] as { coordinate: string; revisions: EntityRevision[] }
  if (matches.length === 0) {
    throw new Error(`no project or initiative with id "${requested}" is projected in this repository`)
  }
  throw new Error(`id "${requested}" names ${matches.length} projects; use the exact coordinate`)
}

/**
 * The retained health appends for one project.
 *
 * Health is a signed operation family the TASK materializer does not
 * materialize, so it is decoded through the shared envelope decoder rather
 * than through validateOperationEvent — the same discipline
 * validateTriageDecisionEvent uses, and for the same reason: widening the task
 * materializer's operation vocabulary to read a neighbouring family would be
 * a much larger claim than this needs.
 *
 * Every retained append is listed, not only the fold's winner. That mirrors
 * Go's ListProjectHealthUpdates, which filters on neither disposition nor
 * causality: the trend renders the stream as discrete signed readings.
 */
function healthPoints(events: readonly NostrEvent[], root: string, cut: number): ProjectHealthPoint[] {
  const points: ProjectHealthPoint[] = []
  for (const event of events) {
    if (event.kind !== KIND_OPERATION) continue
    if (event.created_at >= cut) continue
    if (firstTagValue(event, 'o') !== 'project-health/append') continue
    let envelope
    try {
      envelope = decodeOperationEnvelope(event.content)
    } catch {
      continue
    }
    if (envelope.schema !== 'manifest.operation.v1') continue
    if (envelope.domain !== 'project-health' || envelope.op !== 'project-health/append') continue
    if (firstTagValue(event, 't') !== 'manifest:project-health') continue
    if ((envelope.targets ?? []).length !== 1 || (envelope.targets as string[])[0] !== root) continue
    const value = envelope.value
    if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) continue
    const payload = JSON.parse(encodeGoJson(value)) as JsonObject
    if (entityText(payload, 'schema') !== 'manifest.project-health-append.v1') continue
    points.push({
      at: event.created_at, event_id: event.id,
      health: entityText(payload, 'health'),
      ...(entityText(payload, 'narrative') === '' ? {} : { narrative: entityText(payload, 'narrative') }),
      project_event_id: entityText(payload, 'project_event_id'),
      author: event.pubkey,
    })
  }
  points.sort((left, right) =>
    left.at !== right.at ? left.at - right.at : left.event_id < right.event_id ? -1 : 1)
  return points
}

/**
 * Derives one project or initiative trend from a set of signed events — the
 * browser-side equivalent of internal/analytics.DeriveProjectTrend over one
 * corpus at one frontier.
 */
export function deriveProjectTrend(events: readonly NostrEvent[], request: ProjectTrendRequest): ProjectTrend {
  if (request.repository === '' || request.root === '') {
    throw new Error('a project trend requires a repository and a root project or initiative')
  }
  if (!SERIES_BUCKETS.includes(request.bucket)) {
    throw new Error(`"${request.bucket}" is not a v1 bucket width`)
  }
  const windowFromRequested = request.windowFrom ?? 0
  const windowToRequested = request.windowTo ?? 0
  if (windowToRequested !== 0 && windowToRequested <= windowFromRequested) {
    throw new Error('window end must be after its start')
  }

  const revisions = entityRevisions(events)
  const projectRevisions = new Map<string, EntityRevision[]>()
  for (const [coordinate, list] of revisions) {
    const family = list.filter((revision) => revision.type === 'project' || revision.type === 'initiative')
    if (family.length > 0) projectRevisions.set(coordinate, family)
  }
  const root = resolveRoot(projectRevisions, request.root)
  const rootCurrent = currentRevision(root.revisions) as EntityRevision
  const rootVariant = graphProject(rootCurrent).variant

  // A cut of Infinity mirrors Go's math.MaxInt64: with no explicit window end,
  // every retained instant participates and the window is derived from them.
  const cut = windowToRequested === 0 ? Number.POSITIVE_INFINITY : windowToRequested

  const reasons: string[] = []
  let completeness: ProjectTrend['completeness'] = 'complete'
  const frontier: string[] = []

  const health = healthPoints(events, root.coordinate, cut)
  if (health.length > MAX_TREND_HEALTH_POINTS) {
    throw new Error(`project ${root.coordinate} holds more than ${MAX_TREND_HEALTH_POINTS} health updates; a history over a prefix would not be the truth`)
  }
  for (const point of health) frontier.push(point.event_id)

  const byTask = taskEventsByTask(events)
  const timelines: Array<{ taskId: string; timeline: ReturnType<typeof deriveTimeline> }> = []
  let maxInstant = 0
  for (const taskId of [...byTask.keys()].sort()) {
    const derived = deriveTimeline(taskId, request.repository, byTask.get(taskId) as NostrEvent[], cut)
    if (derived === undefined) continue
    if (derived.pending) {
      completeness = 'bounded_incomplete'
      reasons.push(`task-replay-pending:${taskId}`)
    }
    timelines.push({ taskId, timeline: derived })
    frontier.push(...derived.frontier)
    const last = derived.timeline[derived.timeline.length - 1]
    if (last !== undefined && last.at > maxInstant) maxInstant = last.at
  }

  const rootRevisions = root.revisions
  if (rootRevisions.length === 0) throw new Error(`project ${root.coordinate} has no retained revisions`)
  for (const list of projectRevisions.values()) {
    for (const revision of list) {
      if (revision.createdAt < cut) {
        frontier.push(revision.eventId)
        if (revision.createdAt > maxInstant) maxInstant = revision.createdAt
      }
    }
  }
  for (const point of health) if (point.at > maxInstant) maxInstant = point.at

  // The window: explicit, or derived from the corpus. The derived start is
  // the root's own root-revision instant; the derived end is one second past
  // the last signed instant consulted — so the derivation never reads a clock.
  const windowFrom = windowFromRequested === 0 ? (rootRevisions[0] as EntityRevision).createdAt : windowFromRequested
  const windowTo = windowToRequested === 0 ? maxInstant + 1 : windowToRequested
  if (windowTo <= windowFrom) throw new Error(`project ${root.coordinate} trend window is empty`)
  const grid = bucketGrid(windowFrom, windowTo, request.bucket)

  const coordinatesInOrder = [...projectRevisions.keys()].sort()
  const samples: ProjectTrendSample[] = []
  for (const bounds of grid) {
    const at = bounds.to
    const projects: GraphProject[] = []
    for (const coordinate of coordinatesInOrder) {
      const revision = revisionAt(projectRevisions.get(coordinate) as EntityRevision[], at)
      if (revision === undefined) continue
      projects.push(graphProject(revision))
    }
    const tasks: GraphTaskMembership[] = []
    for (const entry of timelines) {
      const state = stateAt((entry.timeline as NonNullable<typeof entry.timeline>).timeline, at)
      if (state === undefined || state.projects.length === 0) continue
      tasks.push({
        task: {
          task_id: entry.taskId, status_category: state.category,
          deleted: state.deleted, archived: state.archived,
          completeness: (entry.timeline as NonNullable<typeof entry.timeline>).pending ? 'bounded_incomplete' : 'complete',
        },
        projects: sortedUnique(state.projects) ?? [],
      })
    }
    const rollup = computeRollup(buildGraph({ repository: request.repository, projects, tasks }), root.coordinate)
    const gaps = gapStrings(rollup.gaps)
    const present = revisionAt(rootRevisions, at) !== undefined
    samples.push({
      from: bounds.from, to: bounds.to, present,
      tasks: rollup.tasks, subprojects: rollup.subprojects,
      ...(rollup.includedTaskIds.length > 0 ? { included_task_ids: rollup.includedTaskIds } : {}),
      ...(rollup.includedProjects.length > 0 ? { included_projects: rollup.includedProjects } : {}),
      ...(gaps.length > 0 ? { gaps } : {}),
      complete: present && gaps.length === 0,
    })
  }
  frontier.push(rootCurrent.eventId)

  const evidenceFrontier = sortedUnique(frontier)
  const trend: Omit<ProjectTrend, 'facts_digest'> = {
    schema: 'manifest.analytics-project-trend.v1', repository: request.repository,
    root: root.coordinate, root_event_id: rootCurrent.eventId, variant: rootVariant,
    window_from: windowFrom, window_to: windowTo, bucket: request.bucket,
    completeness,
    ...(reasons.length > 0 ? { completeness_reasons: sortedUnique(reasons) as string[] } : {}),
    samples,
    ...(health.length > 0 ? { health_points: health } : {}),
    ...(evidenceFrontier === undefined ? {} : { evidence_frontier: evidenceFrontier }),
    evidence_frontier_digest: frontierDigest(evidenceFrontier ?? []),
  }
  return { ...trend, facts_digest: projectTrendFactsDigest(trend) }
}
