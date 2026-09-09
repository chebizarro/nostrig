import { encodeGoJson } from '../wire/canonical-json'
import {
  optionalInteger,
  optionalString,
  optionalStringArray,
  requireArray,
  requireObject,
  requireString,
} from '../wire/strict-json'
import { WireError, type JsonValue } from '../wire/types'
import {
  isValidStatusCategory,
  type StatusCategory,
  type TaskAgentSession,
  type TaskArtifact,
  type TaskCheckpointRecord,
  type TaskDependency,
  type TaskExecution,
  type TaskQualityGate,
  type TaskReview,
  type TaskStateV3,
} from './task-state'

/**
 * Strict decoding of a `protocol.TaskStateV3`.
 *
 * A checkpoint arrives from a relay, so it is decoded closed: an unknown field
 * means this peer does not understand the checkpoint, and reading it anyway
 * would let a newer publisher silently change what a task means in an older
 * browser.
 */

function bool(value: unknown, path: string): boolean | undefined {
  if (value === undefined) {
    return undefined
  }
  if (typeof value !== 'boolean') {
    throw new WireError(path, 'expected a boolean')
  }
  return value
}

function raw(value: JsonValue | undefined): string | undefined {
  return value === undefined ? undefined : encodeGoJson(value)
}

const ARTIFACT_FIELDS = ['kind', 'url', 'sha256', 'media_type', 'size_bytes', 'name', 'reference', 'expires_at']

function decodeArtifact(value: unknown, path: string): TaskArtifact {
  const source = requireObject(value, path)
  checkKnown(source, ARTIFACT_FIELDS, path)
  return {
    kind: optionalString(source['kind'], `${path}.kind`),
    url: source['url'] === undefined ? '' : requireString(source['url'], `${path}.url`),
    sha256: source['sha256'] === undefined ? '' : requireString(source['sha256'], `${path}.sha256`),
    media_type: optionalString(source['media_type'], `${path}.media_type`),
    size_bytes: optionalInteger(source['size_bytes'], `${path}.size_bytes`),
    name: optionalString(source['name'], `${path}.name`),
    reference: optionalString(source['reference'], `${path}.reference`),
    expires_at: optionalInteger(source['expires_at'], `${path}.expires_at`),
  }
}

function checkKnown(source: Record<string, unknown>, known: readonly string[], path: string): void {
  for (const key of Object.keys(source)) {
    if (!known.includes(key)) {
      throw new WireError(path, `unknown field ${JSON.stringify(key)}`)
    }
  }
}

function decodeList<T>(
  value: unknown,
  path: string,
  decode: (entry: unknown, entryPath: string) => T,
): T[] | undefined {
  if (value === undefined) {
    return undefined
  }
  return requireArray(value, path).map((entry, index) => decode(entry, `${path}[${index}]`))
}

const DEPENDENCY_FIELDS = [
  'edge_id',
  'source',
  'target',
  'type',
  'gate_mode',
  'created_at',
  'created_by',
  'metadata',
]

function decodeDependency(value: unknown, path: string): TaskDependency {
  const source = requireObject(value, path)
  checkKnown(source, DEPENDENCY_FIELDS, path)
  return {
    edge_id: requireString(source['edge_id'], `${path}.edge_id`),
    source: requireString(source['source'], `${path}.source`),
    target: requireString(source['target'], `${path}.target`),
    type: requireString(source['type'], `${path}.type`),
    gate_mode: optionalString(source['gate_mode'], `${path}.gate_mode`),
    created_at: optionalInteger(source['created_at'], `${path}.created_at`),
    created_by: optionalString(source['created_by'], `${path}.created_by`),
    metadata: raw(source['metadata'] as JsonValue | undefined),
  }
}

const CHECKPOINT_FIELDS = ['id', 'actor', 'status', 'summary', 'created_at', 'evidence']

