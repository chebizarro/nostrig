import { canonicalCommentAppendPayload, type CommentAppendPayload } from '../protocol/comments'
import { canonicalGateResponseV1 } from '../protocol/gate'
import { MATERIALIZED_OPERATIONS, encodeOperation, type Operation } from '../protocol/operation'
import {
  encodeArtifact,
  encodeTaskState,
  newTaskState,
  type FieldConflictRecord,
  type StatusCategory,
  type TaskArtifact,
  type TaskCheckpointRecord,
  type TaskDependency,
  type TaskQualityGate,
  type TaskReview,
  type TaskStateV3,
} from '../protocol/task-state'
import {
  SCHEMA_TASK_CHECKPOINT_V3,
  frontierDigest,
  taskCheckpointJson,
  validateOperationEvent,
  validateTaskCheckpointEvent,
  type TaskCheckpointV3,
} from '../protocol/validate'
import { KIND_TASK_CHECKPOINT, taskCheckpointDValue } from '../protocol/coordinates'
import { compareGoStrings, encodeGoJson, encodeGoJsonSorted, parseJsonPreservingNumbers } from '../wire/canonical-json'
import { decodeNostrEvent, encodeNostrEvent, eventFingerprint, ZERO_HEX_128, ZERO_HEX_64, type NostrEvent } from '../wire/nostr-event'
import { sha256HexOfString } from '../wire/digest'
import { JsonNumber, RawJson, type JsonObject, type JsonValue } from '../wire/types'
import type {
  AppendEntry,
  ApplyResult,
  AuthorizationDecision,
  AuthorityCapability,
  CascadeResult,
  CommentHistory,
  CommentRecord,
  CommentRevision,
  Conflict,
  MaterializerConfig,
  MaterializerObservation,
  OperationContext,
  PendingOperation,
  Rejection,
  RejectionCode,
  StateInfo,
  StreamKind,
  StreamObservation,
  TaskCoordinate,
  VersionRef,
} from './types'
import {
  materialRevision,
  unixSecondsToRFC3339,
  type ArtifactDocument,
  type IssueDocument,
} from '../taskmodel/model'
import { MaterializerError, REPLAY_BASIS_VERSION, type ReplayBasis } from './types'

const encoder = new TextEncoder()
const STREAM_KINDS: readonly StreamKind[] = [
  'checkpoint', 'comment', 'note', 'lifecycle', 'claim', 'review',
  'evidence', 'execution', 'session', 'quality', 'delete', 'gate',
]
const CAPABILITIES: readonly AuthorityCapability[] = [
  'mutation', 'coordination', 'protected-transition', 'review', 'gate', 'purge', 'comment-moderation',
]
const STATUS_CATEGORIES: readonly StatusCategory[] = [
  'triage', 'backlog', 'unstarted', 'started', 'completed', 'canceled',
]
const OPERATION_NAMES = new Set(MATERIALIZED_OPERATIONS)
const REJECTION_CODES = new Set<RejectionCode>([
  'invalid_event', 'wrong_materializer_scope', 'coordinate_mismatch', 'event_id_collision',
  'authorization_unresolved', 'authorization_denied', 'authority_missing', 'missing_seed_provenance',
  'invalid_causal_reference', 'parent_rejected', 'invalid_field', 'invalid_value',
  'illegal_transition', 'protocol_limit',
])
const STRING_SET_FIELDS = new Set([
  'skills', 'spec_ids', 'project_ids', 'label_ids', 'labels', 'commits',
  'pull_requests', 'customer_request_refs', 'intake_request_refs', 'aliases',
])

type ScalarKind = 'required-string' | 'optional-string' | 'priority' | 'nonnegative-int32' | 'unix' | 'bool'
const SCALAR_FIELDS = new Map<string, ScalarKind>([
  ['title', 'required-string'],
  ...[
    'created_by', 'description', 'issue_type', 'assignee', 'owner', 'blocker_description',
    'acceptance_criteria', 'notes', 'team_id', 'design', 'parent_id', 'cycle_id',
    'duplicate_of', 'superseded_by', 'template_id', 'recurrence_rule', 'project', 'epic',
    'queue', 'branch',
  ].map((field) => [field, 'optional-string'] as const),
  ['priority', 'priority'],
  ['estimate_points', 'nonnegative-int32'],
  ...[
    'created_at', 'updated_at', 'due_at', 'defer_until', 'archived_at', 'recover_until',
    'expires_at', 'next_occurrence',
  ].map((field) => [field, 'unix'] as const),
  ['pinned', 'bool'],
  ['hooked', 'bool'],
])

interface Node {
  context: OperationContext
  fingerprint: string
  parents: string[]
  ancestors: Set<string>
  authority: AuthorizationDecision
  trustedReplay: boolean
}

interface PendingRecord {
  event: NostrEvent
  context: OperationContext
  authority: AuthorizationDecision
  fingerprint: string
}

interface RejectedRecord {
  fingerprint: string
  rejection: Rejection
}

interface ScalarVersion {
  ref: VersionRef
  value: string
  clear: boolean
}

interface SetVersion {
  ref: VersionRef
  value: string
}

interface SetElement {
  adds: Map<string, SetVersion>
  removed: Map<string, string>
}

interface ORSet {
  elements: Map<string, SetElement>
}

interface StoredEdge {
  id: string
  source: string
  target: string
  type: string
  gate_mode?: string
  metadata?: string
}

interface DependencyVersion {
  ref: VersionRef
  edge: StoredEdge
}

interface DependencyRegister {
  versions: Map<string, DependencyVersion>
  removed: Map<string, string>
}

interface StoredEntry {
  stream: StreamKind
  version: VersionRef
  parents: string[]
  value: string
}

interface StoredCommentRevision {
  payload: CommentAppendPayload
  version: VersionRef
  moderated: boolean
  imported?: JsonObject
}

interface StoredComment {
  id: string
  mode: 'comment' | 'note'
  parentId?: string
  creator: string
  createdAt: number
  assertedAuthor?: string
  assertedCreatedAt?: number
  imported?: JsonObject
  revisions: Map<string, StoredCommentRevision>
}

interface StateData {
  coordinate: TaskCoordinate
  config: MaterializerConfig
  nodes: Map<string, Node>
  pending: Map<string, PendingRecord>
  rejected: Map<string, RejectedRecord>
  frontier: string[]
  registers: Map<string, Map<string, ScalarVersion>>
  sets: Map<string, ORSet>
  dependencies: Map<string, DependencyRegister>
  streams: Map<StreamKind, Map<string, StoredEntry>>
  comments: Map<string, StoredComment>
  baseTask?: TaskStateV3
  baseConflicts: FieldConflictRecord[]
  basePolicy: string
  basePolicyEventId: string
  seedAnchors: Set<string>
  boundedRestore: boolean
  legacyCommentBaseline: number
}

const STATE = Symbol('materializer-state')
export type MaterializerState = { readonly [STATE]: StateData }

function jsonClone(value: JsonValue): JsonValue {
  if (value instanceof JsonNumber) return new JsonNumber(value.literal)
  if (value instanceof RawJson) return new RawJson(value.text)
  if (Array.isArray(value)) return value.map(jsonClone)
  if (value !== null && typeof value === 'object') {
    const output: JsonObject = {}
    for (const [key, child] of Object.entries(value)) {
      if (child !== undefined) output[key] = jsonClone(child)
    }
    return output
  }
  return value
}

function cloneOperation(operation: Operation): Operation {
  return {
    ...operation,
    ...(operation.targets === undefined ? {} : { targets: [...operation.targets] }),
    ...(operation.parents === undefined ? {} : { parents: [...operation.parents] }),
    ...(operation.observed_adds === undefined ? {} : { observed_adds: [...operation.observed_adds] }),
    ...(operation.value === undefined ? {} : { value: jsonClone(operation.value) }),
    ...(operation.edge === undefined
      ? {}
      : { edge: { ...operation.edge, ...(operation.edge.metadata === undefined ? {} : { metadata: jsonClone(operation.edge.metadata) }) } }),
    ...(operation.import === undefined ? {} : { import: { ...operation.import } }),
  }
}

function cloneContext(context: OperationContext): OperationContext {
  return {
    event_id: context.event_id,
    signer: context.signer,
    created_at: context.created_at,
    operation: cloneOperation(context.operation),
  }
}

function cloneEvent(event: NostrEvent): NostrEvent {
  return { ...event, tags: event.tags.map((tag) => [...tag]) }
}

function cloneAuthorization(value: AuthorizationDecision): AuthorizationDecision {
  return { ...value, ...(value.capabilities === undefined ? {} : { capabilities: [...value.capabilities] }) }
}

function cloneRef(ref: VersionRef): VersionRef {
  return { ...ref }
}

function cloneTaskState(task: TaskStateV3): TaskStateV3 {
  return JSON.parse(encodeGoJson(encodeTaskState(task))) as TaskStateV3
}

function cloneData(input: StateData): StateData {
  const nodes = new Map<string, Node>()
  for (const [id, node] of input.nodes) {
    nodes.set(id, {
      context: cloneContext(node.context), fingerprint: node.fingerprint,
      parents: [...node.parents], ancestors: new Set(node.ancestors), authority: cloneAuthorization(node.authority),
      trustedReplay: node.trustedReplay,
    })
  }
  const pending = new Map<string, PendingRecord>()
  for (const [id, record] of input.pending) {
    pending.set(id, {
      event: cloneEvent(record.event), context: cloneContext(record.context),
      authority: cloneAuthorization(record.authority), fingerprint: record.fingerprint,
    })
  }
  const rejected = new Map<string, RejectedRecord>()
  for (const [id, record] of input.rejected) rejected.set(id, { fingerprint: record.fingerprint, rejection: { ...record.rejection } })
  const registers = new Map<string, Map<string, ScalarVersion>>()
  for (const [field, versions] of input.registers) {
    registers.set(field, new Map([...versions].map(([id, version]) => [id, { ref: cloneRef(version.ref), value: version.value, clear: version.clear }])))
  }
  const sets = new Map<string, ORSet>()
  for (const [field, set] of input.sets) {
    const elements = new Map<string, SetElement>()
    for (const [elementId, element] of set.elements) {
      elements.set(elementId, {
        adds: new Map([...element.adds].map(([id, version]) => [id, { ref: cloneRef(version.ref), value: version.value }])),
        removed: new Map(element.removed),
      })
    }
    sets.set(field, { elements })
  }
  const dependencies = new Map<string, DependencyRegister>()
  for (const [edgeId, register] of input.dependencies) {
    dependencies.set(edgeId, {
      versions: new Map([...register.versions].map(([id, version]) => [id, { ref: cloneRef(version.ref), edge: { ...version.edge } }])),
      removed: new Map(register.removed),
    })
  }
  const streams = new Map<StreamKind, Map<string, StoredEntry>>()
  for (const [kind, entries] of input.streams) {
    streams.set(kind, new Map([...entries].map(([id, entry]) => [id, {
      stream: entry.stream, version: cloneRef(entry.version), parents: [...entry.parents], value: entry.value,
    }])))
  }
  const comments = new Map<string, StoredComment>()
  for (const [id, comment] of input.comments) {
    const revisions = new Map<string, StoredCommentRevision>()
    for (const [revisionId, revision] of comment.revisions) {
      revisions.set(revisionId, {
        payload: {
          ...revision.payload,
          ...(revision.payload.evidence === undefined ? {} : { evidence: revision.payload.evidence.map((artifact) => ({ ...artifact })) }),
        },
        version: cloneRef(revision.version),
        moderated: revision.moderated,
        ...(revision.imported === undefined ? {} : { imported: jsonClone(revision.imported) as JsonObject }),
      })
    }
    comments.set(id, {
      ...comment,
      revisions,
      ...(comment.imported === undefined ? {} : { imported: jsonClone(comment.imported) as JsonObject }),
    })
  }
  return {
    coordinate: { ...input.coordinate }, config: { ...input.config }, nodes, pending, rejected,
    frontier: [...input.frontier], registers, sets, dependencies, streams, comments,
    ...(input.baseTask === undefined ? {} : { baseTask: cloneTaskState(input.baseTask) }),
    baseConflicts: input.baseConflicts.map((conflict) => ({ ...conflict })),
    basePolicy: input.basePolicy,
    basePolicyEventId: input.basePolicyEventId,
    seedAnchors: new Set(input.seedAnchors),
    boundedRestore: input.boundedRestore,
    legacyCommentBaseline: input.legacyCommentBaseline,
  }
}

function validIdentifier(value: string): boolean {
  return value !== '' && encoder.encode(value).length <= 256 && value.trim() === value && !/[\0\r\n]/.test(value)
}

export function createMaterializer(coordinate: Readonly<TaskCoordinate>, config: Readonly<MaterializerConfig>): MaterializerState {
  const repository = coordinate.repository
  const parts = repository.split(':', 3)
  if (parts.length !== 3 || parts[0] !== '30617' || !/^[0-9a-fA-F]{64}$/.test(parts[1] ?? '') || parts[2] === '') {
    throw new MaterializerError('coordinate_mismatch', 'repository must be a kind 30617 coordinate')
  }
  if (!validIdentifier(coordinate.task_id)) {
    throw new MaterializerError('coordinate_mismatch', 'task ID is invalid')
  }
  if (config.protocol_version.trim() === '' || config.materializer_version.trim() === '') {
    throw new MaterializerError('invalid_value', 'protocol and materializer versions are required')
  }
  return { [STATE]: {
    coordinate: { ...coordinate }, config: { ...config }, nodes: new Map(), pending: new Map(),
    rejected: new Map(), frontier: [], registers: new Map(), sets: new Map(), dependencies: new Map(),
    streams: new Map(), comments: new Map(), baseConflicts: [], basePolicy: '', basePolicyEventId: '',
    seedAnchors: new Set(), boundedRestore: false, legacyCommentBaseline: 0,
  } }
}

function rejection(code: RejectionCode, message: string, retryable = false): Rejection {
  return { code, message, retryable }
}

function rejectedResult(data: StateData, eventId: string, reason: Rejection, cascade?: CascadeResult[]): ApplyResult {
  return {
    status: 'rejected',
    ...(eventId === '' ? {} : { event_id: eventId }),
    frontier: [...data.frontier],
    ...(cascade === undefined || cascade.length === 0 ? {} : { cascade }),
    rejection: { ...reason },
  }
}

function versionRef(context: OperationContext): VersionRef {
  return { event_id: context.event_id, signer: context.signer, created_at: context.created_at, operation: context.operation.op }
}

function compareVersion(left: VersionRef, right: VersionRef): number {
  return left.created_at === right.created_at
    ? compareGoStrings(left.event_id, right.event_id)
    : left.created_at < right.created_at ? -1 : 1
}

function sortStrings(values: Iterable<string>): string[] {
  return [...values].sort(compareGoStrings)
}

function canonicalStrings(values: readonly string[]): string[] {
  const sorted = [...values].sort(compareGoStrings)
  return sorted.filter((value, index) => index === 0 || value !== sorted[index - 1])
}

