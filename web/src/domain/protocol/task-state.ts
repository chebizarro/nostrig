import { encodeGoJson } from '../wire/canonical-json'
import { RawJson, type JsonObject, type JsonValue } from '../wire/types'

/**
 * `protocol.TaskStateV3` and the records it contains.
 *
 * The TypeScript shape mirrors the Go struct field for field, and
 * `encodeTaskState` reproduces Go's `encoding/json` output: declaration order,
 * `omitempty` semantics, and nothing else. That is not tidiness -- the V2
 * compatibility revision and the checkpoint digests are hashes taken over these
 * exact bytes, so a field emitted in the wrong place is a different task.
 */

export type StatusCategory =
  | ''
  | 'triage'
  | 'backlog'
  | 'unstarted'
  | 'started'
  | 'completed'
  | 'canceled'

/**
 * The whole closed vocabulary, including `triage` and `backlog`.
 *
 * Those two are easy to miss because the materializer corpus never reaches
 * them, and leaving them out would have made the client refuse a perfectly
 * valid checkpoint the moment a repository used a triage workflow -- a
 * relay-only peer that rejects real signed state is worse than one that fails
 * to parse it, because it looks like the state does not exist.
 */
export const STATUS_CATEGORIES: readonly StatusCategory[] = [
  'triage',
  'backlog',
  'unstarted',
  'started',
  'completed',
  'canceled',
]

export function isValidStatusCategory(value: string): value is StatusCategory {
  return (STATUS_CATEGORIES as readonly string[]).includes(value)
}

export interface TaskArtifact {
  kind?: string
  url: string
  sha256: string
  media_type?: string
  size_bytes?: number
  name?: string
  reference?: string
  expires_at?: number
}

export interface TaskDependency {
  edge_id: string
  source: string
  target: string
  type: string
  gate_mode?: string
  created_at?: number
  created_by?: string
  /** Raw canonical JSON, carried verbatim. */
  metadata?: string
}

export interface TaskCheckpointRecord {
  id: string
  actor?: string
  status?: string
  summary: string
  created_at?: number
  evidence?: TaskArtifact[]
}

export interface TaskReview {
  required?: boolean
  requirements?: string[]
  reviewer?: string
  state?: string
}

export interface TaskQualityGate {
  required?: boolean
  state?: string
  source?: string
  reason?: string
  checked_at?: number
  evidence?: TaskArtifact[]
}

export interface TaskExecution {
  id: string
  agent?: string
  agent_session?: string
  status?: string
  started_at?: number
  ended_at?: number
  branch?: string
  commits?: string[]
  patches?: TaskArtifact[]
  pull_requests?: string[]
  evidence?: TaskArtifact[]
  status_reason?: string
}

export interface TaskAgentSession {
  id: string
  agent?: string
  status?: string
  started_at?: number
  ended_at?: number
  transcript?: TaskArtifact
}

export interface FieldConflictRecord {
  field: string
  winner_event_id: string
  loser_event_id: string
  winner_value?: string
  loser_value?: string
}

export interface TaskStateV3 {
  id: string
  title: string
  description?: string
  status: string
  status_category: StatusCategory
  priority?: number
  issue_type?: string
  assignee?: string
  owner?: string
  created_at?: number
  created_by?: string
  updated_at?: number
  started_at?: number
  claimed_at?: number
  assignee_soft?: boolean
  blocked_at?: number
  reviewed_at?: number
  closed_at?: number
  close_reason?: string
  status_reason?: string
  blocker_description?: string
  acceptance_criteria?: string
  notes?: string
  team_id?: string
  workflow_state_id?: string
  estimate_points?: number
  due_at?: number
  defer_until?: number
  archived_at?: number
  deleted_at?: number
  recover_until?: number
  purged_at?: number
  expires_at?: number
  design?: string
  skills?: string[]
  spec_ids?: string[]
  parent_id?: string
  project_ids?: string[]
  cycle_id?: string
  label_ids?: string[]
  labels?: string[]
  depends_on?: string[]
  dependencies?: TaskDependency[]
  dependency_count?: number
  dependent_count?: number
  comment_count?: number
  checkpoints?: TaskCheckpointRecord[]
  branch?: string
  commits?: string[]
  patches?: TaskArtifact[]
  pull_requests?: string[]
  evidence?: TaskArtifact[]
  review?: TaskReview
  quality_gate?: TaskQualityGate
  project?: string
  epic?: string
  queue?: string
  repository?: string
  execution_attempts?: TaskExecution[]
  agent_sessions?: TaskAgentSession[]
  metadata?: Record<string, string>
  duplicate_of?: string
  superseded_by?: string
  pinned?: boolean
  hooked?: boolean
  template_id?: string
  recurrence_rule?: string
  next_occurrence?: number
  customer_request_refs?: string[]
  intake_request_refs?: string[]
  aliases?: string[]
}