function decodeCheckpointRecord(value: unknown, path: string): TaskCheckpointRecord {
  const source = requireObject(value, path)
  checkKnown(source, CHECKPOINT_FIELDS, path)
  return {
    id: requireString(source['id'], `${path}.id`),
    actor: optionalString(source['actor'], `${path}.actor`),
    status: optionalString(source['status'], `${path}.status`),
    summary: source['summary'] === undefined ? '' : requireString(source['summary'], `${path}.summary`),
    created_at: optionalInteger(source['created_at'], `${path}.created_at`),
    evidence: decodeList(source['evidence'], `${path}.evidence`, decodeArtifact),
  }
}

function decodeReview(value: unknown, path: string): TaskReview {
  const source = requireObject(value, path)
  checkKnown(source, ['required', 'requirements', 'reviewer', 'state'], path)
  return {
    required: bool(source['required'], `${path}.required`),
    requirements: optionalStringArray(source['requirements'], `${path}.requirements`),
    reviewer: optionalString(source['reviewer'], `${path}.reviewer`),
    state: optionalString(source['state'], `${path}.state`),
  }
}

function decodeQualityGate(value: unknown, path: string): TaskQualityGate {
  const source = requireObject(value, path)
  checkKnown(source, ['required', 'state', 'source', 'reason', 'checked_at', 'evidence'], path)
  return {
    required: bool(source['required'], `${path}.required`),
    state: optionalString(source['state'], `${path}.state`),
    source: optionalString(source['source'], `${path}.source`),
    reason: optionalString(source['reason'], `${path}.reason`),
    checked_at: optionalInteger(source['checked_at'], `${path}.checked_at`),
    evidence: decodeList(source['evidence'], `${path}.evidence`, decodeArtifact),
  }
}

const EXECUTION_FIELDS = [
  'id',
  'agent',
  'agent_session',
  'status',
  'started_at',
  'ended_at',
  'branch',
  'commits',
  'patches',
  'pull_requests',
  'evidence',
  'status_reason',
]

function decodeExecution(value: unknown, path: string): TaskExecution {
  const source = requireObject(value, path)
  checkKnown(source, EXECUTION_FIELDS, path)
  return {
    id: requireString(source['id'], `${path}.id`),
    agent: optionalString(source['agent'], `${path}.agent`),
    agent_session: optionalString(source['agent_session'], `${path}.agent_session`),
    status: optionalString(source['status'], `${path}.status`),
    started_at: optionalInteger(source['started_at'], `${path}.started_at`),
    ended_at: optionalInteger(source['ended_at'], `${path}.ended_at`),
    branch: optionalString(source['branch'], `${path}.branch`),
    commits: optionalStringArray(source['commits'], `${path}.commits`),
    patches: decodeList(source['patches'], `${path}.patches`, decodeArtifact),
    pull_requests: optionalStringArray(source['pull_requests'], `${path}.pull_requests`),
    evidence: decodeList(source['evidence'], `${path}.evidence`, decodeArtifact),
    status_reason: optionalString(source['status_reason'], `${path}.status_reason`),
  }
}

function decodeAgentSession(value: unknown, path: string): TaskAgentSession {
  const source = requireObject(value, path)
  checkKnown(source, ['id', 'agent', 'status', 'started_at', 'ended_at', 'transcript'], path)
  return {
    id: requireString(source['id'], `${path}.id`),
    agent: optionalString(source['agent'], `${path}.agent`),
    status: optionalString(source['status'], `${path}.status`),
    started_at: optionalInteger(source['started_at'], `${path}.started_at`),
    ended_at: optionalInteger(source['ended_at'], `${path}.ended_at`),
    transcript:
      source['transcript'] === undefined
        ? undefined
        : decodeArtifact(source['transcript'], `${path}.transcript`),
  }
}

function decodeMetadata(value: unknown, path: string): Record<string, string> | undefined {
  if (value === undefined) {
    return undefined
  }
  const source = requireObject(value, path)
  const metadata: Record<string, string> = {}
  for (const key of Object.keys(source)) {
    metadata[key] = requireString(source[key], `${path}.${key}`)
  }
  return metadata
}

