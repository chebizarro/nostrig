import { taskIdentity } from '../identity/display-alias'
import {
  readCycleDisplayFacts,
  readProjectDisplayFacts,
  readWorkflowFacts,
} from '../entities/display-facts'
import { STATUS_CATEGORIES } from '../protocol/task-state'
import type { EntityProjection, TaskProjection } from './schema'
import type { FreshnessEvidence, TaskCompleteness } from './evidence'
import type {
  BoardColumn,
  BoardResult,
  ScopeSummary,
  TaskDetail,
  TaskSummary,
} from '../../worker/messages'

/**
 * Pure selectors over the projected state.
 *
 * They are pure and separate from the Worker so the presentation rules that
 * actually matter -- which name a task is shown under, which column it lands in,
 * what happens when the signed configuration has not arrived -- are testable
 * without a relay, a database, or a browser.
 */

function effectiveTaskCompleteness(
  projection: TaskProjection,
  operations: FreshnessEvidence | undefined,
): { completeness: TaskCompleteness; reason: string } {
  if (projection.foldSource !== 'full-history') {
    return { completeness: 'bounded_incomplete', reason: projection.evidence.reason }
  }
  if (operations?.coverage === 'bounded_incomplete') {
    return {
      completeness: 'bounded_incomplete',
      reason: 'the folded state is retained, but current operation coverage has an open gap',
    }
  }
  if (operations?.coverage === 'stale') {
    return { completeness: 'stale', reason: 'the complete operation fold is cached but its coverage is stale' }
  }
  return { completeness: projection.foldCompleteness, reason: projection.evidence.reason }
}

export function toSummary(
  projection: TaskProjection,
  operationEvidence?: FreshnessEvidence,
): TaskSummary {
  const identity = taskIdentity(projection.state)
  const effective = effectiveTaskCompleteness(projection, operationEvidence)
  return {
    taskId: identity.canonicalId,
    displayLabel: identity.displayLabel,
    aliasStanding: identity.standing,
    certifiedAlias: identity.certifiedAlias,
    otherAliases: identity.otherAliases,
    title: projection.state.title,
    status: projection.status,
    statusCategory: projection.statusCategory,
    workflowStateId: projection.state.workflow_state_id ?? null,
    assignee: projection.state.assignee ?? null,
    cycleId: projection.state.cycle_id ?? null,
    projectIds: projection.state.project_ids ?? [],
    updatedAt: projection.state.updated_at ?? null,
    completeness: effective.completeness,
    completenessReason: effective.reason,
    foldSource: projection.foldSource,
    conflictCount: projection.conflicts.length,
    pendingOperationCount: projection.pendingOperations.length,
  }
}

export function toDetail(
  projection: TaskProjection,
  operationEvidence?: FreshnessEvidence,
): TaskDetail {
  return {
    ...toSummary(projection, operationEvidence),
    state: projection.state,
    frontier: projection.evidence.frontier,
    frontierDigest: projection.evidence.frontierDigest,
    compatibilityRevision: projection.compatibilityRevision,
    sourceEventId: projection.sourceEventId,
    sourceCreatedAt: projection.sourceCreatedAt,
    conflicts: projection.conflicts,
    pendingOperations: projection.pendingOperations,
  }
}

/** Canonical-id order. Stable, and independent of relay arrival order. */
export function sortSummaries(summaries: readonly TaskSummary[]): TaskSummary[] {
  return [...summaries].sort((left, right) => (left.taskId < right.taskId ? -1 : left.taskId > right.taskId ? 1 : 0))
}

/**
 * Builds the workflow board.
 *
 * Column order comes from the repository's signed workflow configuration, never
 * from a sort: a workflow is an ordered pipeline, and reordering it here would
 * present a different process than the repository runs. When no configuration
 * has been observed the board falls back to the protocol's closed status
 * category vocabulary and reports that it did, because a made-up pipeline is
 * worse than an admitted one.
 *
 * A task whose workflow state no observed configuration defines is *not* hidden
 * and *not* forced into a column. It is listed as unmapped, because a task that
 * silently vanished from a board is the exact failure a board is supposed to
 * prevent.
 */