function newNode(
  data: StateData,
  context: OperationContext,
  fingerprint: string,
  authority: AuthorizationDecision,
  trustedReplay = false,
): Node {
  const ancestors = new Set<string>()
  for (const parentId of context.operation.parents ?? []) {
    ancestors.add(parentId)
    const parent = data.nodes.get(parentId)
    if (parent !== undefined) for (const ancestor of parent.ancestors) ancestors.add(ancestor)
  }
  return {
    context: cloneContext(context), fingerprint, parents: [...(context.operation.parents ?? [])],
    ancestors, authority: cloneAuthorization(authority), trustedReplay,
  }
}

function causalReferences(operation: Operation): string[] {
  return canonicalStrings([
    ...(operation.parents ?? []),
    ...(operation.op === 'set/remove' ? operation.observed_adds ?? [] : []),
  ])
}

function missingReferences(data: StateData, operation: Operation): string[] {
  return causalReferences(operation).filter((id) => !data.nodes.has(id) && !data.seedAnchors.has(id))
}

function rejectedReference(data: StateData, operation: Operation): string | undefined {
  return causalReferences(operation).find((id) => data.rejected.has(id))
}

function pendingCycle(data: StateData, eventId: string, parents: readonly string[]): boolean {
  const seen = new Set<string>()
  const reaches = (current: string): boolean => {
    if (current === eventId) return true
    if (seen.has(current)) return false
    seen.add(current)
    const pending = data.pending.get(current)
    return pending === undefined ? false : (pending.context.operation.parents ?? []).some(reaches)
  }
  return parents.some(reaches)
}

function validateSeedCoverage(data: StateData, node: Node): Rejection | undefined {
  if (!data.boundedRestore || data.seedAnchors.size === 0) return undefined
  for (const seed of data.seedAnchors) {
    if (!node.ancestors.has(seed)) return rejection('invalid_causal_reference', `operation does not cover checkpoint frontier member ${seed}`)
  }
  return undefined
}

function validateSeedProvenance(data: StateData, operation: Operation): Rejection | undefined {
  if (!data.boundedRestore) return undefined
  if (operation.op === 'set/remove') {
    for (const dot of operation.observed_adds ?? []) {
      if (!data.nodes.has(dot)) return rejection('missing_seed_provenance', `set add dot ${dot} predates the checkpoint replay basis`, true)
    }
  }
  if (operation.op === 'comment/append') {
    try {
      const payload = canonicalCommentAppendPayload(operation).payload
      for (const id of [payload.comment_id, payload.parent_id]) {
        if (id !== undefined && !data.comments.has(id)) return rejection('missing_seed_provenance', `comment create ${id} predates the checkpoint replay basis`, true)
      }
    } catch { /* strict protocol/reducer validation reports malformed payloads */ }
  }
  if (operation.op === 'dependency/add' || operation.op === 'dependency/remove') {
    const edgeId = operation.edge?.id ?? operation.edge_id ?? ''
    if (!data.dependencies.has(edgeId) && data.baseTask?.dependencies?.some((edge) => edge.edge_id === edgeId) === true) {
      return rejection('missing_seed_provenance', `dependency edge ${edgeId} predates the checkpoint replay basis`, true)
    }
  }
  return undefined
}

function updateFrontier(data: StateData, node: Node): void {
  data.frontier = sortStrings([...data.frontier.filter((id) => !node.ancestors.has(id)), node.context.event_id])
}

function pendingOrder(left: PendingRecord, right: PendingRecord): number {
  return left.context.created_at === right.context.created_at
    ? compareGoStrings(left.context.event_id, right.context.event_id)
    : left.context.created_at - right.context.created_at
}

function normalizedLifecycleAction(operation: Operation): string | undefined {
  if (operation.op !== 'lifecycle/transition') return undefined
  const decoded = lifecyclePayload(operation)
  if (decoded.error !== undefined) return undefined
  const action = (decoded.payload?.['action'] as string | undefined) ?? 'transition'
  return ['transition', 'defer', 'undefer', 'reopen', 'archive', 'unarchive', 'duplicate-merge', 'supersede'].includes(action)
    ? action
    : undefined
}

function validateAuthorization(operation: Operation, decision: AuthorizationDecision): Rejection | undefined {
  if (decision.outcome === 'unresolved' || (decision.outcome !== 'allow' && decision.outcome !== 'deny')) {
    return rejection('authorization_unresolved', 'authorization decision is unresolved', true)
  }
  if (decision.outcome === 'deny') {
    return rejection('authorization_denied', decision.reason === undefined || decision.reason === ''
      ? 'authorization denied'
      : `authorization denied: ${decision.reason}`)
  }
  let previous = ''
  const available = new Set<AuthorityCapability>()
  for (const capability of decision.capabilities ?? []) {
    if (!CAPABILITIES.includes(capability) || (previous !== '' && compareGoStrings(capability, previous) <= 0)) {
      return rejection('authorization_unresolved', 'capabilities must be sorted, unique, and recognized', true)
    }
    available.add(capability)
    previous = capability
  }
  const required: AuthorityCapability[] = ['mutation']
  if ((operation.op === 'field/set' || operation.op === 'field/clear') && operation.field === 'metadata/manifest.display_alias') {
    required.push('coordination')
  } else if (operation.op === 'claim/grant') {
    required.push('coordination')
  } else if (operation.op === 'delete/purge-marker') {
    required.push('coordination', 'purge')
  } else if (operation.op === 'review/approve' || operation.op === 'review/reject') {
    required.push('review')
  } else if (operation.op === 'gate/respond' || operation.op === 'quality/respond') {
    required.push('gate')
  } else if (operation.op === 'lifecycle/transition') {
    const action = normalizedLifecycleAction(operation)
    if (decision.protected_transition === true || ['reopen', 'archive', 'unarchive', 'duplicate-merge', 'supersede'].includes(action ?? '')) {
      required.push('protected-transition')
    }
  }
  for (const capability of required) {
    if (!available.has(capability)) {
      return rejection('authority_missing', `operation ${JSON.stringify(operation.op)} requires capability ${JSON.stringify(capability)}`)
    }
  }
  return undefined
}

function canonicalRaw(value: JsonValue): string {
  return encodeGoJsonSorted(value)
}

function integerValue(value: JsonValue): number | undefined {
  const literal = value instanceof JsonNumber ? value.literal : typeof value === 'number' ? String(value) : ''
  if (!/^-?(?:0|[1-9][0-9]*)$/.test(literal)) return undefined
  const parsed = Number(literal)
  return Number.isSafeInteger(parsed) ? parsed : undefined
}

function validMetadataKey(key: string): boolean {
  return validIdentifier(key)
}

function normalizeScalar(field: string, value: JsonValue | undefined, clear: boolean): { value?: string; clear?: boolean; error?: Rejection } {
  let kind = SCALAR_FIELDS.get(field)
  if (kind === undefined && field.startsWith('metadata/')) {
    if (!validMetadataKey(field.slice('metadata/'.length))) {
      return { error: rejection('invalid_field', 'metadata key is empty or invalid') }
    }
    kind = 'optional-string'
  }
  if (kind === undefined) return { error: rejection('invalid_field', `field ${JSON.stringify(field)} is not a direct scalar field`) }
  if (clear) {
    if (kind === 'required-string') return { error: rejection('invalid_field', `field ${JSON.stringify(field)} cannot be cleared`) }
    return { value: 'null', clear: true }
  }
  if (value === undefined) return { error: rejection('invalid_value', `field ${JSON.stringify(field)} value: payload is required`) }
  if (kind === 'required-string' || kind === 'optional-string') {
    if (typeof value !== 'string') return { error: rejection('invalid_value', `field ${JSON.stringify(field)} requires a string`) }
    if (kind === 'required-string' && value === '') return { error: rejection('invalid_value', `field ${JSON.stringify(field)} requires a non-empty string`) }
    return { value: encodeGoJson(value), clear: false }
  }
  if (kind === 'bool') {
    return typeof value === 'boolean'
      ? { value: encodeGoJson(value), clear: false }
      : { error: rejection('invalid_value', `field ${JSON.stringify(field)} requires a boolean`) }
  }
  const integer = integerValue(value)
  if (kind === 'priority') {
    return integer !== undefined && ((integer >= 0 && integer <= 4) || integer === 9)
      ? { value: String(integer), clear: false }
      : { error: rejection('invalid_value', `field ${JSON.stringify(field)} requires priority 0..4 or 9`) }
  }
  if (kind === 'nonnegative-int32') {
    return integer !== undefined && integer >= 0 && integer <= 2147483647
      ? { value: String(integer), clear: false }
      : { error: rejection('invalid_value', `field ${JSON.stringify(field)} requires a non-negative int32`) }
  }
  return integer === undefined
    ? { error: rejection('invalid_value', `field ${JSON.stringify(field)} requires Unix seconds`) }
    : { value: String(integer), clear: false }
}

function addRegisterVersion(registers: Map<string, Map<string, ScalarVersion>>, field: string, node: Node, value: string, clear: boolean): void {
  let register = registers.get(field)
  if (register === undefined) {
    register = new Map()
    registers.set(field, register)
  }
  for (const id of register.keys()) if (node.ancestors.has(id)) register.delete(id)
  register.set(node.context.event_id, { ref: versionRef(node.context), value, clear })
}

function registerWinner(register: Map<string, ScalarVersion>): ScalarVersion {
  return [...register.values()].sort((left, right) => compareVersion(right.ref, left.ref))[0] as ScalarVersion
}

function normalizeSetValue(field: string, value: JsonValue | undefined): { value?: string; error?: Rejection } {
  if (!STRING_SET_FIELDS.has(field)) return { error: rejection('invalid_field', `field ${JSON.stringify(field)} is not an observed-remove set`) }
  if (typeof value !== 'string' || value === '') {
    return { error: rejection('invalid_value', `set field ${JSON.stringify(field)} requires a non-empty string`) }
  }
  if (field === 'aliases' && (value.trim() !== value || encoder.encode(value).length > 256 || /[\0\r\n]/.test(value))) {
    return { error: rejection('invalid_value', 'alias must be trimmed and at most 256 bytes') }
  }
  return { value: encodeGoJson(value) }
}

function addSetValue(sets: Map<string, ORSet>, node: Node, field: string, elementId: string, value: string): void {
  let set = sets.get(field)
  if (set === undefined) {
    set = { elements: new Map() }
    sets.set(field, set)
  }
  let element = set.elements.get(elementId)
  if (element === undefined) {
    element = { adds: new Map(), removed: new Map() }
    set.elements.set(elementId, element)
  }
  element.adds.set(node.context.event_id, { ref: versionRef(node.context), value })
}

function removeSetDots(data: StateData, node: Node, field: string, elementId: string, dots: readonly string[]): Rejection | undefined {
  const element = data.sets.get(field)?.elements.get(elementId)
  if (element === undefined) return rejection('invalid_causal_reference', `set element ${JSON.stringify(field)}/${JSON.stringify(elementId)} has no observed adds`)
  for (const dot of dots) {
    if (!element.adds.has(dot)) return rejection('invalid_causal_reference', `event ${dot} is not an add dot for ${JSON.stringify(field)}/${JSON.stringify(elementId)}`)
    if (!node.ancestors.has(dot)) return rejection('invalid_causal_reference', `remove does not causally descend from add dot ${dot}`)
    const parent = data.nodes.get(dot)
    if (parent === undefined || parent.context.operation.op !== 'set/add' || parent.context.operation.field !== field || parent.context.operation.element_id !== elementId) {
      return rejection('invalid_causal_reference', `event ${dot} is not the named set add`)
    }
  }
  for (const dot of dots) element.removed.set(dot, node.context.event_id)
  return undefined
}

function liveSetCandidates(data: StateData, element: SetElement): SetVersion[] {
  const live = [...element.adds].filter(([dot]) => !element.removed.has(dot))
  return live
    .filter(([dot]) => !live.some(([other]) => other !== dot && data.nodes.get(other)?.ancestors.has(dot) === true))
    .map(([, version]) => version)
    .sort((left, right) => compareVersion(right.ref, left.ref))
}

function canonicalEdgeObject(edge: StoredEdge): JsonObject {
  return {
    id: edge.id,
    source: edge.source,
    target: edge.target,
    type: edge.type,
    gate_mode: edge.gate_mode === '' ? undefined : edge.gate_mode,
    metadata: edge.metadata === undefined ? undefined : new RawJson(edge.metadata),
  }
}

function normalizeDependency(data: StateData, operation: Operation): { edge?: StoredEdge; error?: Rejection } {
  const edge = operation.edge
  if (edge === undefined) return { error: rejection('invalid_value', 'dependency/add requires an edge') }
  if (operation.edge_id !== undefined && operation.edge_id !== '' && operation.edge_id !== edge.id) {
    return { error: rejection('invalid_value', 'edge_id does not match edge.id') }
  }
  if (!validIdentifier(edge.id) || edge.source !== data.coordinate.task_id || edge.target.trim() === '' || edge.type.trim() === '') {
    return { error: rejection('invalid_value', 'dependency edge requires stable id, current task source, target, and type') }
  }
  if (edge.metadata !== undefined && (edge.metadata === null || Array.isArray(edge.metadata) || typeof edge.metadata !== 'object' || edge.metadata instanceof JsonNumber || edge.metadata instanceof RawJson)) {
    return { error: rejection('invalid_value', 'dependency metadata must be a JSON object') }
  }
  return { edge: {
    id: edge.id, source: edge.source, target: edge.target, type: edge.type,
    ...(edge.gate_mode === undefined || edge.gate_mode === '' ? {} : { gate_mode: edge.gate_mode }),
    ...(edge.metadata === undefined ? {} : { metadata: canonicalRaw(edge.metadata) }),
  } }
}

function addDependency(data: StateData, node: Node, edge: StoredEdge): void {
  let register = data.dependencies.get(edge.id)
  if (register === undefined) {
    register = { versions: new Map(), removed: new Map() }
    data.dependencies.set(edge.id, register)
  }
  register.versions.set(node.context.event_id, { ref: versionRef(node.context), edge })
}

function removeDependency(data: StateData, node: Node, edgeId: string): Rejection | undefined {
  if (!validIdentifier(edgeId)) return rejection('invalid_value', 'dependency/remove requires a valid edge_id')
  const register = data.dependencies.get(edgeId)
  if (register === undefined) return undefined
  for (const eventId of register.versions.keys()) if (node.ancestors.has(eventId)) register.removed.set(eventId, node.context.event_id)
  return undefined
}

function liveDependencyCandidates(data: StateData, register: DependencyRegister): DependencyVersion[] {
  const live = [...register.versions].filter(([id]) => !register.removed.has(id))
  return live
    .filter(([id]) => !live.some(([other]) => other !== id && data.nodes.get(other)?.ancestors.has(id) === true))
    .map(([, version]) => version)
    .sort((left, right) => compareVersion(right.ref, left.ref))
}

function addStream(data: StateData, kind: StreamKind, node: Node, value: string): void {
  let entries = data.streams.get(kind)
  if (entries === undefined) {
    entries = new Map()
    data.streams.set(kind, entries)
  }
  entries.set(node.context.event_id, {
    stream: kind, version: versionRef(node.context), parents: [...node.parents], value,
  })
}

