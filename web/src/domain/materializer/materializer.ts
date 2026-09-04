import { canonicalCommentAppendPayload, type CommentAppendPayload } from '../protocol/comments'
import type { Operation } from '../protocol/operation'
import {
  encodeArtifact,
  encodeTaskState,
  newTaskState,
  type StatusCategory,
  type TaskDependency,
  type TaskStateV3,
} from '../protocol/task-state'
import { validateOperationEvent } from '../protocol/validate'
import { compareGoStrings, encodeGoJson, encodeGoJsonSorted, parseJsonPreservingNumbers } from '../wire/canonical-json'
import { eventFingerprint, ZERO_HEX_64, type NostrEvent } from '../wire/nostr-event'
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
import { MaterializerError } from './types'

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

interface StoredComment {
  id: string
  payload: CommentAppendPayload
  creator: string
  createdAt: number
  signer: string
  imported?: JsonObject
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

function cloneData(input: StateData): StateData {
  const nodes = new Map<string, Node>()
  for (const [id, node] of input.nodes) {
    nodes.set(id, {
      context: cloneContext(node.context), fingerprint: node.fingerprint,
      parents: [...node.parents], ancestors: new Set(node.ancestors), authority: cloneAuthorization(node.authority),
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
    comments.set(id, {
      ...comment,
      payload: {
        ...comment.payload,
        ...(comment.payload.evidence === undefined ? {} : { evidence: comment.payload.evidence.map((artifact) => ({ ...artifact })) }),
      },
      ...(comment.imported === undefined ? {} : { imported: jsonClone(comment.imported) as JsonObject }),
    })
  }
  return {
    coordinate: { ...input.coordinate }, config: { ...input.config }, nodes, pending, rejected,
    frontier: [...input.frontier], registers, sets, dependencies, streams, comments,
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
    streams: new Map(), comments: new Map(),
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

function newNode(data: StateData, context: OperationContext, fingerprint: string, authority: AuthorizationDecision): Node {
  const ancestors = new Set<string>()
  for (const parentId of context.operation.parents ?? []) {
    ancestors.add(parentId)
    const parent = data.nodes.get(parentId)
    if (parent !== undefined) for (const ancestor of parent.ancestors) ancestors.add(ancestor)
  }
  return {
    context: cloneContext(context), fingerprint, parents: [...(context.operation.parents ?? [])],
    ancestors, authority: cloneAuthorization(authority),
  }
}

function causalReferences(operation: Operation): string[] {
  return canonicalStrings([
    ...(operation.parents ?? []),
    ...(operation.op === 'set/remove' ? operation.observed_adds ?? [] : []),
  ])
}

function missingReferences(data: StateData, operation: Operation): string[] {
  return causalReferences(operation).filter((id) => !data.nodes.has(id))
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

function addLifecycleEffects(data: StateData, node: Node, payload: JsonObject): Rejection | undefined {
  const action = (payload['action'] as string | undefined) ?? 'transition'
  if (!['transition', 'defer', 'undefer', 'reopen', 'archive', 'unarchive', 'duplicate-merge', 'supersede'].includes(action)) {
    return rejection('invalid_value', `lifecycle/transition payload: invalid lifecycle transition: unknown lifecycle action ${JSON.stringify(action)}`)
  }
  const status = (payload['status'] as string | undefined) ?? ''
  const category = (payload['status_category'] as string | undefined) ?? ''
  const workflow = (payload['workflow_state_id'] as string | undefined) ?? ''
  const currentStatus = decodedRegisterString(causalRegisterWinner(data.registers.get('status'), node))
  const currentArchived = causalRegisterWinner(data.registers.get('archived_at'), node)
  if (currentStatus === 'purged') return rejection('illegal_transition', 'purged task is terminal')
  if (action === 'archive') {
    if (status !== '' || category !== '' || workflow !== '') {
      return rejection('illegal_transition', 'lifecycle/transition payload: status, status_category, and workflow_state_id are not valid for archive')
    }
    if (currentArchived !== undefined && !currentArchived.clear) {
      return rejection('illegal_transition', 'lifecycle/transition payload: task is already archived')
    }
    addRegisterVersion(data.registers, 'archived_at', node, String(node.context.created_at), false)
    return undefined
  }
  if (action !== 'transition') {
    return rejection('illegal_transition', `lifecycle/transition payload: unsupported item-2 lifecycle action ${action}`)
  }
  if (status.trim() === '' || !STATUS_CATEGORIES.includes(category as StatusCategory)) {
    return rejection('illegal_transition', 'lifecycle/transition payload: status and valid status_category are required')
  }
  if (['duplicate', 'superseded', 'purged'].includes(currentStatus.trim().toLowerCase())) {
    return rejection('illegal_transition', `lifecycle/transition payload: reserved terminal status ${JSON.stringify(currentStatus)} cannot transition`)
  }
  addRegisterVersion(data.registers, 'status', node, encodeGoJson(status), false)
  addRegisterVersion(data.registers, 'status_category', node, encodeGoJson(category), false)
  addRegisterVersion(data.registers, 'workflow_state_id', node, encodeGoJson(workflow), false)
  addRegisterVersion(data.registers, 'status_reason', node, encodeGoJson((payload['reason'] as string | undefined) ?? ''), false)
  if (category === 'started') addRegisterVersion(data.registers, 'started_at', node, String(node.context.created_at), false)
  if (category === 'completed' || category === 'canceled') {
    addRegisterVersion(data.registers, 'closed_at', node, String(node.context.created_at), false)
    const reason = (payload['close_reason'] as string | undefined) ?? (payload['reason'] as string | undefined) ?? ''
    addRegisterVersion(data.registers, 'close_reason', node, encodeGoJson(reason), false)
  } else {
    addRegisterVersion(data.registers, 'closed_at', node, 'null', true)
    addRegisterVersion(data.registers, 'close_reason', node, 'null', true)
  }
  if (status.toLowerCase() === 'blocked') addRegisterVersion(data.registers, 'blocked_at', node, String(node.context.created_at), false)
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

function reduceComment(data: StateData, node: Node): Rejection | undefined {
  let canonical: ReturnType<typeof canonicalCommentAppendPayload>
  try {
    canonical = canonicalCommentAppendPayload(node.context.operation)
  } catch (error) {
    return rejection('invalid_value', `comment/append payload: invalid typed comment: ${error instanceof Error ? error.message : String(error)}`)
  }
  if (canonical.payload.action !== 'create') {
    return rejection('wrong_materializer_scope', `operation ${JSON.stringify(node.context.operation.op)} does not materialize item-2 value state`)
  }
  if (data.comments.has(node.context.event_id)) {
    return rejection('invalid_value', `comment create ID ${node.context.event_id} already exists`)
  }
  const parentId = canonical.payload.parent_id
  if (parentId !== undefined) {
    const parent = data.comments.get(parentId)
    if (parent === undefined || parent.payload.mode !== 'comment') {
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
  data.comments.set(node.context.event_id, {
    id: node.context.event_id, payload: canonical.payload, creator: node.context.signer,
    createdAt: node.context.created_at, signer: node.context.signer,
    ...(node.context.operation.import === undefined ? {} : { imported: jsonClone(node.context.operation.import as unknown as JsonObject) as JsonObject }),
  })
  addStream(data, 'comment', node, encodeGoJson(canonical.value))
  return undefined
}

function reduceOperation(data: StateData, node: Node): Rejection | undefined {
  const operation = node.context.operation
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
    case 'lifecycle/transition': {
      const decoded = lifecyclePayload(operation)
      if (decoded.error !== undefined) return decoded.error
      const effectError = addLifecycleEffects(data, node, decoded.payload as JsonObject)
      if (effectError !== undefined) return effectError
      addStream(data, 'lifecycle', node, decoded.canonical as string)
      return undefined
    }
    case 'claim/request': {
      const decoded = claimRequest(operation)
      if (decoded.error !== undefined) return decoded.error
      addStream(data, 'claim', node, decoded.canonical as string)
      return undefined
    }
    case 'comment/append':
      return reduceComment(data, node)
    default:
      return rejection('wrong_materializer_scope', `operation ${JSON.stringify(operation.op)} does not materialize task state`)
  }
}

function applyPrepared(data: StateData, context: OperationContext, fingerprint: string, authority: AuthorizationDecision): Rejection | undefined {
  const working = cloneData(data)
  const workingNode = newNode(working, context, fingerprint, authority)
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
    const values: string[] = []
    const seen = new Set<string>()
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
  const dependencies: TaskDependency[] = []
  const local = new Set<string>()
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
    value: jsonClone(parseJsonPreservingNumbers(entry.value)),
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

export function materializedTask(state: MaterializerState): TaskStateV3 {
  const data = state[STATE]
  const task = newTaskState(data.coordinate.task_id, data.coordinate.repository)
  for (const field of sortStrings(data.registers.keys())) {
    const register = data.registers.get(field) as Map<string, ScalarVersion>
    applyRegister(task, field, registerWinner(register))
  }
  projectSets(data, task)
  projectDependencies(data, task)
  const visibleComments = [...data.comments.values()].filter((comment) => comment.payload.mode === 'comment').length
  if (visibleComments !== 0) task.comment_count = visibleComments
  for (const field of STRING_SET_FIELDS) {
    const values = (task as unknown as Record<string, unknown>)[field]
    if (Array.isArray(values)) (task as unknown as Record<string, unknown>)[field] = canonicalStrings(values as string[])
  }
  return task
}

function orderedCommentIds(data: StateData): string[] {
  const ids = [...data.comments.keys()]
  const entries = new Map<string, StoredEntry>()
  for (const id of ids) {
    const node = data.nodes.get(id) as Node
    entries.set(id, { stream: 'comment', version: versionRef(node.context), parents: node.parents, value: 'null' })
  }
  return orderedEntries(entries, data.nodes).map((entry) => entry.version.event_id)
}

export function comments(state: MaterializerState): CommentRecord[] {
  const data = state[STATE]
  return orderedCommentIds(data).map((id, ordinal) => {
    const comment = data.comments.get(id) as StoredComment
    const payload = comment.payload
    return {
      id,
      mode: payload.mode,
      ...(payload.parent_id === undefined ? {} : { parent_id: payload.parent_id }),
      creator: comment.creator,
      created_at: comment.createdAt,
      current_revision_id: id,
      ...(payload.body === undefined ? {} : { body: payload.body }),
      ...(payload.format === undefined ? {} : { format: payload.format }),
      ...(payload.evidence === undefined ? {} : { evidence: payload.evidence.map((artifact) => jsonClone(encodeArtifact(artifact))) }),
      ...(payload.asserted_author === undefined ? {} : { asserted_author: payload.asserted_author }),
      ...(payload.asserted_created_at === undefined ? {} : { asserted_created_at: payload.asserted_created_at }),
      ...(comment.imported === undefined ? {} : { import: jsonClone(comment.imported) as JsonObject }),
      sort_ordinal: ordinal,
    }
  })
}

export function commentHistories(state: MaterializerState): CommentHistory[] {
  const data = state[STATE]
  return comments(state).map((record) => {
    const comment = data.comments.get(record.id) as StoredComment
    const payload = comment.payload
    const revision: CommentRevision = {
      comment_id: record.id,
      revision_event_id: record.id,
      action: 'create',
      mode: payload.mode,
      signer: comment.signer,
      created_at: comment.createdAt,
      ...(payload.body === undefined ? {} : { body: payload.body }),
      ...(payload.format === undefined ? {} : { format: payload.format }),
      ...(payload.evidence === undefined ? {} : { evidence: payload.evidence.map((artifact) => jsonClone(encodeArtifact(artifact))) }),
      ...(payload.asserted_author === undefined ? {} : { asserted_author: payload.asserted_author }),
      ...(payload.asserted_created_at === undefined ? {} : { asserted_created_at: payload.asserted_created_at }),
      ...(comment.imported === undefined ? {} : { import: jsonClone(comment.imported) as JsonObject }),
      revision_ordinal: 0,
    }
    return { comment_id: record.id, revisions: [revision] }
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

export function stateInfo(state: MaterializerState): StateInfo {
  const data = state[STATE]
  return {
    completeness: data.pending.size === 0 ? 'complete' : 'pending_parents',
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
  return {
    state: JSON.parse(encodeGoJson(encodeTaskState(materializedTask(state)))) as JsonObject,
    conflicts: conflicts(state),
    streams: streamObservations,
    comments: comments(state),
    comment_histories: commentHistories(state),
    pending: pendingOperations(state),
    frontier: frontier(state),
    state_info: stateInfo(state),
  }
}