export function buildBoard(
  tasks: readonly TaskSummary[],
  workflowEntity: EntityProjection | undefined,
): BoardResult {
  const ordered = sortSummaries(tasks)
  const workflow = workflowEntity === undefined ? null : readWorkflowFacts(workflowEntity.data)
  const usable = workflow !== null && workflow.value.states.length !== 0

  if (!usable) {
    const columns: BoardColumn[] = STATUS_CATEGORIES.map((category) => ({
      id: category,
      name: category,
      category,
      disabled: false,
      taskIds: ordered.filter((task) => task.statusCategory === category).map((task) => task.taskId),
    }))
    const known = new Set<string>(STATUS_CATEGORIES)
    return {
      columnSource: 'status-category-fallback',
      columns,
      unmapped: ordered.filter((task) => !known.has(task.statusCategory)).map((task) => task.taskId),
      tasks: ordered,
    }
  }

  const states = workflow.value.states
  const defined = new Set(states.map((state) => state.id))
  const columns: BoardColumn[] = states.map((state) => ({
    id: state.id,
    name: state.name,
    category: state.category,
    disabled: state.disabled,
    taskIds: ordered.filter((task) => task.workflowStateId === state.id).map((task) => task.taskId),
  }))
  const unmapped = ordered
    .filter((task) => task.workflowStateId === null || !defined.has(task.workflowStateId))
    .map((task) => task.taskId)
  return { columnSource: 'workflow-configuration', columns, unmapped, tasks: ordered }
}

/** The repository's own workflow configuration, if one has been observed. */
export function findRepositoryWorkflow(
  entities: readonly EntityProjection[],
  repository: string,
): EntityProjection | undefined {
  return entities.find(
    (entity) => entity.type === 'workflow-configuration' && entity.scope === repository,
  )
}

export function buildProjects(
  entities: readonly EntityProjection[],
  tasks: readonly TaskSummary[],
): ScopeSummary[] {
  const counts = new Map<string, number>()
  for (const task of tasks) {
    for (const project of task.projectIds) {
      counts.set(project, (counts.get(project) ?? 0) + 1)
    }
  }
  return entities
    .filter((entity) => entity.type === 'project' || entity.type === 'initiative')
    .map((entity) => {
      const facts = readProjectDisplayFacts(entity.data)
      return {
        coordinate: entity.coordinate,
        entityId: entity.entityId,
        name: facts.value.name,
        description: facts.value.description,
        payloadComplete: facts.complete,
        // Membership is the task's own signed state, counted from the tasks
        // actually observed -- never read from the project entity, which does
        // not carry it.
        taskCount: counts.get(entity.entityId) ?? 0,
        extra: {
          variant: facts.value.variant ?? entity.type,
          status: facts.value.status,
          health: facts.value.health,
        },
      }
    })
    .sort((left, right) => (left.entityId < right.entityId ? -1 : 1))
}

export function buildCycles(
  entities: readonly EntityProjection[],
  tasks: readonly TaskSummary[],
): ScopeSummary[] {
  const counts = new Map<string, number>()
  for (const task of tasks) {
    if (task.cycleId !== null) {
      counts.set(task.cycleId, (counts.get(task.cycleId) ?? 0) + 1)
    }
  }
  return entities
    .filter((entity) => entity.type === 'cycle')
    .map((entity) => {
      const facts = readCycleDisplayFacts(entity.data)
      return {
        coordinate: entity.coordinate,
        entityId: entity.entityId,
        name: facts.value.name,
        description: facts.value.description,
        payloadComplete: facts.complete,
        taskCount: counts.get(entity.entityId) ?? 0,
        extra: {
          start_date: facts.value.startDate,
          // Exclusive: a cycle ending 2026-09-14 contains no work dated that day.
          end_date_exclusive: facts.value.endDate,
          time_zone: facts.value.timeZone,
          // The velocity of a CLOSED cycle is its SIGNED close snapshot,
          // read from the entity payload and never recomputed: by now the
          // member tasks have moved on, and a recomputation would answer a
          // different question every time it was asked.
          ...cycleVelocityExtras(entity.data),
        },
      }
    })
    .sort((left, right) => (left.entityId < right.entityId ? -1 : 1))
}

function cycleScopeLabel(value: unknown): string | null {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) return null
  const aggregate = value as Record<string, unknown>
  const tasks = typeof aggregate['tasks'] === 'number' ? aggregate['tasks'] : 0
  const points = typeof aggregate['points'] === 'number' ? aggregate['points'] : 0
  return `${tasks} task(s), ${points} pt`
}

function cycleVelocityExtras(data: string): Record<string, string | null> {
  try {
    const payload = JSON.parse(data) as Record<string, unknown>
    const snapshot = payload['close_snapshot']
    if (snapshot === null || snapshot === undefined || typeof snapshot !== 'object' || Array.isArray(snapshot)) return {}
    const closed = snapshot as Record<string, unknown>
    return {
      velocity_initial_signed: cycleScopeLabel(closed['initial_scope']),
      velocity_completed_signed: cycleScopeLabel(closed['completed_scope']),
      velocity_facts_digest: typeof closed['facts_digest'] === 'string' ? (closed['facts_digest'] as string) : null,
    }
  } catch {
    return {}
  }
}