function objectValue(value: JsonValue | undefined): JsonObject | undefined {
  return value !== undefined && value !== null && !Array.isArray(value) && typeof value === 'object' && !(value instanceof JsonNumber) && !(value instanceof RawJson)
    ? value as JsonObject
    : undefined
}

function optionalString(value: JsonValue | undefined): string | undefined {
  return value === undefined || value === null || value === '' ? undefined : typeof value === 'string' ? value : undefined
}

function lifecyclePayload(operation: Operation): { payload?: JsonObject; canonical?: string; error?: Rejection } {
  const source = objectValue(operation.value)
  if (source === undefined) return { error: rejection('invalid_value', 'lifecycle/transition payload: invalid lifecycle transition: payload is required') }
  const allowed = ['action', 'status', 'status_category', 'workflow_state_id', 'reason', 'close_reason', 'defer_until', 'related_task_id']
  for (const key of Object.keys(source)) {
    if (!allowed.includes(key)) return { error: rejection('invalid_value', `lifecycle/transition payload: invalid lifecycle transition: json: unknown field ${JSON.stringify(key)}`) }
  }
  for (const field of ['action', 'status', 'status_category', 'workflow_state_id', 'reason', 'close_reason', 'related_task_id']) {
    const value = source[field]
    if (value !== undefined && value !== null && typeof value !== 'string') {
      return { error: rejection('invalid_value', `lifecycle/transition payload: invalid lifecycle transition: ${field} must be a string`) }
    }
  }
  const defer = source['defer_until'] === undefined || source['defer_until'] === null ? undefined : integerValue(source['defer_until'] as JsonValue)
  if (source['defer_until'] !== undefined && source['defer_until'] !== null && defer === undefined) {
    return { error: rejection('invalid_value', 'lifecycle/transition payload: invalid lifecycle transition: defer_until must be an integer') }
  }
  const action = optionalString(source['action'])
  const status = optionalString(source['status'])
  const category = optionalString(source['status_category'])
  const workflow = optionalString(source['workflow_state_id'])
  const reason = optionalString(source['reason'])
  const closeReason = optionalString(source['close_reason'])
  const related = optionalString(source['related_task_id'])
  const payload: JsonObject = {
    action,
    status,
    status_category: category,
    workflow_state_id: workflow,
    reason,
    close_reason: closeReason,
    defer_until: defer,
    related_task_id: related,
  }
  return { payload, canonical: encodeGoJson(payload) }
}

function causalRegisterWinner(register: Map<string, ScalarVersion> | undefined, node: Node): ScalarVersion | undefined {
  if (register === undefined) return undefined
  const candidates = [...register.values()].filter((candidate) => node.ancestors.has(candidate.ref.event_id))
  return candidates.sort((left, right) => compareVersion(right.ref, left.ref))[0]
}

function decodedRegisterString(version: ScalarVersion | undefined): string {
  if (version === undefined || version.clear) return ''
  const value = parseJsonPreservingNumbers(version.value)
  return typeof value === 'string' ? value : ''
}

const LIFECYCLE_ACTIONS: readonly string[] = [
  'transition', 'defer', 'undefer', 'reopen', 'archive', 'unarchive', 'duplicate-merge', 'supersede',
]
const RESERVED_TERMINAL_STATUSES: readonly string[] = ['duplicate', 'superseded', 'purged']
const PURGED_STATUS = 'purged'

interface RegisterEffect {
  field: string
  value: string
  clear: boolean
}

function setEffect(field: string, value: string): RegisterEffect {
  return { field, value, clear: false }
}

function clearRegisterEffect(field: string): RegisterEffect {
  return { field, value: 'null', clear: true }
}

function applyRegisterEffects(data: StateData, node: Node, effects: readonly RegisterEffect[]): void {
  for (const effect of effects) addRegisterVersion(data.registers, effect.field, node, effect.value, effect.clear)
}

// The causal lifecycle state a guard or a validation reads. It mirrors Go's
// causalLifecycleState: seeded from the restored checkpoint's task, then
// overwritten by the causally visible register writes, with purge recorded as
// an operation that was witnessed rather than as a status a later write could
// overwrite.
interface CausalLifecycleState {
  status: string
  statusCategory: string
  deferUntil?: number
  archivedAt?: number
  deletedAt?: number
  recoverUntil?: number
  duplicateOf: string
  supersededBy: string
  purged: boolean
}

const LIFECYCLE_SCALAR_FIELDS: readonly string[] = [
  'defer_until', 'archived_at', 'recover_until', 'duplicate_of', 'superseded_by',
]

interface CausalWrite {
  effect: RegisterEffect
  node: Node
}

// Mirrors Go causalWriteWinner. Deliberately stricter than
// causalRegisterWinner: a write that another visible write causally dominates
// is not a candidate at all. Go draws the same distinction (causalWriteWinner
// for the lifecycle state, causalRegisterWinner for the claim/review/session
// registers), and it is not cosmetic — created_at is signer-chosen, so a
// backdated ancestor would otherwise outrank the descendant that overwrote it.
function causalWriteWinner(writes: readonly CausalWrite[]): CausalWrite {
  const candidates = writes.filter((candidate) => !writes.some((other) =>
    other !== candidate && other.node.ancestors.has(candidate.node.context.event_id)))
  return [...candidates].sort((left, right) =>
    compareVersion(versionRef(right.node.context), versionRef(left.node.context)))[0] as CausalWrite
}

// Mirrors Go lifecycleHistoryEffects. This re-derives an ancestor's lifecycle
// effects from the operation itself rather than reading them out of the
// registers, and that distinction is load-bearing: addRegisterVersion prunes a
// version as soon as a causal descendant overwrites the field, so a restore
// erases the soft delete's register entry that a concurrent sibling still has
// to see. Only the operation stream remembers what every branch witnessed.
function lifecycleHistoryEffects(node: Node): RegisterEffect[] {
  const operation = node.context.operation
  switch (operation.op) {
    case 'lifecycle/transition': {
      const decoded = lifecyclePayload(operation)
      if (decoded.payload === undefined) return []
      const action = (decoded.payload['action'] as string | undefined) ?? 'transition'
      if (!LIFECYCLE_ACTIONS.includes(action)) return []
      return lifecycleEffects(decoded.payload, action, node.context.created_at)
    }
    case 'delete/soft': {
      const decoded = deletePayload(operation)
      if (decoded.error !== undefined) return []
      return [
        setEffect('deleted_at', String(node.context.created_at)),
        decoded.recoverUntil === undefined
          ? clearRegisterEffect('recover_until')
          : setEffect('recover_until', String(decoded.recoverUntil)),
      ]
    }
    case 'delete/restore':
      return [clearRegisterEffect('deleted_at'), clearRegisterEffect('recover_until')]
    case 'delete/purge-marker':
      return purgeEffects(node.context.created_at)
    case 'field/set':
    case 'field/clear': {
      const field = operation.field ?? ''
      if (!LIFECYCLE_SCALAR_FIELDS.includes(field)) return []
      const normalized = normalizeScalar(field, operation.value, operation.op === 'field/clear')
      // Unreachable for an applied ancestor: an invalid scalar never became
      // one. Go raises it as a derivation error for the same reason.
      if (normalized.error !== undefined) return []
      return [{ field, value: normalized.value as string, clear: normalized.clear === true }]
    }
    default:
      return []
  }
}

function causalEffectNumber(effect: RegisterEffect | undefined, fallback: number | undefined): number | undefined {
  if (effect === undefined) return fallback
  if (effect.clear) return undefined
  const value = parseJsonPreservingNumbers(effect.value)
  const numeric = value instanceof JsonNumber ? Number(value.literal) : value
  return typeof numeric === 'number' ? numeric : undefined
}

function causalEffectText(effect: RegisterEffect | undefined, fallback: string): string {
  if (effect === undefined) return fallback
  if (effect.clear) return ''
  const value = parseJsonPreservingNumbers(effect.value)
  return typeof value === 'string' ? value : ''
}

function causalLifecycleState(data: StateData, node: Node): CausalLifecycleState {
  const base = data.baseTask
  const writes = new Map<string, CausalWrite[]>()
  let purged = (base?.status ?? '').toLowerCase() === PURGED_STATUS
  for (const eventId of sortStrings(node.ancestors)) {
    const ancestor = data.nodes.get(eventId)
    if (ancestor === undefined) continue
    for (const effect of lifecycleHistoryEffects(ancestor)) {
      const list = writes.get(effect.field)
      if (list === undefined) writes.set(effect.field, [{ effect, node: ancestor }])
      else list.push({ effect, node: ancestor })
    }
    if (ancestor.context.operation.op === 'delete/purge-marker') purged = true
  }
  const winner = (field: string): RegisterEffect | undefined => {
    const list = writes.get(field)
    return list === undefined ? undefined : causalWriteWinner(list).effect
  }
  return {
    status: causalEffectText(winner('status'), base?.status ?? ''),
    statusCategory: causalEffectText(winner('status_category'), base?.status_category ?? ''),
    deferUntil: causalEffectNumber(winner('defer_until'), base?.defer_until),
    archivedAt: causalEffectNumber(winner('archived_at'), base?.archived_at),
    deletedAt: causalEffectNumber(winner('deleted_at'), base?.deleted_at),
    recoverUntil: causalEffectNumber(winner('recover_until'), base?.recover_until),
    duplicateOf: causalEffectText(winner('duplicate_of'), base?.duplicate_of ?? ''),
    supersededBy: causalEffectText(winner('superseded_by'), base?.superseded_by ?? ''),
    purged,
  }
}

function isReservedTerminalStatus(status: string): boolean {
  return RESERVED_TERMINAL_STATUSES.includes(status.trim().toLowerCase())
}

function nonTerminalDestination(status: string, category: string): boolean {
  return status.trim() !== '' && STATUS_CATEGORIES.includes(category as StatusCategory) &&
    category !== 'completed' && category !== 'canceled' && !isReservedTerminalStatus(status)
}

// Mirrors Go validateLifecycleTransition, message for message: the refusal
// wording is part of the contract a port has to reproduce, not an
// implementation detail.
function validateLifecycleTransition(
  current: CausalLifecycleState, payload: JsonObject, action: string, createdAt: number,
): string | undefined {
  if (current.purged) return 'purged task is terminal'
  const status = (payload['status'] as string | undefined) ?? ''
  const category = (payload['status_category'] as string | undefined) ?? ''
  const workflow = (payload['workflow_state_id'] as string | undefined) ?? ''
  const deferUntil = payload['defer_until'] as number | undefined
  const related = (payload['related_task_id'] as string | undefined) ?? ''

  const requireDestination = (): string | undefined =>
    status.trim() === '' || !STATUS_CATEGORIES.includes(category as StatusCategory)
      ? 'status and valid status_category are required'
      : undefined
  const forbidDestination = (): string | undefined =>
    status !== '' || category !== '' || workflow !== ''
      ? `status, status_category, and workflow_state_id are not valid for ${action}`
      : undefined
  const forbidAuxiliary = (allowDefer: boolean, allowRelated: boolean): string | undefined => {
    if (!allowDefer && deferUntil !== undefined) return `defer_until is not valid for ${action}`
    if (!allowRelated && related !== '') return `related_task_id is not valid for ${action}`
    return undefined
  }

  switch (action) {
    case 'transition':
      return requireDestination() ?? forbidAuxiliary(false, false) ??
        (isReservedTerminalStatus(current.status)
          ? `reserved terminal status ${JSON.stringify(current.status)} cannot transition`
          : undefined)
    case 'defer': {
      const destination = requireDestination()
      if (destination !== undefined) return destination
      if (status !== 'deferred' || category !== 'backlog') {
        return 'defer requires status deferred and status_category backlog'
      }
      if (deferUntil === undefined || deferUntil <= createdAt) {
        return 'defer_until must be after the operation timestamp'
      }
      if (current.statusCategory === 'completed' || current.statusCategory === 'canceled' ||
        isReservedTerminalStatus(current.status)) {
        return 'terminal task cannot be deferred'
      }
      return forbidAuxiliary(true, false)
    }
    case 'undefer': {
      const destination = requireDestination()
      if (destination !== undefined) return destination
      if (current.status !== 'deferred') return 'undefer requires a causally current deferred state'
      if (!nonTerminalDestination(status, category) || status === 'deferred') {
        return 'undefer destination must be a non-terminal, non-deferred state'
      }
      return forbidAuxiliary(false, false)
    }
    case 'reopen': {
      const destination = requireDestination()
      if (destination !== undefined) return destination
      if (current.statusCategory !== 'completed' && current.statusCategory !== 'canceled') {
        return 'reopen requires a causally current completed or canceled state'
      }
      if (isReservedTerminalStatus(current.status)) {
        return `reserved terminal status ${JSON.stringify(current.status)} cannot be reopened`
      }
      if (!nonTerminalDestination(status, category) || status === 'deferred') {
        return 'reopen destination must be a non-terminal, non-deferred state'
      }
      return forbidAuxiliary(false, false)
    }
    case 'archive':
      return forbidDestination() ?? forbidAuxiliary(false, false) ??
        (current.archivedAt !== undefined ? 'task is already archived' : undefined)
    case 'unarchive':
      return forbidDestination() ?? forbidAuxiliary(false, false) ??
        (current.archivedAt === undefined ? 'task is not archived' : undefined)
    case 'duplicate-merge': {
      const destination = requireDestination()
      if (destination !== undefined) return destination
      if (status !== 'duplicate' || category !== 'canceled' || !validIdentifier(related)) {
        return 'duplicate-merge requires duplicate/canceled and related_task_id'
      }
      if (current.duplicateOf !== '' && current.duplicateOf !== related) {
        return 'task is already linked to a different duplicate target'
      }
      return forbidAuxiliary(false, true)
    }
    case 'supersede': {
      const destination = requireDestination()
      if (destination !== undefined) return destination
      if (status !== 'superseded' || category !== 'canceled' || !validIdentifier(related)) {
        return 'supersede requires superseded/canceled and related_task_id'
      }
      if (current.supersededBy !== '' && current.supersededBy !== related) {
        return 'task is already linked to a different superseding target'
      }
      return forbidAuxiliary(false, true)
    }
    default:
      return undefined
  }
}

// Mirrors Go transitionEffects. The category switch is exhaustive on purpose:
// a started destination leaves an existing close where it is, and only a
// destination that is neither started nor terminal clears it. Reopen clears
// the close explicitly, which is what makes it a reversal rather than a
// relabelling.
function transitionEffects(payload: JsonObject, createdAt: number): RegisterEffect[] {
  const status = (payload['status'] as string | undefined) ?? ''
  const category = (payload['status_category'] as string | undefined) ?? ''
  const reason = (payload['reason'] as string | undefined) ?? ''
  const effects: RegisterEffect[] = [
    setEffect('status', encodeGoJson(status)),
    setEffect('status_category', encodeGoJson(category)),
    setEffect('workflow_state_id', encodeGoJson((payload['workflow_state_id'] as string | undefined) ?? '')),
    setEffect('status_reason', encodeGoJson(reason)),
  ]
  if (category === 'started') {
    effects.push(setEffect('started_at', String(createdAt)))
  } else if (category === 'completed' || category === 'canceled') {
    const closeReason = (payload['close_reason'] as string | undefined) ?? ''
    effects.push(
      setEffect('closed_at', String(createdAt)),
      setEffect('close_reason', encodeGoJson(closeReason === '' ? reason : closeReason)),
    )
  } else {
    effects.push(clearRegisterEffect('closed_at'), clearRegisterEffect('close_reason'))
  }
  if (status.toLowerCase() === 'blocked') effects.push(setEffect('blocked_at', String(createdAt)))
  return effects
}