export function newTaskState(id: string, repository: string): TaskStateV3 {
  return { id, title: '', status: '', status_category: '', repository: repository || undefined }
}

/** Go's `omitempty` for a string. */
function str(value: string | undefined): string | undefined {
  return value === undefined || value === '' ? undefined : value
}

/** Go's `omitempty` for a bool. */
function flag(value: boolean | undefined): boolean | undefined {
  return value === true ? true : undefined
}

/** Go's `omitempty` for a number: a pointer field is absent, never zero-valued. */
function num(value: number | undefined): number | undefined {
  return value === undefined ? undefined : value
}

/** Go's `omitempty` for a slice: nil and empty are both absent. */
function list<T, R extends JsonValue>(
  values: readonly T[] | undefined,
  encode: (value: T) => R,
): R[] | undefined {
  if (values === undefined || values.length === 0) {
    return undefined
  }
  return values.map(encode)
}

function strings(values: readonly string[] | undefined): string[] | undefined {
  return values === undefined || values.length === 0 ? undefined : [...values]
}

/** Raw JSON carried verbatim; absent when the Go field held no bytes. */
function raw(value: string | undefined): JsonValue | undefined {
  if (value === undefined || value.length === 0) {
    return undefined
  }
  return new RawJson(value)
}

export function encodeArtifact(artifact: TaskArtifact): JsonObject {
  return {
    kind: str(artifact.kind),
    url: artifact.url,
    sha256: artifact.sha256,
    media_type: str(artifact.media_type),
    size_bytes: artifact.size_bytes === undefined || artifact.size_bytes === 0 ? undefined : artifact.size_bytes,
    name: str(artifact.name),
    reference: str(artifact.reference),
    expires_at: num(artifact.expires_at),
  }
}

export function encodeDependency(dependency: TaskDependency): JsonObject {
  return {
    edge_id: dependency.edge_id,
    source: dependency.source,
    target: dependency.target,
    type: dependency.type,
    gate_mode: str(dependency.gate_mode),
    created_at: num(dependency.created_at),
    created_by: str(dependency.created_by),
    metadata: raw(dependency.metadata),
  }
}

export function encodeCheckpointRecord(record: TaskCheckpointRecord): JsonObject {
  return {
    id: record.id,
    actor: str(record.actor),
    status: str(record.status),
    summary: record.summary,
    created_at: num(record.created_at),
    evidence: list(record.evidence, encodeArtifact),
  }
}

export function encodeReview(review: TaskReview): JsonObject {
  return {
    required: flag(review.required),
    requirements: strings(review.requirements),
    reviewer: str(review.reviewer),
    state: str(review.state),
  }
}

export function encodeQualityGate(gate: TaskQualityGate): JsonObject {
  return {
    required: flag(gate.required),
    state: str(gate.state),
    source: str(gate.source),
    reason: str(gate.reason),
    checked_at: num(gate.checked_at),
    evidence: list(gate.evidence, encodeArtifact),
  }
}

export function encodeExecution(execution: TaskExecution): JsonObject {
  return {
    id: execution.id,
    agent: str(execution.agent),
    agent_session: str(execution.agent_session),
    status: str(execution.status),
    started_at: num(execution.started_at),
    ended_at: num(execution.ended_at),
    branch: str(execution.branch),
    commits: strings(execution.commits),
    patches: list(execution.patches, encodeArtifact),
    pull_requests: strings(execution.pull_requests),
    evidence: list(execution.evidence, encodeArtifact),
    status_reason: str(execution.status_reason),
  }
}

