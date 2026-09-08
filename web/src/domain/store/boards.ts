import { readWorkflowFacts } from '../entities/display-facts'
import { canonicalSavedViewV1, evaluate, type EvaluationResult, type FactSnapshot, type SavedViewV1, type SearchField } from '../savedview'
import type { FreshnessEvidence } from './evidence'
import type { EntityProjection, ManifestDatabase, TaskProjection } from './schema'
import { sortSummaries, toSummary } from './selectors'
import type { BoardModel, BoardModelColumn, BoardTask, QualifiedBoardCount } from '../../worker/messages'

interface BoardGeneration {
  readonly tasks: readonly TaskProjection[]
  readonly entities: readonly EntityProjection[]
}

async function readGeneration(db: ManifestDatabase, repository: string): Promise<BoardGeneration> {
  const transaction = db.transaction(['projection_tasks', 'projection_entities'], 'readonly')
  const [tasks, entities] = await Promise.all([
    transaction.objectStore('projection_tasks').index('by-repository').getAll(repository),
    transaction.objectStore('projection_entities').getAll(),
  ])
  await transaction.done
  return { tasks, entities }
}

function count(value: number, reasons: readonly string[]): QualifiedBoardCount {
  return { value, qualification: reasons.length === 0 ? 'proven' : 'qualified', reasons: [...reasons] }
}

function visible(tasks: readonly TaskProjection[]): TaskProjection[] {
  return tasks.filter((task) => task.state.deleted_at === undefined)
}

function boardTask(task: TaskProjection, evidence: FreshnessEvidence): BoardTask {
  return {
    ...toSummary(task, evidence),
    checkpointEventId: task.sourceEventId,
    baseRevision: task.compatibilityRevision,
  }
}

export function buildWorkflowBoard(
  taskRows: readonly TaskProjection[],
  workflowEntity: EntityProjection,
  evidence: FreshnessEvidence,
): BoardModel | null {
  const workflow = readWorkflowFacts(workflowEntity.data)
  if (workflow.value.states.length === 0) return null
  const tasks = sortSummaries(visible(taskRows).map((task) => boardTask(task, evidence))) as BoardTask[]
  const defined = new Set(workflow.value.states.map((state) => state.id))
  const unresolvedIds = tasks
    .filter((task) => task.workflowStateId === null || !defined.has(task.workflowStateId))
    .map((task) => task.taskId)
  const reasons = [
    ...(evidence.coverage === 'complete' ? [] : [`coverage-${evidence.coverage}`]),
    ...(workflow.complete ? [] : ['workflow-payload-incomplete']),
    ...(unresolvedIds.length === 0 ? [] : ['unresolved-workflow-state']),
  ]
  const columns: BoardModelColumn[] = workflow.value.states.map((state) => {
    const taskIds = tasks.filter((task) => task.workflowStateId === state.id).map((task) => task.taskId)
    return {
      id: state.id, name: state.name, category: state.category, disabled: state.disabled,
      unresolved: false, taskIds, count: count(taskIds.length, reasons),
    }
  })
  if (unresolvedIds.length !== 0) {
    columns.push({
      id: '__unresolved__', name: 'Unresolved', category: null, disabled: true,
      unresolved: true, taskIds: unresolvedIds, count: count(unresolvedIds.length, reasons),
    })
  }
  return {
    kind: 'workflow', name: 'Workflow board', sourceRevision: workflowEntity.sourceEventId,
    columns, tasks, unknownTaskIds: [], truncated: false, count: count(tasks.length, reasons),
    workflowStates: workflow.value.states, evidence,
  }
}

export async function assembleWorkflowBoard(
  db: ManifestDatabase,
  repository: string,
  evidence: FreshnessEvidence,
  visibleTaskIds?: ReadonlySet<string>,
): Promise<BoardModel | null> {
  const generation = await readGeneration(db, repository)
  const tasks = visibleTaskIds === undefined
    ? generation.tasks
    : generation.tasks.filter((task) => visibleTaskIds.has(task.taskId))
  const workflowEntity = generation.entities.find(
    (entity) => entity.type === 'workflow-configuration' && entity.scope === repository,
  )
  return workflowEntity === undefined ? null : buildWorkflowBoard(tasks, workflowEntity, evidence)
}

function tokens(text: string): string[] {
  return [...new Set(text.normalize('NFKC').toLocaleLowerCase('en-US').split(/[^\p{L}\p{N}_-]+/u).filter(Boolean))].sort()
}

function searchFields(task: TaskProjection): SearchField[] {
  const fields = [
    ['title', task.state.title], ['description', task.state.description], ['design', task.state.design], ['notes', task.state.notes],
  ] as const
  return fields.filter((entry): entry is [typeof entry[0], string] => typeof entry[1] === 'string').map(([name, text]) => ({
    name, text, tokens: tokens(text),
  }))
}