// Mirrors Go lifecycleEffects.
function lifecycleEffects(payload: JsonObject, action: string, createdAt: number): RegisterEffect[] {
  if (action === 'archive') return [setEffect('archived_at', String(createdAt))]
  if (action === 'unarchive') return [clearRegisterEffect('archived_at')]

  const effects = transitionEffects(payload, createdAt)
  switch (action) {
    case 'defer':
      effects.push(setEffect('defer_until', String(payload['defer_until'] as number)))
      break
    case 'undefer':
      effects.push(clearRegisterEffect('defer_until'))
      break
    case 'reopen':
      effects.push(
        clearRegisterEffect('defer_until'), clearRegisterEffect('closed_at'), clearRegisterEffect('close_reason'),
      )
      break
    case 'duplicate-merge':
      effects.push(setEffect('duplicate_of', encodeGoJson(payload['related_task_id'] as string)))
      break
    case 'supersede':
      effects.push(setEffect('superseded_by', encodeGoJson(payload['related_task_id'] as string)))
      break
    default:
      break
  }
  return effects
}

function purgeEffects(createdAt: number): RegisterEffect[] {
  return transitionEffects(
    { status: PURGED_STATUS, status_category: 'canceled', reason: PURGED_STATUS }, createdAt,
  )
}

function addLifecycleEffects(data: StateData, node: Node, payload: JsonObject): Rejection | undefined {
  const action = (payload['action'] as string | undefined) ?? 'transition'
  if (!LIFECYCLE_ACTIONS.includes(action)) {
    return rejection('invalid_value', `lifecycle/transition payload: invalid lifecycle transition: unknown lifecycle action ${JSON.stringify(action)}`)
  }
  const current = causalLifecycleState(data, node)
  const invalid = validateLifecycleTransition(current, payload, action, node.context.created_at)
  if (invalid !== undefined) return rejection('illegal_transition', `lifecycle/transition payload: ${invalid}`)
  applyRegisterEffects(data, node, lifecycleEffects(payload, action, node.context.created_at))
  return undefined
}

function deletePayload(operation: Operation): { canonical?: string; recoverUntil?: number; reason?: string; error?: Rejection } {
  const message = operation.op === 'delete/soft'
    ? 'delete recovery deadline must be in the future'
    : operation.op === 'delete/restore' ? 'invalid delete restore payload' : 'purge marker requires reason'
  const allowed = operation.op === 'delete/soft' ? ['reason', 'recover_until'] : ['reason']
  const decoded = payloadObject(operation, allowed, message)
  if (decoded.error !== undefined) return { error: decoded.error }
  const source = decoded.source as JsonObject
  const reason = optionalString(source['reason']) ?? ''
  // Go reports the decoder's own wording here. The port states the same
  // refusal in the same shape the lifecycle payload port already uses rather
  // than fabricating a Go decoder string it cannot reproduce faithfully.
  if (source['reason'] !== undefined && source['reason'] !== null && typeof source['reason'] !== 'string') {
    return { error: rejection('invalid_value', `${operation.op} payload: ${message}: reason must be a string`) }
  }
  if (operation.op === 'delete/purge-marker') {
    // Reason has no omitempty in Go, so the canonical body always carries it.
    return { canonical: encodeGoJson({ reason }), reason }
  }
  if (operation.op === 'delete/restore') return { canonical: encodeGoJson({ reason: reason === '' ? undefined : reason }), reason }
  const raw = source['recover_until']
  const recoverUntil = raw === undefined || raw === null ? undefined : integerValue(raw as JsonValue)
  if (raw !== undefined && raw !== null && recoverUntil === undefined) {
    return { error: rejection('invalid_value', `${operation.op} payload: ${message}: recover_until must be an integer`) }
  }
  return {
    canonical: encodeGoJson({ reason: reason === '' ? undefined : reason, recover_until: recoverUntil }),
    recoverUntil,
    reason,
  }
}

// Mirrors Go reduceDelete. The delete family is the reason a browser can agree
// with the CLI about a task that no longer exists: soft delete is a recoverable
// door, restore is only legal inside the window the delete named, and a purge
// marker past that window is terminal.
function reduceDelete(data: StateData, node: Node): Rejection | undefined {
  const operation = node.context.operation
  const decoded = deletePayload(operation)
  if (decoded.error !== undefined) return decoded.error
  const current = causalLifecycleState(data, node)
  const createdAt = node.context.created_at

  if (operation.op === 'delete/soft') {
    if (decoded.recoverUntil !== undefined && decoded.recoverUntil <= createdAt) {
      return rejection('invalid_value', 'delete/soft payload: delete recovery deadline must be in the future')
    }
    applyRegisterEffects(data, node, [
      setEffect('deleted_at', String(createdAt)),
      decoded.recoverUntil === undefined
        ? clearRegisterEffect('recover_until')
        : setEffect('recover_until', String(decoded.recoverUntil)),
    ])
  } else if (operation.op === 'delete/restore') {
    if (current.deletedAt === undefined) {
      return rejection('illegal_transition', 'delete/restore requires an active causal delete/soft')
    }
    if (current.recoverUntil !== undefined && createdAt >= current.recoverUntil) {
      return rejection('illegal_transition', 'delete recovery deadline has elapsed')
    }
    applyRegisterEffects(data, node, [clearRegisterEffect('deleted_at'), clearRegisterEffect('recover_until')])
  } else {
    if ((decoded.reason ?? '').trim() === '') {
      return rejection('invalid_value', 'delete/purge-marker payload: purge marker requires reason')
    }
    if (current.deletedAt === undefined) {
      return rejection('illegal_transition', 'purge marker requires an active causal delete/soft')
    }
    if (current.recoverUntil === undefined) {
      return rejection('illegal_transition', 'purge marker requires a recovery deadline')
    }
    if (createdAt < current.recoverUntil) {
      return rejection('illegal_transition', 'purge marker recovery period has not elapsed')
    }
    applyRegisterEffects(data, node, purgeEffects(createdAt))
  }
  addStream(data, 'delete', node, decoded.canonical as string)
  return undefined
}

function claimRequest(operation: Operation): { canonical?: string; error?: Rejection } {
  const source = objectValue(operation.value)
  if (source === undefined) return { error: rejection('invalid_value', 'claim/request payload: claim request requires worker') }
  for (const key of Object.keys(source)) {
    if (key !== 'worker' && key !== 'lease_id') return { error: rejection('invalid_value', `claim/request payload: claim request requires worker: json: unknown field ${JSON.stringify(key)}`) }
  }
  const worker = optionalString(source['worker']) ?? ''
  const lease = optionalString(source['lease_id'])
  if (!validIdentifier(worker)) return { error: rejection('invalid_value', 'claim/request payload: claim request requires worker') }
  return { canonical: encodeGoJson({ worker, lease_id: lease }) }
}

function payloadObject(operation: Operation, allowed: readonly string[], message: string): { source?: JsonObject; error?: Rejection } {
  const source = objectValue(operation.value)
  if (source === undefined) return { error: rejection('invalid_value', `${operation.op} payload: ${message}`) }
  for (const key of Object.keys(source)) {
    if (!allowed.includes(key)) {
      return { error: rejection('invalid_value', `${operation.op} payload: ${message}: json: unknown field ${JSON.stringify(key)}`) }
    }
  }
  return { source }
}

function stringField(source: JsonObject, field: string): string {
  const value = source[field]
  return typeof value === 'string' ? value : ''
}

function stringArrayField(source: JsonObject, field: string): string[] | undefined {
  const value = source[field]
  return Array.isArray(value) && value.every((item) => typeof item === 'string') ? value as string[] : undefined
}

function canonicalArtifacts(value: JsonValue | undefined): TaskArtifact[] | undefined {
  if (value === undefined || value === null) return undefined
  if (!Array.isArray(value)) return undefined
  const artifacts: TaskArtifact[] = []
  for (const item of value) {
    const object = objectValue(item)
    if (object === undefined || typeof object['url'] !== 'string' || typeof object['sha256'] !== 'string') return undefined
    artifacts.push(object as unknown as TaskArtifact)
  }
  return artifacts
}

function reduceCheckpoint(data: StateData, node: Node): Rejection | undefined {
  const decoded = payloadObject(node.context.operation, ['id', 'status', 'actor', 'summary', 'evidence'], 'checkpoint requires id and summary')
  if (decoded.error !== undefined) return decoded.error
  const source = decoded.source as JsonObject
  const id = stringField(source, 'id')
  const summary = stringField(source, 'summary')
  const evidence = canonicalArtifacts(source['evidence'])
  if (!validIdentifier(id) || summary.trim() === '' || (source['evidence'] !== undefined && evidence === undefined)) {
    return rejection('invalid_value', 'checkpoint/append payload: checkpoint requires id and summary')
  }
  addStream(data, 'checkpoint', node, encodeGoJson({
    id, status: optionalString(source['status']), actor: optionalString(source['actor']), summary,
    evidence: evidence?.map(encodeArtifact),
  }))
  return undefined
}

function reduceClaim(data: StateData, node: Node): Rejection | undefined {
  const operation = node.context.operation
  if (operation.op === 'claim/request') {
    const decoded = claimRequest(operation)
    if (decoded.error !== undefined) return decoded.error
    addStream(data, 'claim', node, decoded.canonical as string)
    return undefined
  }
  if (operation.op === 'claim/grant') {
    const decoded = payloadObject(operation, ['worker', 'lease_id', 'expires_at', 'request_event_id', 'frontier'], 'claim grant requires worker, lease, future expiry, and request event')
    if (decoded.error !== undefined) return decoded.error
    const source = decoded.source as JsonObject
    const worker = stringField(source, 'worker')
    const lease = stringField(source, 'lease_id')
    const expires = integerValue(source['expires_at'] as JsonValue)
    const requestId = stringField(source, 'request_event_id')
    const frontierIds = stringArrayField(source, 'frontier')
    if (!validIdentifier(worker) || !validIdentifier(lease) || expires === undefined || expires <= node.context.created_at || !/^[0-9a-f]{64}$/.test(requestId) || frontierIds === undefined) {
      return rejection('invalid_value', 'claim/grant payload: claim grant requires worker, lease, future expiry, and request event')
    }
    if (!node.ancestors.has(requestId)) return rejection('invalid_causal_reference', `claim grant does not descend from request ${requestId}`)
    const requestNode = data.nodes.get(requestId)
    const requestSource = requestNode === undefined ? undefined : objectValue(requestNode.context.operation.value)
    if (requestNode?.context.operation.op !== 'claim/request' || requestSource === undefined || stringField(requestSource, 'worker') !== worker) {
      return rejection('invalid_causal_reference', 'claim grant request does not match worker')
    }
    for (const id of frontierIds) if (!node.ancestors.has(id)) return rejection('invalid_causal_reference', `claim frontier event ${id} is not causal`)
    addRegisterVersion(data.registers, 'assignee', node, encodeGoJson(worker), false)
    addRegisterVersion(data.registers, 'claimed_at', node, String(node.context.created_at), false)
    addStream(data, 'claim', node, encodeGoJson({ worker, lease_id: lease, expires_at: expires, request_event_id: requestId, frontier: frontierIds }))
    return undefined
  }
  const decoded = payloadObject(operation, ['worker', 'lease_id', 'reason'], 'claim release requires worker and lease')
  if (decoded.error !== undefined) return decoded.error
  const source = decoded.source as JsonObject
  const worker = stringField(source, 'worker')
  const lease = stringField(source, 'lease_id')
  if (!validIdentifier(worker) || !validIdentifier(lease)) return rejection('invalid_value', 'claim/release payload: claim release requires worker and lease')
  const current = causalRegisterWinner(data.registers.get('assignee'), node)
  if (current === undefined || current.clear) return rejection('illegal_transition', 'claim release requires an active causal claim')
  if (decodedRegisterString(current) !== worker) return rejection('illegal_transition', 'claim release worker does not hold the causal claim')
  addRegisterVersion(data.registers, 'assignee', node, 'null', true)
  addRegisterVersion(data.registers, 'claimed_at', node, 'null', true)
  addStream(data, 'claim', node, encodeGoJson({ worker, lease_id: lease, reason: optionalString(source['reason']) }))
  return undefined
}

function reduceReview(data: StateData, node: Node): Rejection | undefined {
  const operation = node.context.operation
  if (operation.op === 'review/request') {
    const decoded = payloadObject(operation, ['reviewer', 'requirements'], 'review request requires unique requirements')
    if (decoded.error !== undefined) return decoded.error
    const source = decoded.source as JsonObject
    const requirements = stringArrayField(source, 'requirements')
    if (requirements === undefined || new Set(requirements).size !== requirements.length || requirements.some((value) => !validIdentifier(value))) {
      return rejection('invalid_value', 'review/request payload: review request requires unique requirements')
    }
    const reviewer = optionalString(source['reviewer'])
    const review: TaskReview = { required: true, ...(requirements.length === 0 ? {} : { requirements: [...requirements] }), ...(reviewer === undefined ? {} : { reviewer }), state: 'requested' }
    addRegisterVersion(data.registers, 'review', node, encodeGoJson(review as unknown as JsonValue), false)
    addRegisterVersion(data.registers, 'reviewed_at', node, String(node.context.created_at), false)
    addStream(data, 'review', node, encodeGoJson({ reviewer, requirements }))
    return undefined
  }
  const decoded = payloadObject(operation, ['reviewer', 'reason'], 'review decision requires reviewer')
  if (decoded.error !== undefined) return decoded.error
  const source = decoded.source as JsonObject
  const reviewer = stringField(source, 'reviewer')
  if (!validIdentifier(reviewer)) return rejection('invalid_value', `${operation.op} payload: review decision requires reviewer`)
  const current = causalRegisterWinner(data.registers.get('review'), node)
  if (current === undefined) return rejection('illegal_transition', 'review decision requires a causal review request')
  const prior = objectValue(parseJsonPreservingNumbers(current.value))
  if (prior === undefined) return rejection('illegal_transition', 'review decision requires a causal review request')
  const review: TaskReview = {
    ...(prior['required'] === true ? { required: true } : {}),
    ...(Array.isArray(prior['requirements']) ? { requirements: prior['requirements'] as string[] } : {}),
    reviewer,
    state: operation.op === 'review/approve' ? 'approved' : 'rejected',
  }
  addRegisterVersion(data.registers, 'review', node, encodeGoJson(review as unknown as JsonValue), false)
  addRegisterVersion(data.registers, 'reviewed_at', node, String(node.context.created_at), false)
  addStream(data, 'review', node, encodeGoJson({ reviewer, reason: optionalString(source['reason']) }))
  return undefined
}

