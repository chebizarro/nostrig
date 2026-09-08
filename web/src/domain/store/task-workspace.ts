import {
  foldCheckpointOperations,
  observeMaterializer,
  type AuthorizationDecision,
  type OperationAuthorizationResolver,
} from '../materializer'
import type { Operation } from '../protocol/operation'
import { validateTaskCheckpointEvent } from '../protocol/validate'
import { KIND_OPERATION } from '../protocol/coordinates'
import type { NostrEvent } from '../wire/nostr-event'
import type { FreshnessEvidence } from './evidence'
import { eventFromStored, type ManifestDatabase, type TaskProjection } from './schema'
import { validateMaterializedOperation } from './repository'
import { toDetail } from './selectors'
import type { TaskTimelineEntry, TaskWorkspace, TimelineOutcome } from '../../worker/messages'
import { generateBranchName } from '../automation/naming'

interface GenerationInput {
  readonly projection: TaskProjection
  readonly checkpoint: NostrEvent
  readonly operations: readonly { readonly event: NostrEvent; readonly operation: Operation }[]
}

/** Freeze every input used by a task workspace in one IndexedDB read transaction. */
async function readGeneration(
  db: ManifestDatabase,
  repository: string,
  taskId: string,
): Promise<GenerationInput | null> {
  const transaction = db.transaction(['projection_tasks', 'raw_events'], 'readonly')
  const [projection, storedEvents] = await Promise.all([
    transaction.objectStore('projection_tasks').get([repository, taskId]),
    transaction.objectStore('raw_events').getAll(),
  ])
  await transaction.done
  if (projection === undefined) return null
  const storedCheckpoint = storedEvents.find((event) => event.id === projection.sourceEventId)
  if (storedCheckpoint === undefined) return null
  const checkpoint = eventFromStored(storedCheckpoint)
  const operations: { event: NostrEvent; operation: Operation }[] = []
  for (const stored of storedEvents) {
    if (stored.kind !== KIND_OPERATION) continue
    const event = eventFromStored(stored)
    const admitted = validateMaterializedOperation(event, repository)
    if (admitted.operation?.task_id === taskId) operations.push({ event, operation: admitted.operation })
  }
  operations.sort(compareEvents)
  return { projection, checkpoint, operations }
}

function compareEvents(left: { event: NostrEvent }, right: { event: NostrEvent }): number {
  return left.event.created_at - right.event.created_at ||
    (left.event.id < right.event.id ? -1 : left.event.id > right.event.id ? 1 : 0)
}

function causalReferences(operation: Operation): string[] {
  return [...new Set([
    ...(operation.parents ?? []),
    ...(operation.op === 'set/remove' ? operation.observed_adds ?? [] : []),
  ])].sort()
}

function checkpointPrefix(frontier: readonly string[], operations: readonly { event: NostrEvent; operation: Operation }[]): Set<string> {
  const byId = new Map(operations.map((record) => [record.event.id, record.operation]))
  const prefix = new Set<string>()
  const remaining = [...frontier]
  while (remaining.length !== 0) {
    const eventId = remaining.pop() as string
    if (prefix.has(eventId)) continue
    prefix.add(eventId)
    const operation = byId.get(eventId)
    if (operation !== undefined) remaining.push(...causalReferences(operation))
  }
  return prefix
}

function timelineSummary(operation: Operation, outcome: TimelineOutcome): string {
  const target = operation.field ?? operation.element_id ?? operation.edge_id ?? ''
  const suffix = target === '' ? '' : ` ${target}`
  return `${operation.op}${suffix} — ${outcome.replace('-', ' ')}`
}