/**
 * factSnapshotForDashboards re-exports the board fact snapshot so a dashboard
 * widget's saved-view evaluation and a saved-view board evaluate one view
 * over one rule set — two snapshot builders could disagree about visibility.
 */
export function factSnapshotForDashboards(repository: string, tasks: readonly TaskProjection[], evidence: FreshnessEvidence): FactSnapshot {
  return factSnapshot(repository, tasks, evidence)
}

function factSnapshot(repository: string, tasks: readonly TaskProjection[], evidence: FreshnessEvidence): FactSnapshot {
  const visibleTasks = visible(tasks)
  return {
    repository,
    generation_id: `${repository}|${visibleTasks.map((task) => `${task.taskId}:${task.sourceEventId}:${task.evidence.frontierDigest}`).sort().join('|')}`,
    tasks: visibleTasks.map((task) => {
      const fields = searchFields(task)
      const allTokens = [...new Set(fields.flatMap((field) => field.tokens))].sort()
      return {
        task_id: task.taskId,
        state: task.state,
        document: { fields, unique_terms: allTokens, hashed_terms: [], hashed_stream: '' },
        text_complete: false,
        complete: task.foldSource === 'full-history' && task.foldCompleteness === 'complete',
        ...(task.foldCompleteness === 'complete' ? {} : { incomplete_reason: task.evidence.reason }),
        projection_revision: task.sourceEventId,
        frontier_digest: task.evidence.frontierDigest,
      }
    }),
    projects: { complete: evidence.coverage === 'complete' },
    cycles: { complete: evidence.coverage === 'complete' },
    teams: { complete: evidence.coverage === 'complete' },
    graph: { complete: false, reason: 'relationship graph coverage is not independently proven' },
    ...(evidence.coverage === 'complete' ? {} : { open_gaps: evidence.reasons.map(String) }),
  }
}

export function buildSavedViewBoard(
  view: SavedViewV1,
  viewEventId: string,
  result: EvaluationResult,
  taskRows: readonly TaskProjection[],
  evidence: FreshnessEvidence,
): BoardModel {
  const byId = new Map(visible(taskRows).map((task) => [task.taskId, boardTask(task, evidence)]))
  const orderedIds = [
    ...result.matches.map((match) => match.task_id),
    ...(result.unknown_task_ids ?? []),
  ]
  const tasks = orderedIds.map((id) => byId.get(id)).filter((task): task is BoardTask => task !== undefined)
  const reasons = [
    ...(result.evidence.complete ? [] : result.evidence.incomplete_reasons ?? ['saved-view-incomplete']),
    ...(result.truncated ? ['saved-view-truncated'] : []),
    ...((result.unknown_task_ids?.length ?? 0) === 0 ? [] : ['unknown-membership']),
    ...(evidence.coverage === 'complete' ? [] : [`coverage-${evidence.coverage}`]),
  ]
  const groups = result.groups ?? [{ key: 'Results', task_ids: result.matches.map((match) => match.task_id) }]
  const columns: BoardModelColumn[] = groups.map((group) => ({
    id: group.key, name: group.key, category: null, disabled: false, unresolved: group.missing === true,
    taskIds: [...group.task_ids], count: count(group.task_ids.length, reasons),
  }))
  if ((result.unknown_task_ids?.length ?? 0) !== 0) {
    const taskIds = [...(result.unknown_task_ids ?? [])]
    columns.push({
      id: '__unknown__', name: 'Unknown membership', category: null, disabled: true, unresolved: true,
      taskIds, count: count(taskIds.length, reasons),
    })
  }
  return {
    kind: 'saved-view', name: view.name, sourceRevision: viewEventId, columns, tasks,
    unknownTaskIds: [...(result.unknown_task_ids ?? [])], truncated: result.truncated === true,
    count: count(result.matches.length, reasons), workflowStates: [], evidence,
  }
}

export async function assembleSavedViewBoard(
  db: ManifestDatabase,
  repository: string,
  viewId: string,
  evidence: FreshnessEvidence,
  evaluatedAt: number,
  visibleTaskIds?: ReadonlySet<string>,
): Promise<BoardModel | null> {
  const generation = await readGeneration(db, repository)
  const tasks = visibleTaskIds === undefined
    ? generation.tasks
    : generation.tasks.filter((task) => visibleTaskIds.has(task.taskId))
  const entity = generation.entities.find(
    (candidate) => candidate.type === 'saved-view' && (candidate.coordinate === viewId || candidate.entityId === viewId),
  )
  if (entity === undefined) return null
  const view = canonicalSavedViewV1(JSON.parse(entity.data) as SavedViewV1)
  const result = evaluate({
    view,
    view_event_id: entity.sourceEventId,
    facts: factSnapshot(repository, tasks, evidence),
    evaluated_at: evaluatedAt,
  }, { allow_incomplete: true, limit: 500 })
  return buildSavedViewBoard(view, entity.sourceEventId, result, tasks, evidence)
}