function reduceQuality(data: StateData, node: Node): Rejection | undefined {
  const operation = node.context.operation
  const decoded = payloadObject(operation, ['state', 'source', 'reason', 'evidence'], 'quality gate requires a state and valid evidence')
  if (decoded.error !== undefined) return decoded.error
  const source = decoded.source as JsonObject
  const state = stringField(source, 'state')
  const sourceName = stringField(source, 'source')
  const evidence = canonicalArtifacts(source['evidence'])
  if (state.trim() === '' || (source['evidence'] !== undefined && evidence === undefined)) {
    return rejection('invalid_value', `${operation.op} payload: quality gate requires a state and valid evidence`)
  }
  const gate: TaskQualityGate = { required: true, state, ...(optionalString(source['reason']) === undefined ? {} : { reason: stringField(source, 'reason') }) }
  if (operation.op === 'quality/require') {
    if (sourceName.trim() !== '' || (evidence?.length ?? 0) !== 0) return rejection('invalid_value', 'a quality requirement has no source or evidence; use quality/respond')
  } else {
    if (sourceName.trim() === '') return rejection('invalid_value', 'a quality response requires the source that decided')
    gate.source = sourceName
    gate.checked_at = node.context.created_at
    if ((evidence?.length ?? 0) !== 0) gate.evidence = evidence
  }
  addRegisterVersion(data.registers, 'quality_gate', node, encodeGoJson(gate as unknown as JsonValue), false)
  addStream(data, 'quality', node, encodeGoJson({ state, source: optionalString(source['source']), reason: optionalString(source['reason']), evidence: evidence?.map(encodeArtifact) }))
  return undefined
}

function reduceGate(data: StateData, node: Node): Rejection | undefined {
  let canonical: ReturnType<typeof canonicalGateResponseV1>
  try {
    canonical = canonicalGateResponseV1(node.context.operation.value)
  } catch (error) {
    return rejection('invalid_value', `gate/respond payload: invalid canonical gate response: ${error instanceof Error ? error.message : String(error)}`)
  }
  const response = canonical.response
  const gate: TaskQualityGate = {
    required: true, state: response.decision, source: node.context.signer,
    ...(response.detail === undefined ? {} : { reason: response.detail }),
    checked_at: node.context.created_at,
  }
  addRegisterVersion(data.registers, 'quality_gate', node, encodeGoJson(gate as unknown as JsonValue), false)
  addStream(data, 'gate', node, encodeGoJson(canonical.value))
  return undefined
}

function nodeHasCapability(node: Node, capability: AuthorityCapability): boolean {
  return node.authority.capabilities?.includes(capability) === true
}

function hasCausalDelete(comment: StoredComment, node: Node): boolean {
  for (const [revisionId, revision] of comment.revisions) {
    if (revision.payload.action === 'delete' && node.ancestors.has(revisionId)) return true
  }
  return false
}

function reduceComment(data: StateData, node: Node): Rejection | undefined {
  let canonical: ReturnType<typeof canonicalCommentAppendPayload>
  try {
    canonical = canonicalCommentAppendPayload(node.context.operation)
  } catch (error) {
    return rejection('invalid_value', `comment/append payload: invalid typed comment: ${error instanceof Error ? error.message : String(error)}`)
  }
  const payload = canonical.payload
  if (payload.action === 'create') {
    if (data.comments.has(node.context.event_id)) {
      return rejection('invalid_value', `comment create ID ${node.context.event_id} already exists`)
    }
    const parentId = payload.parent_id
    if (parentId !== undefined) {
      const parent = data.comments.get(parentId)
      if (parent === undefined || parent.mode !== 'comment') {
        return rejection('invalid_causal_reference', `comment parent ${parentId} is not a comment create`)
      }
      if (!node.ancestors.has(parentId)) return rejection('invalid_causal_reference', `comment create does not descend from parent ${parentId}`)
    }
    const imported = node.context.operation.import
    if (imported?.source_id !== undefined && imported.source_id !== '') {
      for (const existing of data.comments.values()) {
        const identity = existing.imported
        if (identity?.['source'] === imported.source && identity['source_id'] === imported.source_id) {
          return rejection('invalid_value', `duplicate imported comment identity ${imported.source}/${imported.source_id}`)
        }
      }
    }
    const importValue = node.context.operation.import === undefined
      ? undefined
      : jsonClone(node.context.operation.import as unknown as JsonObject) as JsonObject
    data.comments.set(node.context.event_id, {
      id: node.context.event_id,
      mode: payload.mode,
      ...(payload.parent_id === undefined ? {} : { parentId: payload.parent_id }),
      creator: node.context.signer,
      createdAt: node.context.created_at,
      ...(payload.asserted_author === undefined ? {} : { assertedAuthor: payload.asserted_author }),
      ...(payload.asserted_created_at === undefined ? {} : { assertedCreatedAt: payload.asserted_created_at }),
      ...(importValue === undefined ? {} : { imported: importValue }),
      revisions: new Map([[node.context.event_id, {
        payload: { ...payload, ...(payload.evidence === undefined ? {} : { evidence: payload.evidence.map((artifact) => ({ ...artifact })) }) },
        version: versionRef(node.context), moderated: false,
        ...(importValue === undefined ? {} : { imported: importValue }),
      }]]),
    })
  } else {
    const target = payload.comment_id ?? ''
    const comment = data.comments.get(target)
    if (comment === undefined || comment.mode !== 'comment') {
      return rejection('invalid_causal_reference', `comment target ${target} is not an editable comment create`)
    }
    if (!node.ancestors.has(target)) {
      return rejection('invalid_causal_reference', `comment revision does not descend from create ${target}`)
    }
    const moderated = node.context.signer !== comment.creator
    if (moderated && !node.trustedReplay && !nodeHasCapability(node, 'comment-moderation')) {
      return rejection('authority_missing', 'comment revision by non-creator requires capability "comment-moderation"')
    }
    if (payload.action === 'edit' && hasCausalDelete(comment, node)) {
      return rejection('illegal_transition', 'comment edit cannot causally follow a delete')
    }
    comment.revisions.set(node.context.event_id, {
      payload: { ...payload, ...(payload.evidence === undefined ? {} : { evidence: payload.evidence.map((artifact) => ({ ...artifact })) }) },
      version: versionRef(node.context), moderated,
    })
  }
  addStream(data, 'comment', node, encodeGoJson(canonical.value))
  return undefined
}

function reduceOperation(data: StateData, node: Node): Rejection | undefined {
  const operation = node.context.operation
  // Both guards precede the dispatch exactly as they do in Go: they are
  // properties of the task, not of the operation being folded, so a comment
  // or a gate response on a purged or soft-deleted task is refused in the same
  // words as a field write.
  const lifecycle = causalLifecycleState(data, node)
  if (lifecycle.purged) return rejection('illegal_transition', 'purged task is terminal')
  if (lifecycle.deletedAt !== undefined && operation.op !== 'delete/restore' && operation.op !== 'delete/purge-marker') {
    return rejection('illegal_transition', 'deleted task only accepts restore or purge-marker operations')
  }
  switch (operation.op) {
    case 'field/set':
    case 'field/clear': {
      const normalized = normalizeScalar(operation.field ?? '', operation.value, operation.op === 'field/clear')
      if (normalized.error !== undefined) return normalized.error
      addRegisterVersion(data.registers, operation.field ?? '', node, normalized.value as string, normalized.clear === true)
      if (operation.field === 'notes') addStream(data, 'note', node, normalized.value as string)
      return undefined
    }
    case 'set/add': {
      const normalized = normalizeSetValue(operation.field ?? '', operation.value)
      if (normalized.error !== undefined) return normalized.error
      addSetValue(data.sets, node, operation.field ?? '', operation.element_id ?? '', normalized.value as string)
      return undefined
    }
    case 'set/remove':
      return removeSetDots(data, node, operation.field ?? '', operation.element_id ?? '', operation.observed_adds ?? [])
    case 'dependency/add': {
      const normalized = normalizeDependency(data, operation)
      if (normalized.error !== undefined) return normalized.error
      addDependency(data, node, normalized.edge as StoredEdge)
      return undefined
    }
    case 'dependency/remove':
      return removeDependency(data, node, operation.edge_id ?? '')
    case 'checkpoint/append':
      return reduceCheckpoint(data, node)
    case 'lifecycle/transition': {
      const decoded = lifecyclePayload(operation)
      if (decoded.error !== undefined) return decoded.error
      const effectError = addLifecycleEffects(data, node, decoded.payload as JsonObject)
      if (effectError !== undefined) return effectError
      addStream(data, 'lifecycle', node, decoded.canonical as string)
      return undefined
    }
    case 'claim/request':
    case 'claim/grant':
    case 'claim/release':
      return reduceClaim(data, node)
    case 'review/request':
    case 'review/approve':
    case 'review/reject':
      return reduceReview(data, node)
    case 'quality/require':
    case 'quality/respond':
      return reduceQuality(data, node)
    case 'gate/respond':
      return reduceGate(data, node)
    case 'delete/soft':
    case 'delete/restore':
    case 'delete/purge-marker':
      return reduceDelete(data, node)
    case 'comment/append':
      return reduceComment(data, node)
    default:
      return rejection('wrong_materializer_scope', `operation ${JSON.stringify(operation.op)} does not materialize task state`)
  }
}

function applyPrepared(
  data: StateData,
  context: OperationContext,
  fingerprint: string,
  authority: AuthorizationDecision,
  trustedReplay = false,
): Rejection | undefined {
  const working = cloneData(data)
  const workingNode = newNode(working, context, fingerprint, authority, trustedReplay)
  const coverageError = validateSeedCoverage(working, workingNode)
  if (coverageError !== undefined) return coverageError
  const reason = reduceOperation(working, workingNode)
  if (reason !== undefined) return reason
  working.nodes.set(context.event_id, workingNode)
  updateFrontier(working, workingNode)
  data.nodes = working.nodes
  data.pending = working.pending
  data.rejected = working.rejected
  data.frontier = working.frontier
  data.registers = working.registers
  data.sets = working.sets
  data.dependencies = working.dependencies
  data.streams = working.streams
  data.comments = working.comments
  data.baseTask = working.baseTask
  data.baseConflicts = working.baseConflicts
  data.basePolicy = working.basePolicy
  data.basePolicyEventId = working.basePolicyEventId
  data.seedAnchors = working.seedAnchors
  data.boundedRestore = working.boundedRestore
  data.legacyCommentBaseline = working.legacyCommentBaseline
  return undefined
}

function releasePending(data: StateData): CascadeResult[] {
  const cascade: CascadeResult[] = []
  for (;;) {
    let progress = false
    const doomed = [...data.pending.values()]
      .filter((record) => rejectedReference(data, record.context.operation) !== undefined)
      .sort(pendingOrder)
    for (const record of doomed) {
      if (!data.pending.has(record.context.event_id)) continue
      const parent = rejectedReference(data, record.context.operation) as string
      const reason = rejection('parent_rejected', `parent ${parent} was rejected`)
      data.pending.delete(record.context.event_id)
      data.rejected.set(record.context.event_id, { fingerprint: record.fingerprint, rejection: reason })
      cascade.push({ status: 'rejected', event_id: record.context.event_id, rejection: { ...reason } })
      progress = true
    }
    const ready = [...data.pending.values()]
      .filter((record) => missingReferences(data, record.context.operation).length === 0)
      .sort(pendingOrder)
    for (const record of ready) {
      if (!data.pending.has(record.context.event_id)) continue
      data.pending.delete(record.context.event_id)
      const reason = applyPrepared(data, record.context, record.fingerprint, record.authority)
      if (reason === undefined) {
        cascade.push({ status: 'applied', event_id: record.context.event_id })
      } else {
        data.rejected.set(record.context.event_id, { fingerprint: record.fingerprint, rejection: reason })
        cascade.push({ status: 'rejected', event_id: record.context.event_id, rejection: { ...reason } })
      }
      progress = true
    }
    if (!progress) return cascade
  }
}

export function applyEvent(
  state: MaterializerState,
  event: NostrEvent,
  authorization: Readonly<AuthorizationDecision>,
): { state: MaterializerState; result: ApplyResult } {
  const data = cloneData(state[STATE])
  const eventId = event.id
  let operation: Operation
  try {
    operation = validateOperationEvent(event)
  } catch (error) {
    const reason = rejection('invalid_event', error instanceof Error ? error.message : String(error))
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason) }
  }
  if (event.id === ZERO_HEX_64 || event.pubkey === ZERO_HEX_64) {
    const reason = rejection('invalid_event', 'verified event ID and signer are required')
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason) }
  }
  if (!['task', 'comment', 'gate'].includes(operation.domain)) {
    const reason = rejection('wrong_materializer_scope', `domain ${JSON.stringify(operation.domain)} does not materialize task state`)
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason) }
  }
  if (operation.repository !== data.coordinate.repository || operation.task_id !== data.coordinate.task_id) {
    const reason = rejection(
      'coordinate_mismatch',
      `operation targets ${operation.repository}/${operation.task_id ?? ''}, materializer owns ${data.coordinate.repository}/${data.coordinate.task_id}`,
    )
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason) }
  }
  const fingerprint = eventFingerprint(event)
  const applied = data.nodes.get(eventId)
  if (applied !== undefined) {
    if (applied.fingerprint !== fingerprint) {
      const reason = rejection('event_id_collision', `event ID ${eventId} was reused with different event bytes`)
      return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason) }
    }
    return { state: { [STATE]: data }, result: { status: 'applied', event_id: eventId, duplicate: true, frontier: [...data.frontier] } }
  }
  const waiting = data.pending.get(eventId)
  if (waiting !== undefined) {
    if (waiting.fingerprint !== fingerprint) {
      const reason = rejection('event_id_collision', `event ID ${eventId} was reused with different event bytes`)
      return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason) }
    }
    return { state: { [STATE]: data }, result: {
      status: 'pending-parent', event_id: eventId, duplicate: true,
      missing_parents: missingReferences(data, waiting.context.operation), frontier: [...data.frontier],
    } }
  }
  const refused = data.rejected.get(eventId)
  if (refused !== undefined) {
    if (refused.fingerprint !== '' && refused.fingerprint !== fingerprint) {
      const reason = rejection('event_id_collision', `event ID ${eventId} was reused with different event bytes`)
      return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason) }
    }
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, refused.rejection) }
  }
  const context: OperationContext = {
    event_id: eventId, signer: event.pubkey, created_at: event.created_at, operation: cloneOperation(operation),
  }
  const authority = cloneAuthorization(authorization as AuthorizationDecision)
  const authorityError = validateAuthorization(operation, authority)
  if (authorityError !== undefined) {
    if (!authorityError.retryable) {
      data.rejected.set(eventId, { fingerprint, rejection: authorityError })
      const cascade = releasePending(data)
      return { state: { [STATE]: data }, result: rejectedResult(data, eventId, authorityError, cascade) }
    }
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, authorityError) }
  }
  const badParent = rejectedReference(data, operation)
  if (badParent !== undefined) {
    const reason = rejection('parent_rejected', `parent ${badParent} was rejected`)
    data.rejected.set(eventId, { fingerprint, rejection: reason })
    const cascade = releasePending(data)
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason, cascade) }
  }
  if (pendingCycle(data, eventId, operation.parents ?? [])) {
    const reason = rejection('invalid_causal_reference', 'operation parents form a cycle')
    data.rejected.set(eventId, { fingerprint, rejection: reason })
    const cascade = releasePending(data)
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reason, cascade) }
  }
  const provenanceError = validateSeedProvenance(data, operation)
  if (provenanceError !== undefined) {
    data.rejected.set(eventId, { fingerprint, rejection: provenanceError })
    const cascade = releasePending(data)
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, provenanceError, cascade) }
  }
  const missing = missingReferences(data, operation)
  if (missing.length !== 0) {
    data.pending.set(eventId, { event: cloneEvent(event), context: cloneContext(context), authority, fingerprint })
    return { state: { [STATE]: data }, result: {
      status: 'pending-parent', event_id: eventId, missing_parents: [...missing], frontier: [...data.frontier],
    } }
  }
  const reduceError = applyPrepared(data, context, fingerprint, authority)
  if (reduceError !== undefined) {
    data.rejected.set(eventId, { fingerprint, rejection: reduceError })
    const cascade = releasePending(data)
    return { state: { [STATE]: data }, result: rejectedResult(data, eventId, reduceError, cascade) }
  }
  const cascade = releasePending(data)
  return { state: { [STATE]: data }, result: {
    status: 'applied', event_id: eventId, frontier: [...data.frontier],
    ...(cascade.length === 0 ? {} : { cascade }),
  } }
}