/** Stable causal order: parents precede children; concurrent ties use the certified version order. */
export function orderTaskTimeline(entries: readonly TaskTimelineEntry[]): TaskTimelineEntry[] {
  const byId = new Map(entries.map((entry) => [entry.eventId, entry]))
  const indegree = new Map(entries.map((entry) => [entry.eventId, 0]))
  const children = new Map<string, string[]>()
  for (const entry of entries) {
    for (const parent of entry.parents) {
      if (!byId.has(parent)) continue
      indegree.set(entry.eventId, (indegree.get(entry.eventId) ?? 0) + 1)
      children.set(parent, [...(children.get(parent) ?? []), entry.eventId])
    }
  }
  const compare = (left: TaskTimelineEntry, right: TaskTimelineEntry) =>
    left.createdAt - right.createdAt || (left.eventId < right.eventId ? -1 : left.eventId > right.eventId ? 1 : 0)
  const ready = entries.filter((entry) => indegree.get(entry.eventId) === 0).sort(compare)
  const ordered: TaskTimelineEntry[] = []
  while (ready.length !== 0) {
    const entry = ready.shift() as TaskTimelineEntry
    ordered.push(entry)
    for (const childId of children.get(entry.eventId) ?? []) {
      const degree = (indegree.get(childId) ?? 0) - 1
      indegree.set(childId, degree)
      if (degree === 0) ready.push(byId.get(childId) as TaskTimelineEntry)
    }
    ready.sort(compare)
  }
  if (ordered.length === entries.length) return ordered
  const included = new Set(ordered.map((entry) => entry.eventId))
  return [...ordered, ...entries.filter((entry) => !included.has(entry.eventId)).sort(compare)]
}

function relationships(projection: TaskProjection): TaskWorkspace['relationships'] {
  const state = projection.state
  return {
    parentId: state.parent_id ?? null,
    projectIds: [...(state.project_ids ?? [])],
    cycleId: state.cycle_id ?? null,
    dependsOn: [...(state.depends_on ?? [])],
    dependencies: (state.dependencies ?? []).map((edge) => ({
      edgeId: edge.edge_id,
      source: edge.source,
      target: edge.target,
      type: edge.type,
    })),
    duplicateOf: state.duplicate_of ?? null,
    supersededBy: state.superseded_by ?? null,
  }
}

export async function assembleTaskWorkspace(
  db: ManifestDatabase,
  repository: string,
  taskId: string,
  evidence: FreshnessEvidence,
  authorize: OperationAuthorizationResolver,
): Promise<TaskWorkspace | null> {
  const generation = await readGeneration(db, repository, taskId)
  if (generation === null) return null
  const checkpoint = validateTaskCheckpointEvent(generation.checkpoint)
  const decisions = await Promise.all(generation.operations.map(async ({ event, operation }) => ({
    event,
    operation,
    authorization: await authorize(event, operation),
  })))
  const folded = foldCheckpointOperations(
    { protocol_version: checkpoint.protocol_version, materializer_version: checkpoint.materializer_version },
    generation.checkpoint,
    decisions.map(({ event, authorization }) => ({ event, authorization })),
    evidence.coverage === 'complete',
  )
  const observation = observeMaterializer(folded.state)
  const pending = new Set(observation.pending.map((record) => record.context.event_id))
  const applied = new Set(observation.replay_basis?.nodes?.map((record) => record.context.event_id) ?? [])
  const rejected = new Set(observation.replay_basis?.rejected?.map((record) => record.event_id) ?? [])
  const authorization = new Map<string, AuthorizationDecision>(
    decisions.map((record) => [record.event.id, record.authorization]),
  )
  const prefix = checkpointPrefix(checkpoint.frontier, generation.operations)
  const timeline = orderTaskTimeline(decisions
    .filter(({ event }) => folded.source === 'full-history' || !prefix.has(event.id))
    .map(({ event, operation }) => {
      const outcome: TimelineOutcome = pending.has(event.id)
        ? 'pending-parent'
        : rejected.has(event.id) || authorization.get(event.id)?.outcome !== 'allow'
          ? 'rejected'
          : applied.size === 0 || applied.has(event.id) ? 'applied' : 'rejected'
      return {
        eventId: event.id,
        createdAt: event.created_at,
        signer: event.pubkey,
        actorRoot: event.pubkey,
        operation,
        outcome,
        parents: causalReferences(operation),
        summary: timelineSummary(operation, outcome),
      }
    }))

  const task = toDetail(generation.projection, evidence)
  return {
    generationId: `${generation.projection.sourceEventId}:${generation.projection.evidence.frontierDigest}`,
    task,
    suggestedBranchName: generateBranchName({
      repository,
      canonicalTaskId: task.taskId,
      certifiedDisplayAlias: task.certifiedAlias,
      title: task.title,
    }),
    checkpointEventId: generation.projection.sourceEventId,
    baseRevision: generation.projection.compatibilityRevision,
    stateInfo: observation.state_info,
    frontier: [...observation.frontier],
    conflicts: observation.conflicts,
    timeline,
    historyBeforeCheckpointAvailable: folded.source === 'full-history',
    relationships: relationships(generation.projection),
    evidence,
  }
}