const TASK_STATE_FIELDS: readonly string[] = [
  'id', 'title', 'description', 'status', 'status_category', 'priority', 'issue_type',
  'assignee', 'owner', 'created_at', 'created_by', 'updated_at', 'started_at', 'claimed_at',
  'blocked_at', 'reviewed_at', 'closed_at', 'close_reason', 'status_reason',
  'blocker_description', 'acceptance_criteria', 'notes', 'team_id', 'workflow_state_id',
  'estimate_points', 'due_at', 'defer_until', 'archived_at', 'deleted_at', 'recover_until',
  'expires_at', 'design', 'skills', 'spec_ids', 'parent_id', 'project_ids', 'cycle_id',
  'label_ids', 'labels', 'depends_on', 'dependencies', 'dependency_count', 'dependent_count',
  'comment_count', 'checkpoints', 'branch', 'commits', 'patches', 'pull_requests', 'evidence',
  'review', 'quality_gate', 'project', 'epic', 'queue', 'repository', 'execution_attempts',
  'agent_sessions', 'metadata', 'duplicate_of', 'superseded_by', 'pinned', 'hooked',
  'template_id', 'recurrence_rule', 'next_occurrence', 'customer_request_refs',
  'intake_request_refs', 'aliases', 'purged_at',
]

export function decodeTaskState(value: unknown, path = 'task'): TaskStateV3 {
  const source = requireObject(value, path)
  checkKnown(source, TASK_STATE_FIELDS, path)
  const rawCategory =
    source['status_category'] === undefined
      ? ''
      : requireString(source['status_category'], `${path}.status_category`)
  if (rawCategory !== '' && !isValidStatusCategory(rawCategory)) {
    throw new WireError(`${path}.status_category`, `unknown status category ${JSON.stringify(rawCategory)}`)
  }
  return {
    id: source['id'] === undefined ? '' : requireString(source['id'], `${path}.id`),
    title: source['title'] === undefined ? '' : requireString(source['title'], `${path}.title`),
    description: optionalString(source['description'], `${path}.description`),
    status: source['status'] === undefined ? '' : requireString(source['status'], `${path}.status`),
    status_category: rawCategory as StatusCategory,
    priority: optionalInteger(source['priority'], `${path}.priority`),
    issue_type: optionalString(source['issue_type'], `${path}.issue_type`),
    assignee: optionalString(source['assignee'], `${path}.assignee`),
    owner: optionalString(source['owner'], `${path}.owner`),
    created_at: optionalInteger(source['created_at'], `${path}.created_at`),
    created_by: optionalString(source['created_by'], `${path}.created_by`),
    updated_at: optionalInteger(source['updated_at'], `${path}.updated_at`),
    started_at: optionalInteger(source['started_at'], `${path}.started_at`),
    claimed_at: optionalInteger(source['claimed_at'], `${path}.claimed_at`),
    blocked_at: optionalInteger(source['blocked_at'], `${path}.blocked_at`),
    reviewed_at: optionalInteger(source['reviewed_at'], `${path}.reviewed_at`),
    closed_at: optionalInteger(source['closed_at'], `${path}.closed_at`),
    close_reason: optionalString(source['close_reason'], `${path}.close_reason`),
    status_reason: optionalString(source['status_reason'], `${path}.status_reason`),
    blocker_description: optionalString(source['blocker_description'], `${path}.blocker_description`),
    acceptance_criteria: optionalString(source['acceptance_criteria'], `${path}.acceptance_criteria`),
    notes: optionalString(source['notes'], `${path}.notes`),
    team_id: optionalString(source['team_id'], `${path}.team_id`),
    workflow_state_id: optionalString(source['workflow_state_id'], `${path}.workflow_state_id`),
    estimate_points: optionalInteger(source['estimate_points'], `${path}.estimate_points`),
    due_at: optionalInteger(source['due_at'], `${path}.due_at`),
    defer_until: optionalInteger(source['defer_until'], `${path}.defer_until`),
    archived_at: optionalInteger(source['archived_at'], `${path}.archived_at`),
    deleted_at: optionalInteger(source['deleted_at'], `${path}.deleted_at`),
    recover_until: optionalInteger(source['recover_until'], `${path}.recover_until`),
    purged_at: optionalInteger(source['purged_at'], `${path}.purged_at`),
    expires_at: optionalInteger(source['expires_at'], `${path}.expires_at`),
    design: optionalString(source['design'], `${path}.design`),
    skills: optionalStringArray(source['skills'], `${path}.skills`),
    spec_ids: optionalStringArray(source['spec_ids'], `${path}.spec_ids`),
    parent_id: optionalString(source['parent_id'], `${path}.parent_id`),
    project_ids: optionalStringArray(source['project_ids'], `${path}.project_ids`),
    cycle_id: optionalString(source['cycle_id'], `${path}.cycle_id`),
    label_ids: optionalStringArray(source['label_ids'], `${path}.label_ids`),
    labels: optionalStringArray(source['labels'], `${path}.labels`),
    depends_on: optionalStringArray(source['depends_on'], `${path}.depends_on`),
    dependencies: decodeList(source['dependencies'], `${path}.dependencies`, decodeDependency),
    dependency_count: optionalInteger(source['dependency_count'], `${path}.dependency_count`),
    dependent_count: optionalInteger(source['dependent_count'], `${path}.dependent_count`),
    comment_count: optionalInteger(source['comment_count'], `${path}.comment_count`),
    checkpoints: decodeList(source['checkpoints'], `${path}.checkpoints`, decodeCheckpointRecord),
    branch: optionalString(source['branch'], `${path}.branch`),
    commits: optionalStringArray(source['commits'], `${path}.commits`),
    patches: decodeList(source['patches'], `${path}.patches`, decodeArtifact),
    pull_requests: optionalStringArray(source['pull_requests'], `${path}.pull_requests`),
    evidence: decodeList(source['evidence'], `${path}.evidence`, decodeArtifact),
    review: source['review'] === undefined ? undefined : decodeReview(source['review'], `${path}.review`),
    quality_gate:
      source['quality_gate'] === undefined
        ? undefined
        : decodeQualityGate(source['quality_gate'], `${path}.quality_gate`),
    project: optionalString(source['project'], `${path}.project`),
    epic: optionalString(source['epic'], `${path}.epic`),
    queue: optionalString(source['queue'], `${path}.queue`),
    repository: optionalString(source['repository'], `${path}.repository`),
    execution_attempts: decodeList(source['execution_attempts'], `${path}.execution_attempts`, decodeExecution),
    agent_sessions: decodeList(source['agent_sessions'], `${path}.agent_sessions`, decodeAgentSession),
    metadata: decodeMetadata(source['metadata'], `${path}.metadata`),
    duplicate_of: optionalString(source['duplicate_of'], `${path}.duplicate_of`),
    superseded_by: optionalString(source['superseded_by'], `${path}.superseded_by`),
    pinned: bool(source['pinned'], `${path}.pinned`),
    hooked: bool(source['hooked'], `${path}.hooked`),
    template_id: optionalString(source['template_id'], `${path}.template_id`),
    recurrence_rule: optionalString(source['recurrence_rule'], `${path}.recurrence_rule`),
    next_occurrence: optionalInteger(source['next_occurrence'], `${path}.next_occurrence`),
    customer_request_refs: optionalStringArray(source['customer_request_refs'], `${path}.customer_request_refs`),
    intake_request_refs: optionalStringArray(source['intake_request_refs'], `${path}.intake_request_refs`),
    aliases: optionalStringArray(source['aliases'], `${path}.aliases`),
  }
}