function applyRegister(task: TaskStateV3, field: string, version: ScalarVersion): void {
  if (version.clear) {
    if (field === 'parent_id') {
      delete task.parent_id
      delete task.epic
      return
    }
    if (field.startsWith('metadata/')) {
      if (task.metadata !== undefined) {
        delete task.metadata[field.slice('metadata/'.length)]
        if (Object.keys(task.metadata).length === 0) delete task.metadata
      }
      return
    }
    delete (task as unknown as Record<string, unknown>)[field]
    return
  }
  const value = parseJsonPreservingNumbers(version.value)
  const numeric = value instanceof JsonNumber ? Number(value.literal) : value
  if (field.startsWith('metadata/')) {
    task.metadata ??= {}
    task.metadata[field.slice('metadata/'.length)] = value as string
    return
  }
  switch (field) {
    case 'parent_id':
      task.parent_id = value as string
      task.epic = value as string
      break
    default:
      ;(task as unknown as Record<string, unknown>)[field] = numeric
  }
}

function projectSets(data: StateData, task: TaskStateV3): void {
  for (const field of sortStrings(data.sets.keys())) {
    const set = data.sets.get(field) as ORSet
    const base = (task as unknown as Record<string, unknown>)[field]
    const values: string[] = Array.isArray(base) ? [...base as string[]] : []
    const seen = new Set<string>(values)
    for (const elementId of sortStrings(set.elements.keys())) {
      const candidates = liveSetCandidates(data, set.elements.get(elementId) as SetElement)
      if (candidates.length === 0) continue
      const decoded = parseJsonPreservingNumbers((candidates[0] as SetVersion).value)
      if (typeof decoded === 'string' && !seen.has(decoded)) {
        seen.add(decoded)
        values.push(decoded)
      }
    }
    if (values.length !== 0) (task as unknown as Record<string, unknown>)[field] = canonicalStrings(values)
  }
}

function projectDependencies(data: StateData, task: TaskStateV3): void {
  const dependencies: TaskDependency[] = [...(task.dependencies ?? [])]
  const local = new Set<string>(task.depends_on ?? [])
  for (const edgeId of sortStrings(data.dependencies.keys())) {
    const candidates = liveDependencyCandidates(data, data.dependencies.get(edgeId) as DependencyRegister)
    if (candidates.length === 0) continue
    const winner = candidates[0] as DependencyVersion
    dependencies.push({
      edge_id: winner.edge.id, source: winner.edge.source, target: winner.edge.target, type: winner.edge.type,
      ...(winner.edge.gate_mode === undefined ? {} : { gate_mode: winner.edge.gate_mode }),
      created_at: winner.ref.created_at, created_by: winner.ref.signer,
      ...(winner.edge.metadata === undefined ? {} : { metadata: winner.edge.metadata }),
    })
    const parts = winner.edge.target.split(':', 3)
    if (parts.length !== 3 || (parts[1] ?? '').length !== 64) local.add(winner.edge.target)
  }
  if (dependencies.length !== 0) {
    task.dependencies = dependencies
    task.dependency_count = dependencies.length
  }
  if (local.size !== 0) task.depends_on = sortStrings(local)
}

function orderedEntries(entries: Map<string, StoredEntry> | undefined, nodes: Map<string, Node>): StoredEntry[] {
  if (entries === undefined || entries.size === 0) return []
  const indegree = new Map<string, number>([...entries.keys()].map((id) => [id, 0]))
  const children = new Map<string, string[]>()
  for (const descendantId of entries.keys()) {
    const descendant = nodes.get(descendantId)
    if (descendant === undefined) continue
    for (const ancestorId of entries.keys()) {
      if (ancestorId === descendantId || !descendant.ancestors.has(ancestorId)) continue
      children.set(ancestorId, [...(children.get(ancestorId) ?? []), descendantId])
      indegree.set(descendantId, (indegree.get(descendantId) ?? 0) + 1)
    }
  }
  const ready = [...indegree].filter(([, degree]) => degree === 0).map(([id]) => id)
  const sortReady = (): void => {
    ready.sort((a, b) => compareVersion((entries.get(a) as StoredEntry).version, (entries.get(b) as StoredEntry).version))
  }
  sortReady()
  const output: StoredEntry[] = []
  while (ready.length !== 0) {
    const id = ready.shift() as string
    output.push(entries.get(id) as StoredEntry)
    for (const child of children.get(id) ?? []) {
      const degree = (indegree.get(child) ?? 0) - 1
      indegree.set(child, degree)
      if (degree === 0) ready.push(child)
    }
    sortReady()
  }
  return output
}

export function appendEntries(state: MaterializerState, kind: StreamKind): AppendEntry[] {
  const data = state[STATE]
  return orderedEntries(data.streams.get(kind), data.nodes).map((entry) => ({
    stream: entry.stream,
    version: cloneRef(entry.version),
    ...(entry.parents.length === 0 ? {} : { parents: [...entry.parents] }),
    value: JSON.parse(encodeGoJson(parseJsonPreservingNumbers(entry.value))) as JsonValue,
  }))
}

function conflictOrder(left: Conflict, right: Conflict): number {
  return compareGoStrings(left.kind, right.kind) || compareGoStrings(left.field, right.field) ||
    compareGoStrings(left.winner.event_id, right.winner.event_id) || compareGoStrings(left.loser.event_id, right.loser.event_id)
}

export function conflicts(state: MaterializerState): Conflict[] {
  const data = state[STATE]
  const output: Conflict[] = []
  for (const [field, register] of data.registers) {
    if (register.size < 2) continue
    const winner = registerWinner(register)
    for (const candidate of register.values()) {
      if (candidate.ref.event_id === winner.ref.event_id) continue
      output.push({
        kind: 'scalar', field, winner: cloneRef(winner.ref), loser: cloneRef(candidate.ref),
        winner_value: jsonClone(parseJsonPreservingNumbers(winner.value)),
        loser_value: jsonClone(parseJsonPreservingNumbers(candidate.value)),
      })
    }
  }
  for (const [field, set] of data.sets) {
    for (const [elementId, element] of set.elements) {
      const candidates = liveSetCandidates(data, element)
      if (candidates.length < 2) continue
      const winner = candidates[0] as SetVersion
      for (const loser of candidates.slice(1)) {
        if (winner.value === loser.value) continue
        output.push({
          kind: 'set-element', field: `set/${field}/${elementId}`,
          winner: cloneRef(winner.ref), loser: cloneRef(loser.ref),
          winner_value: jsonClone(parseJsonPreservingNumbers(winner.value)),
          loser_value: jsonClone(parseJsonPreservingNumbers(loser.value)),
        })
      }
    }
  }
  for (const [edgeId, register] of data.dependencies) {
    const candidates = liveDependencyCandidates(data, register)
    if (candidates.length < 2) continue
    const winner = candidates[0] as DependencyVersion
    const winnerRaw = encodeGoJson(canonicalEdgeObject(winner.edge))
    for (const loser of candidates.slice(1)) {
      const loserRaw = encodeGoJson(canonicalEdgeObject(loser.edge))
      if (winnerRaw === loserRaw) continue
      output.push({
        kind: 'dependency-edge', field: `dependency/${edgeId}`,
        winner: cloneRef(winner.ref), loser: cloneRef(loser.ref),
        winner_value: jsonClone(parseJsonPreservingNumbers(winnerRaw)),
        loser_value: jsonClone(parseJsonPreservingNumbers(loserRaw)),
      })
    }
  }
  return output.sort(conflictOrder)
}

function commentDeleted(comment: StoredComment): boolean {
  return [...comment.revisions.values()].some((revision) => revision.payload.action === 'delete')
}

export function materializedTask(state: MaterializerState): TaskStateV3 {
  const data = state[STATE]
  const task = data.baseTask === undefined
    ? newTaskState(data.coordinate.task_id, data.coordinate.repository)
    : cloneTaskState(data.baseTask)
  for (const field of sortStrings(data.registers.keys())) {
    const register = data.registers.get(field) as Map<string, ScalarVersion>
    applyRegister(task, field, registerWinner(register))
  }
  projectSets(data, task)
  projectDependencies(data, task)
  for (const entry of orderedEntries(data.streams.get('checkpoint'), data.nodes)) {
    const value = objectValue(parseJsonPreservingNumbers(entry.value)) as JsonObject
    const evidence = canonicalArtifacts(value['evidence'])
    const record: TaskCheckpointRecord = {
      id: stringField(value, 'id'),
      actor: optionalString(value['actor']) ?? entry.version.signer,
      ...(optionalString(value['status']) === undefined ? {} : { status: stringField(value, 'status') }),
      summary: stringField(value, 'summary'),
      created_at: entry.version.created_at,
      ...((evidence?.length ?? 0) === 0 ? {} : { evidence }),
    }
    task.checkpoints = [...(task.checkpoints ?? []), record]
  }
  const visibleComments = [...data.comments.values()].filter((comment) => comment.mode === 'comment' && !commentDeleted(comment)).length
  const commentCount = data.legacyCommentBaseline + visibleComments
  if (commentCount === 0) delete task.comment_count
  else task.comment_count = commentCount
  for (const field of STRING_SET_FIELDS) {
    const values = (task as unknown as Record<string, unknown>)[field]
    if (Array.isArray(values)) (task as unknown as Record<string, unknown>)[field] = canonicalStrings(values as string[])
  }
  if (task.dependencies !== undefined) task.dependencies.sort((a, b) => compareGoStrings(a.edge_id, b.edge_id) || compareGoStrings(a.target, b.target) || compareGoStrings(a.type, b.type))
  return cloneTaskState(task)
}

function orderedCommentIds(data: StateData): string[] {
  const entries = new Map<string, StoredEntry>()
  for (const [id, comment] of data.comments) {
    const revision = comment.revisions.get(id) as StoredCommentRevision
    const node = data.nodes.get(id) as Node
    entries.set(id, { stream: 'comment', version: revision.version, parents: node.parents, value: 'null' })
  }
  return orderedEntries(entries, data.nodes).map((entry) => entry.version.event_id)
}

function causalWinner(ids: readonly string[], data: StateData): string {
  const maximal = ids.filter((candidate) => !ids.some((other) => other !== candidate && data.nodes.get(other)?.ancestors.has(candidate) === true))
  maximal.sort((left, right) => compareVersion(
    ([...data.comments.values()].find((comment) => comment.revisions.has(right))?.revisions.get(right) as StoredCommentRevision).version,
    ([...data.comments.values()].find((comment) => comment.revisions.has(left))?.revisions.get(left) as StoredCommentRevision).version,
  ))
  return maximal[0] ?? ''
}

export function comments(state: MaterializerState): CommentRecord[] {
  const data = state[STATE]
  return orderedCommentIds(data).map((id, ordinal) => {
    const comment = data.comments.get(id) as StoredComment
    const contentIds = [...comment.revisions].filter(([, revision]) => revision.payload.action !== 'delete').map(([revisionId]) => revisionId)
    const deleteIds = [...comment.revisions].filter(([, revision]) => revision.payload.action === 'delete').map(([revisionId]) => revisionId)
    const currentId = causalWinner(contentIds, data)
    const content = comment.revisions.get(currentId) as StoredCommentRevision
    const deleted = deleteIds.length !== 0
    return {
      id,
      mode: comment.mode,
      ...(comment.parentId === undefined ? {} : { parent_id: comment.parentId }),
      creator: comment.creator,
      created_at: comment.createdAt,
      current_revision_id: currentId,
      ...(deleted || content.payload.body === undefined ? {} : { body: content.payload.body }),
      ...(deleted || content.payload.format === undefined ? {} : { format: content.payload.format }),
      ...(deleted || content.payload.evidence === undefined ? {} : { evidence: content.payload.evidence.map((artifact) => jsonClone(encodeArtifact(artifact))) }),
      ...(deleted ? { deleted: true, delete_event_id: causalWinner(deleteIds, data) } : {}),
      ...(comment.assertedAuthor === undefined ? {} : { asserted_author: comment.assertedAuthor }),
      ...(comment.assertedCreatedAt === undefined ? {} : { asserted_created_at: comment.assertedCreatedAt }),
      ...(comment.imported === undefined ? {} : { import: jsonClone(comment.imported) as JsonObject }),
      sort_ordinal: ordinal,
    }
  })
}

export function commentHistories(state: MaterializerState): CommentHistory[] {
  const data = state[STATE]
  return comments(state).map((record) => {
    const comment = data.comments.get(record.id) as StoredComment
    const entries = new Map<string, StoredEntry>()
    for (const [id, revision] of comment.revisions) {
      const node = data.nodes.get(id) as Node
      entries.set(id, { stream: 'comment', version: revision.version, parents: node.parents, value: 'null' })
    }
    const ids = orderedEntries(entries, data.nodes).map((entry) => entry.version.event_id)
    const revisions: CommentRevision[] = ids.map((id, ordinal) => {
      const revision = comment.revisions.get(id) as StoredCommentRevision
      const payload = revision.payload
      return {
        comment_id: record.id,
        revision_event_id: id,
        action: payload.action,
        mode: payload.mode,
        signer: revision.version.signer,
        created_at: revision.version.created_at,
        ...(payload.body === undefined ? {} : { body: payload.body }),
        ...(payload.format === undefined ? {} : { format: payload.format }),
        ...(payload.evidence === undefined ? {} : { evidence: payload.evidence.map((artifact) => jsonClone(encodeArtifact(artifact))) }),
        ...(revision.moderated ? { moderated: true } : {}),
        ...(payload.asserted_author === undefined ? {} : { asserted_author: payload.asserted_author }),
        ...(payload.asserted_created_at === undefined ? {} : { asserted_created_at: payload.asserted_created_at }),
        ...(revision.imported === undefined ? {} : { import: jsonClone(revision.imported) as JsonObject }),
        revision_ordinal: ordinal,
      }
    })
    return { comment_id: record.id, revisions }
  })
}