export function encodeAgentSession(session: TaskAgentSession): JsonObject {
  return {
    id: session.id,
    agent: str(session.agent),
    status: str(session.status),
    started_at: num(session.started_at),
    ended_at: num(session.ended_at),
    transcript: session.transcript === undefined ? undefined : encodeArtifact(session.transcript),
  }
}

export function encodeFieldConflict(conflict: FieldConflictRecord): JsonObject {
  return {
    field: conflict.field,
    winner_event_id: conflict.winner_event_id,
    loser_event_id: conflict.loser_event_id,
    winner_value: raw(conflict.winner_value),
    loser_value: raw(conflict.loser_value),
  }
}

function encodeMetadata(metadata: Record<string, string> | undefined): JsonObject | undefined {
  if (metadata === undefined) {
    return undefined
  }
  const keys = Object.keys(metadata).sort()
  if (keys.length === 0) {
    return undefined
  }
  // Go marshals a map with sorted keys; the insertion order a browser happened
  // to build it in must not be able to change a digest.
  const encoded: JsonObject = {}
  for (const key of keys) {
    encoded[key] = metadata[key] as string
  }
  return encoded
}

export function encodeTaskState(state: TaskStateV3): JsonObject {
  return {
    id: state.id,
    title: state.title,
    description: str(state.description),
    status: state.status,
    status_category: state.status_category,
    priority: num(state.priority),
    issue_type: str(state.issue_type),
    assignee: str(state.assignee),
    owner: str(state.owner),
    created_at: num(state.created_at),
    created_by: str(state.created_by),
    updated_at: num(state.updated_at),
    started_at: num(state.started_at),
    claimed_at: num(state.claimed_at),
    assignee_soft: flag(state.assignee_soft),
    blocked_at: num(state.blocked_at),
    reviewed_at: num(state.reviewed_at),
    closed_at: num(state.closed_at),
    close_reason: str(state.close_reason),
    status_reason: str(state.status_reason),
    blocker_description: str(state.blocker_description),
    acceptance_criteria: str(state.acceptance_criteria),
    notes: str(state.notes),
    team_id: str(state.team_id),
    workflow_state_id: str(state.workflow_state_id),
    estimate_points: num(state.estimate_points),
    due_at: num(state.due_at),
    defer_until: num(state.defer_until),
    archived_at: num(state.archived_at),
    deleted_at: num(state.deleted_at),
    recover_until: num(state.recover_until),
    purged_at: num(state.purged_at),
    expires_at: num(state.expires_at),
    design: str(state.design),
    skills: strings(state.skills),
    spec_ids: strings(state.spec_ids),
    parent_id: str(state.parent_id),
    project_ids: strings(state.project_ids),
    cycle_id: str(state.cycle_id),
    label_ids: strings(state.label_ids),
    labels: strings(state.labels),
    depends_on: strings(state.depends_on),
    dependencies: list(state.dependencies, encodeDependency),
    dependency_count: num(state.dependency_count),
    dependent_count: num(state.dependent_count),
    comment_count: num(state.comment_count),
    checkpoints: list(state.checkpoints, encodeCheckpointRecord),
    branch: str(state.branch),
    commits: strings(state.commits),
    patches: list(state.patches, encodeArtifact),
    pull_requests: strings(state.pull_requests),
    evidence: list(state.evidence, encodeArtifact),
    review: state.review === undefined ? undefined : encodeReview(state.review),
    quality_gate: state.quality_gate === undefined ? undefined : encodeQualityGate(state.quality_gate),
    project: str(state.project),
    epic: str(state.epic),
    queue: str(state.queue),
    repository: str(state.repository),
    execution_attempts: list(state.execution_attempts, encodeExecution),
    agent_sessions: list(state.agent_sessions, encodeAgentSession),
    metadata: encodeMetadata(state.metadata),
    duplicate_of: str(state.duplicate_of),
    superseded_by: str(state.superseded_by),
    pinned: flag(state.pinned),
    hooked: flag(state.hooked),
    template_id: str(state.template_id),
    recurrence_rule: str(state.recurrence_rule),
    next_occurrence: num(state.next_occurrence),
    customer_request_refs: strings(state.customer_request_refs),
    intake_request_refs: strings(state.intake_request_refs),
    aliases: strings(state.aliases),
  }
}

export function taskStateJson(state: TaskStateV3): string {
  return encodeGoJson(encodeTaskState(state))
}