export function pendingOperations(state: MaterializerState): PendingOperation[] {
  const data = state[STATE]
  return [...data.pending.values()].sort(pendingOrder).map((record) => ({
    context: cloneContext(record.context),
    parents: [...(record.context.operation.parents ?? [])],
    missing_parents: missingReferences(data, record.context.operation),
  }))
}

export function frontier(state: MaterializerState): string[] {
  return [...state[STATE].frontier]
}

function v2Status(status: string, category: StatusCategory): string {
  const normalized = status.trim().toLowerCase()
  if (['open', 'in_progress', 'blocked', 'closed', 'deferred'].includes(normalized)) return normalized
  if (category === 'started') return 'in_progress'
  if (category === 'completed' || category === 'canceled') return 'closed'
  return 'open'
}

function projectArtifact(artifact: TaskArtifact): ArtifactDocument {
  return {
    ...(artifact.kind === undefined ? {} : { kind: artifact.kind }),
    url: artifact.url, sha256: artifact.sha256,
    ...(artifact.media_type === undefined ? {} : { media_type: artifact.media_type }),
    ...(artifact.size_bytes === undefined ? {} : { size_bytes: artifact.size_bytes }),
    ...(artifact.name === undefined ? {} : { name: artifact.name }),
    ...(artifact.reference === undefined ? {} : { reference: artifact.reference }),
    ...(artifact.expires_at === undefined ? {} : { expires_at: artifact.expires_at }),
  }
}

function v2Document(input: TaskStateV3): IssueDocument {
  const task = isPurgedTask(input) ? redactPurgedTask(input) : input
  const parent = task.parent_id ?? task.epic
  const doc: IssueDocument = {
    id: task.id,
    title: task.title,
    ...(task.description === undefined ? {} : { description: task.description }),
    status: v2Status(task.status, task.status_category),
    ...(task.priority === undefined ? {} : { priority: `P${task.priority}` }),
    ...(task.issue_type === undefined ? {} : { issue_type: task.issue_type }),
    ...(task.assignee === undefined ? {} : { assignee: task.assignee }),
    ...(task.owner === undefined ? {} : { owner: task.owner }),
    ...(task.created_at === undefined ? {} : { created_at: unixSecondsToRFC3339(task.created_at) }),
    ...(task.created_by === undefined ? {} : { created_by: task.created_by }),
    ...(task.updated_at === undefined ? {} : { updated_at: unixSecondsToRFC3339(task.updated_at) }),
    ...(task.started_at === undefined ? {} : { started_at: unixSecondsToRFC3339(task.started_at) }),
    ...(task.claimed_at === undefined ? {} : { claimed_at: unixSecondsToRFC3339(task.claimed_at) }),
    ...(task.blocked_at === undefined ? {} : { blocked_at: unixSecondsToRFC3339(task.blocked_at) }),
    ...(task.reviewed_at === undefined ? {} : { reviewed_at: unixSecondsToRFC3339(task.reviewed_at) }),
    ...(task.closed_at === undefined ? {} : { closed_at: unixSecondsToRFC3339(task.closed_at) }),
    ...(task.close_reason === undefined ? {} : { close_reason: task.close_reason }),
    ...(task.status_reason === undefined ? {} : { status_reason: task.status_reason }),
    ...(task.blocker_description === undefined ? {} : { blocker_description: task.blocker_description }),
    ...(task.acceptance_criteria === undefined ? {} : { acceptance_criteria: task.acceptance_criteria }),
    ...(task.notes === undefined ? {} : { notes: task.notes }),
    ...((task.labels?.length ?? 0) === 0 ? {} : { labels: [...task.labels as string[]] }),
    ...(task.dependent_count === undefined ? {} : { dependent_count: task.dependent_count }),
    ...(task.comment_count === undefined ? {} : { comment_count: task.comment_count }),
    ...(task.branch === undefined ? {} : { branch: task.branch }),
    ...((task.commits?.length ?? 0) === 0 ? {} : { commits: [...task.commits as string[]] }),
    ...((task.pull_requests?.length ?? 0) === 0 ? {} : { pull_requests: [...task.pull_requests as string[]] }),
    ...(task.project === undefined ? {} : { project: task.project }),
    ...(parent === undefined ? {} : { epic: parent }),
    ...(task.queue === undefined ? {} : { queue: task.queue }),
    ...(task.repository === undefined ? {} : { repository: task.repository }),
    ...(task.metadata === undefined ? {} : { metadata: { ...task.metadata } }),
  }
  const dependencies = (task.dependencies ?? [])
    .filter((edge) => ['blocks', 'blocked-by', 'parent-child', 'discovered-from'].includes(edge.type.trim().toLowerCase()))
    .filter((edge) => !edge.target.startsWith('external:') && !(edge.target.split(':', 3).length === 3 && (edge.target.split(':', 3)[1] ?? '').length === 64))
    .map((edge) => ({
      issue_id: task.id, depends_on_id: edge.target, type: edge.type,
      ...(edge.created_at === undefined ? {} : { created_at: unixSecondsToRFC3339(edge.created_at) }),
      ...(edge.created_by === undefined ? {} : { created_by: edge.created_by }),
      ...(edge.metadata === undefined ? {} : { metadata: edge.metadata }),
    }))
  if ((task.dependencies?.length ?? 0) !== 0) {
    if (dependencies.length !== 0) {
      doc.dependencies = dependencies
      doc.depends_on = dependencies.map((edge) => edge.depends_on_id)
      doc.dependency_count = dependencies.length
    }
  } else {
    const targets = canonicalStrings(task.depends_on ?? []).filter((target) => !target.startsWith('external:') && !(target.split(':', 3).length === 3 && (target.split(':', 3)[1] ?? '').length === 64))
    if (targets.length !== 0) {
      doc.dependencies = targets.map((target) => ({ issue_id: task.id, depends_on_id: target, type: 'blocks' }))
      doc.depends_on = targets
      if (task.dependency_count !== undefined) doc.dependency_count = task.dependency_count
    }
  }
  if ((task.checkpoints?.length ?? 0) !== 0) doc.checkpoints = task.checkpoints?.map((checkpoint) => ({
    id: checkpoint.id,
    ...(checkpoint.actor === undefined ? {} : { actor: checkpoint.actor }),
    ...(checkpoint.status === undefined ? {} : { status: checkpoint.status }),
    summary: checkpoint.summary,
    ...(checkpoint.created_at === undefined ? {} : { created_at: unixSecondsToRFC3339(checkpoint.created_at) }),
    ...((checkpoint.evidence?.length ?? 0) === 0 ? {} : { evidence: checkpoint.evidence?.map(projectArtifact) }),
  }))
  if ((task.patches?.length ?? 0) !== 0) doc.patches = task.patches?.map(projectArtifact)
  if ((task.evidence?.length ?? 0) !== 0) doc.evidence = task.evidence?.map(projectArtifact)
  if (task.review !== undefined) doc.review = {
    ...(task.review.required === undefined ? {} : { required: task.review.required }),
    ...((task.review.requirements?.length ?? 0) === 0 ? {} : { requirements: [...task.review.requirements as string[]] }),
    ...(task.review.reviewer === undefined ? {} : { reviewer: task.review.reviewer }),
    ...(task.review.state === undefined ? {} : { state: task.review.state }),
  }
  if (task.quality_gate !== undefined) doc.quality_gate = {
    ...(task.quality_gate.required === undefined ? {} : { required: task.quality_gate.required }),
    ...(task.quality_gate.state === undefined ? {} : { state: task.quality_gate.state }),
    ...(task.quality_gate.source === undefined ? {} : { source: task.quality_gate.source }),
    ...(task.quality_gate.reason === undefined ? {} : { reason: task.quality_gate.reason }),
    ...(task.quality_gate.checked_at === undefined ? {} : { checked_at: unixSecondsToRFC3339(task.quality_gate.checked_at) }),
    ...((task.quality_gate.evidence?.length ?? 0) === 0 ? {} : { evidence: task.quality_gate.evidence?.map(projectArtifact) }),
  }
  return doc
}

export function v2CompatibilityRevision(state: MaterializerState): string {
  const revision = materialRevision(v2Document(materializedTask(state)))
  if (revision === '') throw new MaterializerError('invalid_value', 'V2 compatibility projection could not compute material revision')
  return revision
}

function checkpointConflicts(state: MaterializerState): FieldConflictRecord[] {
  const output = state[STATE].baseConflicts.map((value) => ({ ...value }))
  for (const conflict of conflicts(state)) {
    output.push({
      field: conflict.field,
      winner_event_id: conflict.winner.event_id,
      loser_event_id: conflict.loser.event_id,
      ...(conflict.winner_value === undefined ? {} : { winner_value: encodeGoJson(conflict.winner_value) }),
      ...(conflict.loser_value === undefined ? {} : { loser_value: encodeGoJson(conflict.loser_value) }),
    })
  }
  return output.sort((left, right) => compareGoStrings(left.field, right.field) || compareGoStrings(left.winner_event_id, right.winner_event_id) || compareGoStrings(left.loser_event_id, right.loser_event_id))
}

function policyReference(data: StateData): { policy: string; policyEventId: string } {
  let selected: Node | undefined
  for (const id of data.frontier) {
    const node = data.nodes.get(id)
    if (node !== undefined && (selected === undefined || compareVersion(versionRef(node.context), versionRef(selected.context)) > 0)) selected = node
  }
  return selected === undefined
    ? { policy: data.basePolicy, policyEventId: data.basePolicyEventId }
    : { policy: selected.context.operation.policy, policyEventId: selected.context.operation.policy_event_id }
}

// A purged task keeps its retained live state but must not publish it: the
// checkpoint is the thing that leaves this client, so it carries the purge
// tombstone and none of the content the purge was ordered to remove. Conflicts
// go with it, because a conflict names field values.
function isPurgedTask(task: TaskStateV3): boolean {
  return task.status.trim().toLowerCase() === PURGED_STATUS
}

function redactPurgedTask(task: TaskStateV3): TaskStateV3 {
  return {
    id: task.id,
    title: '[purged]',
    repository: task.repository,
    status: PURGED_STATUS,
    status_category: 'canceled',
    ...(task.closed_at === undefined ? {} : { closed_at: task.closed_at }),
    close_reason: PURGED_STATUS,
    ...(task.deleted_at === undefined ? {} : { deleted_at: task.deleted_at }),
    ...(task.recover_until === undefined ? {} : { recover_until: task.recover_until }),
    purged_at: task.closed_at,
  } as TaskStateV3
}

export function snapshot(state: MaterializerState): TaskCheckpointV3 {
  const data = state[STATE]
  const materialized = materializedTask(state)
  const purged = isPurgedTask(materialized)
  const task = purged ? redactPurgedTask(materialized) : materialized
  if (task.title.trim() === '' || task.status.trim() === '' || !STATUS_CATEGORIES.includes(task.status_category)) {
    throw new MaterializerError('invalid_value', 'task title, status, and status_category are required')
  }
  const currentFrontier = frontier(state)
  const policy = policyReference(data)
  const checkpoint: TaskCheckpointV3 = {
    schema: SCHEMA_TASK_CHECKPOINT_V3,
    repository: data.coordinate.repository,
    policy: policy.policy,
    policy_event_id: policy.policyEventId,
    protocol_version: data.config.protocol_version,
    materializer_version: data.config.materializer_version,
    frontier: currentFrontier,
    frontier_digest: frontierDigest(currentFrontier),
    compatibility_revision: v2CompatibilityRevision(state),
    task,
    ...(purged || checkpointConflicts(state).length === 0 ? {} : { conflicts: checkpointConflicts(state) }),
  }
  const tags: string[][] = [
    ['s', checkpoint.schema],
    ['d', taskCheckpointDValue(checkpoint.repository, checkpoint.task.id)],
    ['t', 'manifest:task-checkpoint'],
    ['a', checkpoint.repository],
    ['a', checkpoint.policy],
    ['status', checkpoint.task.status],
    ['status-category', checkpoint.task.status_category],
  ]
  for (const [tag, value] of [
    ['team', checkpoint.task.team_id], ['workflow-state', checkpoint.task.workflow_state_id],
    ['assignee', checkpoint.task.assignee], ['cycle', checkpoint.task.cycle_id],
  ] as const) if (value !== undefined && value !== '') tags.push([tag, value])
  for (const project of checkpoint.task.project_ids ?? []) tags.push(['project', project])
  try {
    validateTaskCheckpointEvent({
      kind: KIND_TASK_CHECKPOINT, id: ZERO_HEX_64, pubkey: ZERO_HEX_64, created_at: 0,
      tags, content: taskCheckpointJson(checkpoint), sig: ZERO_HEX_128,
    })
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error)
    const code: RejectionCode = /at most|exceed|too large/.test(message) ? 'protocol_limit' : 'invalid_value'
    throw new MaterializerError(code, `constructed checkpoint failed protocol validation: ${message}`)
  }
  return checkpoint
}

function encodeAuthorization(value: AuthorizationDecision): JsonObject {
  return {
    outcome: value.outcome,
    capabilities: value.capabilities === undefined || value.capabilities.length === 0 ? undefined : [...value.capabilities],
    protected_transition: value.protected_transition === true ? true : undefined,
    reason: value.reason === undefined || value.reason === '' ? undefined : value.reason,
  }
}

function encodeContext(value: OperationContext): JsonObject {
  return {
    event_id: value.event_id,
    signer: value.signer,
    created_at: value.created_at,
    operation: encodeOperation(value.operation),
  }
}

function encodeReplayBasis(value: ReplayBasis): JsonObject {
  return {
    version: value.version,
    coordinate: { repository: value.coordinate.repository, task_id: value.coordinate.task_id },
    checkpoint_frontier: [...value.checkpoint_frontier],
    checkpoint_digest: value.checkpoint_digest,
    compatibility_revision: value.compatibility_revision,
    nodes: value.nodes?.map((node) => ({ context: encodeContext(node.context), fingerprint: node.fingerprint })),
    pending: value.pending?.map((record) => ({
      event: record.event, context: encodeContext(record.context), authorization: encodeAuthorization(record.authorization), fingerprint: record.fingerprint,
    })),
    rejected: value.rejected?.map((record) => ({
      event_id: record.event_id,
      fingerprint: record.fingerprint === undefined || record.fingerprint === '' ? undefined : record.fingerprint,
      rejection: { code: record.rejection.code, message: record.rejection.message, retryable: record.rejection.retryable },
    })),
    digest: value.digest,
  }
}

function replayBasisDigest(value: ReplayBasis): string {
  return sha256HexOfString(encodeGoJson(encodeReplayBasis({ ...value, digest: '' })))
}

export function exportReplayBasis(state: MaterializerState): ReplayBasis {
  const data = state[STATE]
  if (data.boundedRestore) throw new MaterializerError('missing_seed_provenance', 'checkpoint-only state cannot export an exact replay basis')
  const checkpoint = snapshot(state)
  const nodes = [...data.nodes.values()]
    .sort((left, right) => compareVersion(versionRef(left.context), versionRef(right.context)))
    .map((node) => ({ context: cloneContext(node.context), fingerprint: node.fingerprint }))
  const pending = [...data.pending.values()].sort(pendingOrder).map((record) => ({
    event: JSON.parse(encodeNostrEvent(record.event)) as JsonObject,
    context: cloneContext(record.context), authorization: cloneAuthorization(record.authority), fingerprint: record.fingerprint,
  }))
  const rejected = sortStrings(data.rejected.keys()).map((eventId) => {
    const record = data.rejected.get(eventId) as RejectedRecord
    return { event_id: eventId, ...(record.fingerprint === '' ? {} : { fingerprint: record.fingerprint }), rejection: { ...record.rejection } }
  })
  const basis: ReplayBasis = {
    version: REPLAY_BASIS_VERSION,
    coordinate: { ...data.coordinate },
    checkpoint_frontier: [...checkpoint.frontier],
    checkpoint_digest: checkpoint.frontier_digest,
    compatibility_revision: checkpoint.compatibility_revision,
    ...(nodes.length === 0 ? {} : { nodes }),
    ...(pending.length === 0 ? {} : { pending }),
    ...(rejected.length === 0 ? {} : { rejected }),
    digest: '',
  }
  basis.digest = replayBasisDigest(basis)
  return basis
}

function validHex64(value: string): boolean {
  return /^[0-9a-f]{64}$/.test(value)
}

export function restoreTask(
  config: Readonly<MaterializerConfig>,
  checkpointEvent: NostrEvent,
  basis: Readonly<ReplayBasis> | undefined,
  authority: Readonly<AuthorizationDecision>,
): MaterializerState {
  let checkpoint: TaskCheckpointV3
  try {
    checkpoint = validateTaskCheckpointEvent(checkpointEvent)
  } catch (error) {
    throw new MaterializerError('invalid_event', `validate checkpoint: ${error instanceof Error ? error.message : String(error)}`)
  }
  if (checkpointEvent.id === ZERO_HEX_64 || checkpointEvent.pubkey === ZERO_HEX_64) throw new MaterializerError('invalid_event', 'verified checkpoint ID and signer are required')
  const authorityError = validateAuthorization({
    schema: 'manifest.operation.v1', domain: 'task', op: 'field/set', repository: checkpoint.repository,
    task_id: checkpoint.task.id, policy: checkpoint.policy, policy_event_id: checkpoint.policy_event_id, field: 'title', value: '',
  }, cloneAuthorization(authority as AuthorizationDecision))
  if (authorityError !== undefined) throw new MaterializerError(authorityError.code, authorityError.message)
  if (checkpoint.protocol_version !== config.protocol_version || checkpoint.materializer_version !== config.materializer_version) {
    throw new MaterializerError('invalid_value', 'checkpoint versions do not match materializer config')
  }
  let state = createMaterializer({ repository: checkpoint.repository, task_id: checkpoint.task.id }, config)
  let data = state[STATE]
  data.basePolicy = checkpoint.policy
  data.basePolicyEventId = checkpoint.policy_event_id
  if (basis === undefined) {
    data.baseTask = cloneTaskState(checkpoint.task)
    if (data.baseTask.parent_id === undefined && data.baseTask.epic !== undefined) data.baseTask.parent_id = data.baseTask.epic
    data.baseTask.epic = data.baseTask.parent_id
    data.legacyCommentBaseline = checkpoint.task.comment_count ?? 0
    data.baseConflicts = (checkpoint.conflicts ?? []).map((conflict) => ({ ...conflict }))
    data.frontier = [...checkpoint.frontier]
    data.seedAnchors = new Set(checkpoint.frontier)
    data.boundedRestore = true
    return state
  }
  const candidate = basis as ReplayBasis
  if (candidate.version !== REPLAY_BASIS_VERSION) throw new MaterializerError('invalid_value', `unsupported replay basis version ${JSON.stringify(candidate.version)}`)
  if (candidate.digest === '' || replayBasisDigest(candidate) !== candidate.digest) throw new MaterializerError('invalid_value', 'replay basis digest mismatch')
  if (candidate.coordinate.repository !== checkpoint.repository || candidate.coordinate.task_id !== checkpoint.task.id) throw new MaterializerError('coordinate_mismatch', 'replay basis coordinate does not match checkpoint')
  if (encodeGoJson([...candidate.checkpoint_frontier]) !== encodeGoJson([...checkpoint.frontier]) || candidate.checkpoint_digest !== checkpoint.frontier_digest || candidate.checkpoint_digest !== frontierDigest([...candidate.checkpoint_frontier])) {
    throw new MaterializerError('invalid_value', 'replay basis frontier does not match checkpoint')
  }
  if (candidate.compatibility_revision !== checkpoint.compatibility_revision) throw new MaterializerError('invalid_value', 'replay basis compatibility revision does not match checkpoint')
  const records = [...(candidate.nodes ?? [])]
  const rejectedRecords = [...(candidate.rejected ?? [])]
  for (let index = 1; index < rejectedRecords.length; index += 1) {
    if (compareGoStrings((rejectedRecords[index - 1] as typeof rejectedRecords[number]).event_id, (rejectedRecords[index] as typeof rejectedRecords[number]).event_id) >= 0) {
      throw new MaterializerError('invalid_value', 'replay basis rejections are not canonically sorted')
    }
  }
  for (let index = 1; index < records.length; index += 1) {
    if (compareVersion(versionRef((records[index - 1] as typeof records[number]).context), versionRef((records[index] as typeof records[number]).context)) > 0) {
      throw new MaterializerError('invalid_value', 'replay basis nodes are not canonically sorted')
    }
  }
  const remaining = new Map(records.map((record) => [record.context.event_id, record]))
  if (remaining.size !== records.length) throw new MaterializerError('invalid_value', 'duplicate replay node')
  while (remaining.size !== 0) {
    const ready = [...remaining.values()].filter((record) => missingReferences(data, record.context.operation).length === 0)
      .sort((left, right) => compareVersion(versionRef(left.context), versionRef(right.context)))
    if (ready.length === 0) throw new MaterializerError('invalid_causal_reference', 'replay basis contains missing references or a causal cycle')
    for (const record of ready) {
      if (!validHex64(record.context.event_id) || !validHex64(record.context.signer) || !validHex64(record.fingerprint)) throw new MaterializerError('invalid_value', 'replay node identity/fingerprint is malformed')
      const operation = record.context.operation
      if (!OPERATION_NAMES.has(operation.op) || !['task', 'comment', 'gate'].includes(operation.domain)) throw new MaterializerError('wrong_materializer_scope', 'replay node has unsupported operation scope')
      if (operation.repository !== data.coordinate.repository || operation.task_id !== data.coordinate.task_id) throw new MaterializerError('coordinate_mismatch', 'replay node coordinate mismatch')
      for (let index = 1; index < (operation.parents?.length ?? 0); index += 1) {
        if (compareGoStrings((operation.parents as string[])[index - 1] as string, (operation.parents as string[])[index] as string) > 0) throw new MaterializerError('invalid_causal_reference', 'replay node parents are not sorted')
      }
      const reason = applyPrepared(data, record.context, record.fingerprint, { outcome: 'allow' }, true)
      if (reason !== undefined) throw new MaterializerError(reason.code, `restore operation ${record.context.event_id}: ${reason.message}`)
      remaining.delete(record.context.event_id)
    }
  }
  if (encodeGoJson(data.frontier) !== encodeGoJson(candidate.checkpoint_frontier)) throw new MaterializerError('invalid_value', 'reconstructed frontier does not match replay basis')
  for (const record of rejectedRecords) {
    if (!validHex64(record.event_id) || !REJECTION_CODES.has(record.rejection.code) || typeof record.rejection.message !== 'string' || typeof record.rejection.retryable !== 'boolean') throw new MaterializerError('invalid_value', 'malformed replay rejection')
    if (data.nodes.has(record.event_id)) throw new MaterializerError('event_id_collision', 'rejected event duplicates an applied replay node')
    data.rejected.set(record.event_id, { fingerprint: record.fingerprint ?? '', rejection: { ...record.rejection } })
  }
  for (const record of candidate.pending ?? []) {
    let pendingEvent: NostrEvent
    try {
      pendingEvent = decodeNostrEvent(record.event)
    } catch (error) {
      throw new MaterializerError('invalid_event', `decode pending replay event: ${error instanceof Error ? error.message : String(error)}`)
    }
    if (eventFingerprint(pendingEvent) !== record.fingerprint || pendingEvent.id !== record.context.event_id) throw new MaterializerError('invalid_event', 'pending replay event does not match its context/fingerprint')
    if (data.nodes.has(record.context.event_id) || data.pending.has(record.context.event_id)) throw new MaterializerError('event_id_collision', 'pending replay event duplicates another record')
    data.pending.set(record.context.event_id, {
      event: cloneEvent(pendingEvent), context: cloneContext(record.context),
      authority: cloneAuthorization(record.authorization), fingerprint: record.fingerprint,
    })
  }
  const checkpointCount = checkpoint.task.comment_count ?? 0
  const derivedCount = [...data.comments.values()].filter((comment) => comment.mode === 'comment' && !commentDeleted(comment)).length
  if (checkpointCount < derivedCount) throw new MaterializerError('invalid_value', 'replay basis derives more live comments than its paired checkpoint')
  data.legacyCommentBaseline = checkpointCount - derivedCount
  state = { [STATE]: data }
  if (taskCheckpointJson(snapshot(state)) !== taskCheckpointJson(checkpoint)) throw new MaterializerError('invalid_value', 'replay basis does not reconstruct its paired checkpoint')
  return state
}

export interface CheckpointOperationInput {
  readonly event: NostrEvent
  readonly authorization: AuthorizationDecision
}

export interface CheckpointOperationFold {
  readonly state: MaterializerState
  readonly source: 'checkpoint-only' | 'checkpoint-tail' | 'full-history'
  readonly checkpoint_reconstructed: boolean
  readonly authorization_complete: boolean
}

/**
 * Folds one checkpoint-backed operation corpus without leaking causal semantics
 * into persistence. A full-history result is eligible only when the exact
 * checkpoint prefix is present and reconstructs the signed checkpoint bytes.
 */
export function foldCheckpointOperations(
  config: Readonly<MaterializerConfig>,
  checkpointEvent: NostrEvent,
  operations: readonly CheckpointOperationInput[],
  fullHistoryProven: boolean,
): CheckpointOperationFold {
  const checkpoint = validateTaskCheckpointEvent(checkpointEvent)
  const ordered = operations
    .map((input) => ({
      event: cloneEvent(input.event),
      authorization: cloneAuthorization(input.authorization),
      operation: validateOperationEvent(input.event),
    }))
    .sort((left, right) =>
      left.event.created_at === right.event.created_at
        ? compareGoStrings(left.event.id, right.event.id)
        : left.event.created_at - right.event.created_at,
    )
  const byId = new Map(ordered.map((input) => [input.event.id, input]))
  const prefix = new Set<string>()
  const remaining = [...checkpoint.frontier]
  let prefixComplete = true
  while (remaining.length !== 0) {
    const eventId = remaining.pop() as string
    if (prefix.has(eventId)) continue
    prefix.add(eventId)
    const record = byId.get(eventId)
    if (record === undefined) {
      prefixComplete = false
      continue
    }
    remaining.push(...causalReferences(record.operation))
  }

  let prefixState = createMaterializer(
    { repository: checkpoint.repository, task_id: checkpoint.task.id },
    config,
  )
  for (const record of ordered) {
    if (!prefix.has(record.event.id)) continue
    prefixState = applyEvent(prefixState, record.event, record.authorization).state
  }
  let checkpointReconstructed = false
  if (prefixComplete && encodeGoJson(frontier(prefixState)) === encodeGoJson([...checkpoint.frontier])) {
    try {
      checkpointReconstructed = taskCheckpointJson(snapshot(prefixState)) === taskCheckpointJson(checkpoint)
    } catch {
      checkpointReconstructed = false
    }
  }
  const authorizationComplete = ordered.every(
    (record) => record.authorization.outcome !== 'unresolved',
  )

  if (fullHistoryProven && authorizationComplete && checkpointReconstructed) {
    let state = prefixState
    for (const record of ordered) {
      if (prefix.has(record.event.id)) continue
      state = applyEvent(state, record.event, record.authorization).state
    }
    return {
      state,
      source: 'full-history',
      checkpoint_reconstructed: true,
      authorization_complete: true,
    }
  }

  let state = restoreTask(config, checkpointEvent, undefined, {
    outcome: 'allow',
    capabilities: ['mutation'],
  })
  let tailCount = 0
  for (const record of ordered) {
    if (prefix.has(record.event.id)) continue
    tailCount += 1
    state = applyEvent(state, record.event, record.authorization).state
  }
  return {
    state,
    source: tailCount === 0 ? 'checkpoint-only' : 'checkpoint-tail',
    checkpoint_reconstructed: checkpointReconstructed,
    authorization_complete: authorizationComplete,
  }
}

export function stateInfo(state: MaterializerState): StateInfo {
  const data = state[STATE]
  return {
    completeness: data.boundedRestore ? 'bounded_incomplete' : data.pending.size === 0 ? 'complete' : 'pending_parents',
    applied_count: data.nodes.size,
    pending_count: data.pending.size,
    rejected_count: data.rejected.size,
  }
}

export function observeMaterializer(state: MaterializerState): MaterializerObservation {
  const streamObservations: StreamObservation[] = STREAM_KINDS.map((kind) => {
    const entries = appendEntries(state, kind)
    return { kind, ...(entries.length === 0 ? {} : { entries }) }
  })
  let currentSnapshot: TaskCheckpointV3 | undefined
  let basis: ReplayBasis | undefined
  let basisError: string | undefined
  try {
    currentSnapshot = snapshot(state)
    basis = exportReplayBasis(state)
  } catch (error) {
    basisError = error instanceof Error ? error.message : String(error)
  }
  return {
    state: JSON.parse(encodeGoJson(encodeTaskState(materializedTask(state)))) as JsonObject,
    ...(currentSnapshot === undefined ? {} : { snapshot: JSON.parse(taskCheckpointJson(currentSnapshot)) as TaskCheckpointV3 }),
    ...(basis === undefined
      ? { replay_basis_error: basisError as string }
      : { replay_basis: JSON.parse(encodeGoJson(encodeReplayBasis(basis))) as ReplayBasis }),
    conflicts: conflicts(state),
    streams: streamObservations,
    comments: comments(state),
    comment_histories: commentHistories(state),
    pending: pendingOperations(state),
    frontier: frontier(state),
    state_info: stateInfo(state),
    ...(currentSnapshot === undefined ? {} : { v2_compatibility_revision: currentSnapshot.compatibility_revision }),
  }
}
