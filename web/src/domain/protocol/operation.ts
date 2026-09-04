import { encodeGoJson, parseJsonPreservingNumbers } from '../wire/canonical-json'
import { JsonNumber, WireError, type JsonObject, type JsonValue } from '../wire/types'
import {
  KIND_TASK_CHECKPOINT,
  assertPolicyCoordinate,
  assertRepositoryCoordinate,
  coordinateKind,
  isHex,
  isLowerHex,
  parseCycleCoordinate,
  parseProjectCoordinate,
  parseWorkflowConfigurationCoordinate,
  utf8Length,
} from './coordinates'
import { canonicalCommentAppendPayload } from './comments'
import { canonicalGateResponseV1 } from './gate'

export const SCHEMA_OPERATION_V1 = 'manifest.operation.v1'
export const MAX_OPERATION_BYTES = 64 << 10
export const MAX_PARENTS = 256
export const MAX_TARGETS = 32

export type OperationDomain = 'task' | 'comment' | 'gate'

export type OperationName =
  | 'field/set'
  | 'field/clear'
  | 'set/add'
  | 'set/remove'
  | 'dependency/add'
  | 'dependency/remove'
  | 'checkpoint/append'
  | 'lifecycle/transition'
  | 'claim/request'
  | 'claim/grant'
  | 'claim/release'
  | 'review/request'
  | 'review/approve'
  | 'review/reject'
  | 'evidence/attach'
  | 'execution/start'
  | 'execution/update'
  | 'execution/end'
  | 'session/start'
  | 'session/update'
  | 'session/end'
  | 'quality/require'
  | 'quality/respond'
  | 'delete/soft'
  | 'delete/restore'
  | 'delete/purge-marker'
  | 'comment/append'
  | 'gate/respond'

export const TASK_OPERATIONS: readonly OperationName[] = Object.freeze([
  'field/set', 'field/clear', 'set/add', 'set/remove',
  'dependency/add', 'dependency/remove', 'checkpoint/append', 'lifecycle/transition',
  'claim/request', 'claim/grant', 'claim/release',
  'review/request', 'review/approve', 'review/reject', 'evidence/attach',
  'execution/start', 'execution/update', 'execution/end',
  'session/start', 'session/update', 'session/end',
  'quality/require', 'quality/respond',
  'delete/soft', 'delete/restore', 'delete/purge-marker',
])

export const COMMENT_OPERATIONS: readonly OperationName[] = Object.freeze(['comment/append'])
export const GATE_OPERATIONS: readonly OperationName[] = Object.freeze(['gate/respond'])
export const MATERIALIZED_OPERATIONS: readonly OperationName[] = Object.freeze([
  ...TASK_OPERATIONS,
  ...COMMENT_OPERATIONS,
  ...GATE_OPERATIONS,
])

const OPERATION_DOMAINS = new Map<string, OperationDomain>([
  ...TASK_OPERATIONS.map((name) => [name, 'task'] as const),
  ...COMMENT_OPERATIONS.map((name) => [name, 'comment'] as const),
  ...GATE_OPERATIONS.map((name) => [name, 'gate'] as const),
])

export interface DependencyEdge {
  id: string
  source: string
  target: string
  type: string
  gate_mode?: string
  metadata?: JsonValue
}

export interface ImportMetadata {
  batch_id: string
  source: string
  source_id?: string
}

export interface Operation {
  schema: string
  domain: OperationDomain
  op: OperationName
  repository: string
  targets?: string[]
  task_id?: string
  policy: string
  policy_event_id: string
  parents?: string[]
  base_checkpoint?: string
  grant?: string
  workflow?: string
  workflow_event_id?: string
  field?: string
  element_id?: string
  observed_adds?: string[]
  edge_id?: string
  edge?: DependencyEdge
  value?: JsonValue
  import?: ImportMetadata
}

function fail(message: string): never {
  throw new WireError('operation', message)
}

function object(value: JsonValue | undefined, field: string): JsonObject {
  if (
    value === undefined ||
    value === null ||
    typeof value !== 'object' ||
    Array.isArray(value) ||
    value instanceof JsonNumber
  ) {
    fail(`${field} must be an object`)
  }
  return value as JsonObject
}

function stringValue(value: JsonValue | undefined, field: string): string {
  if (value === undefined || value === null) {
    return ''
  }
  if (typeof value !== 'string') {
    fail(`${field} must be a string`)
  }
  return value
}

function stringArray(value: JsonValue | undefined, field: string): string[] {
  if (value === undefined || value === null) {
    return []
  }
  if (!Array.isArray(value)) {
    fail(`${field} must be an array`)
  }
  return value.map((entry, index) => stringValue(entry, `${field}[${index}]`))
}

function rejectUnknown(source: JsonObject, fields: readonly string[], field: string): void {
  for (const key of Object.keys(source)) {
    if (!fields.includes(key)) {
      fail(`${field}: unknown field ${JSON.stringify(key)}`)
    }
  }
}

function decodeEdge(value: JsonValue | undefined): DependencyEdge | undefined {
  if (value === undefined || value === null) {
    return undefined
  }
  const source = object(value, 'edge')
  rejectUnknown(source, ['id', 'source', 'target', 'type', 'gate_mode', 'metadata'], 'edge')
  return {
    id: stringValue(source['id'], 'edge.id'),
    source: stringValue(source['source'], 'edge.source'),
    target: stringValue(source['target'], 'edge.target'),
    type: stringValue(source['type'], 'edge.type'),
    ...(stringValue(source['gate_mode'], 'edge.gate_mode') === ''
      ? {}
      : { gate_mode: stringValue(source['gate_mode'], 'edge.gate_mode') }),
    ...(Object.prototype.hasOwnProperty.call(source, 'metadata') ? { metadata: source['metadata'] as JsonValue } : {}),
  }
}

function decodeImport(value: JsonValue | undefined): ImportMetadata | undefined {
  if (value === undefined || value === null) {
    return undefined
  }
  const source = object(value, 'import')
  rejectUnknown(source, ['batch_id', 'source', 'source_id'], 'import')
  const sourceId = stringValue(source['source_id'], 'import.source_id')
  return {
    batch_id: stringValue(source['batch_id'], 'import.batch_id'),
    source: stringValue(source['source'], 'import.source'),
    ...(sourceId === '' ? {} : { source_id: sourceId }),
  }
}

const OPERATION_FIELDS = [
  'schema', 'domain', 'op', 'repository', 'targets', 'task_id', 'policy', 'policy_event_id',
  'parents', 'base_checkpoint', 'grant', 'workflow', 'workflow_event_id', 'field', 'element_id',
  'observed_adds', 'edge_id', 'edge', 'value', 'import',
] as const

/** Decodes the closed Operation struct while preserving JSON number literals in value fields. */
export function decodeOperation(content: string): Operation {
  let decoded: JsonValue
  try {
    decoded = parseJsonPreservingNumbers(content, true)
  } catch (error) {
    fail(`decode operation content: ${(error as Error).message}`)
  }
  const source = object(decoded, 'content')
  rejectUnknown(source, OPERATION_FIELDS, 'content')
  const targets = stringArray(source['targets'], 'targets')
  const parents = stringArray(source['parents'], 'parents')
  const observedAdds = stringArray(source['observed_adds'], 'observed_adds')
  const taskId = stringValue(source['task_id'], 'task_id')
  const baseCheckpoint = stringValue(source['base_checkpoint'], 'base_checkpoint')
  const grant = stringValue(source['grant'], 'grant')
  const workflow = stringValue(source['workflow'], 'workflow')
  const workflowEventId = stringValue(source['workflow_event_id'], 'workflow_event_id')
  const field = stringValue(source['field'], 'field')
  const elementId = stringValue(source['element_id'], 'element_id')
  const edgeId = stringValue(source['edge_id'], 'edge_id')
  return {
    schema: stringValue(source['schema'], 'schema'),
    domain: stringValue(source['domain'], 'domain') as OperationDomain,
    op: stringValue(source['op'], 'op') as OperationName,
    repository: stringValue(source['repository'], 'repository'),
    ...(targets.length === 0 ? {} : { targets }),
    ...(taskId === '' ? {} : { task_id: taskId }),
    policy: stringValue(source['policy'], 'policy'),
    policy_event_id: stringValue(source['policy_event_id'], 'policy_event_id'),
    ...(parents.length === 0 ? {} : { parents }),
    ...(baseCheckpoint === '' ? {} : { base_checkpoint: baseCheckpoint }),
    ...(grant === '' ? {} : { grant }),
    ...(workflow === '' ? {} : { workflow }),
    ...(workflowEventId === '' ? {} : { workflow_event_id: workflowEventId }),
    ...(field === '' ? {} : { field }),
    ...(elementId === '' ? {} : { element_id: elementId }),
    ...(observedAdds.length === 0 ? {} : { observed_adds: observedAdds }),
    ...(edgeId === '' ? {} : { edge_id: edgeId }),
    ...(decodeEdge(source['edge']) === undefined ? {} : { edge: decodeEdge(source['edge']) as DependencyEdge }),
    ...(Object.prototype.hasOwnProperty.call(source, 'value') ? { value: source['value'] as JsonValue } : {}),
    ...(decodeImport(source['import']) === undefined ? {} : { import: decodeImport(source['import']) as ImportMetadata }),
  }
}

function strings(values: readonly string[] | undefined): string[] | undefined {
  return values === undefined || values.length === 0 ? undefined : [...values]
}

function text(value: string | undefined): string | undefined {
  return value === undefined || value === '' ? undefined : value
}

function encodeEdge(edge: DependencyEdge): JsonObject {
  return {
    id: edge.id,
    source: edge.source,
    target: edge.target,
    type: edge.type,
    gate_mode: text(edge.gate_mode),
    metadata: edge.metadata,
  }
}

function encodeImport(value: ImportMetadata): JsonObject {
  return { batch_id: value.batch_id, source: value.source, source_id: text(value.source_id) }
}

/** Returns the Go struct-ordered JSON object used in replay-basis observations. */
export function encodeOperation(operation: Operation): JsonObject {
  return {
    schema: operation.schema,
    domain: operation.domain,
    op: operation.op,
    repository: operation.repository,
    targets: strings(operation.targets),
    task_id: text(operation.task_id),
    policy: operation.policy,
    policy_event_id: operation.policy_event_id,
    parents: strings(operation.parents),
    base_checkpoint: text(operation.base_checkpoint),
    grant: text(operation.grant),
    workflow: text(operation.workflow),
    workflow_event_id: text(operation.workflow_event_id),
    field: text(operation.field),
    element_id: text(operation.element_id),
    observed_adds: strings(operation.observed_adds),
    edge_id: text(operation.edge_id),
    edge: operation.edge === undefined ? undefined : encodeEdge(operation.edge),
    value: operation.value,
    import: operation.import === undefined ? undefined : encodeImport(operation.import),
  }
}

export function operationJson(operation: Operation): string {
  return encodeGoJson(encodeOperation(operation))
}

export function validOperationIdentifier(value: string): boolean {
  return value.length !== 0 && utf8Length(value) <= 256 && value.trim() === value && !/[\0\r\n]/.test(value)
}

function sortedUniqueHexIds(values: readonly string[]): boolean {
  for (let index = 0; index < values.length; index += 1) {
    const value = values[index] as string
    if (!isLowerHex(value, 32) || (index > 0 && (values[index - 1] as string) >= value)) {
      return false
    }
  }
  return true
}

function validateWorkflowPin(operation: Operation): void {
  const workflow = operation.workflow ?? ''
  const revision = operation.workflow_event_id ?? ''
  if (workflow === '' && revision === '') {
    return
  }
  if (workflow === '' || revision === '') {
    fail('workflow and workflow_event_id must be set together')
  }
  if (operation.domain !== 'task') {
    fail('only task-domain operations may pin a workflow configuration')
  }
  const parsed = parseWorkflowConfigurationCoordinate(workflow)
  if (parsed.repository !== operation.repository) {
    fail('workflow configuration is not anchored in the operation repository')
  }
  if (!isLowerHex(revision, 32)) {
    fail('workflow_event_id must be a lowercase event ID')
  }
}

function validateProjectMembership(operation: Operation): void {
  if (operation.field !== 'project_ids') {
    return
  }
  if (operation.op !== 'set/add' && operation.op !== 'set/remove') {
    fail('project_ids is changed only by set/add and set/remove')
  }
  const coordinate = operation.element_id ?? ''
  const parsed = parseProjectCoordinate(coordinate)
  if (parsed.repository !== operation.repository) {
    fail(`project_ids element_id must be a project in repository ${operation.repository}`)
  }
  if (operation.targets?.length !== 1 || operation.targets[0] !== coordinate) {
    fail('project_ids requires exactly the project coordinate as its target')
  }
  if (operation.op === 'set/remove') {
    if (operation.value !== undefined) {
      fail('project_ids set/remove forbids value; the coordinate is already the element id')
    }
    return
  }
  if (typeof operation.value !== 'string') {
    fail('project_ids value must be the project coordinate string')
  }
  if (operation.value !== coordinate) {
    fail('project_ids value must equal its element_id')
  }
}

function validateCycleMembership(operation: Operation): void {
  if (operation.field !== 'cycle_id') {
    return
  }
  if (operation.op !== 'field/set' && operation.op !== 'field/clear') {
    fail('cycle_id is changed only by field/set and field/clear')
  }
  if (operation.targets?.length !== 1) {
    fail('cycle_id requires exactly the cycle coordinate as its target')
  }
  const coordinate = operation.targets[0] as string
  const parsed = parseCycleCoordinate(coordinate)
  if (parsed.repository !== operation.repository) {
    fail(`cycle_id target must be a cycle in repository ${operation.repository}`)
  }
  if (operation.op === 'field/clear') {
    if (operation.value !== undefined) {
      fail('cycle_id field/clear forbids value; the target names the cycle being left')
    }
    return
  }
  if (typeof operation.value !== 'string') {
    fail('cycle_id value must be the cycle coordinate string')
  }
  if (operation.value !== coordinate) {
    fail('cycle_id value must equal its target')
  }
}

function validateOperationShape(operation: Operation): Operation {
  const hasValue = operation.value !== undefined
  let validated = operation
  switch (operation.op) {
    case 'field/set':
      if ((operation.field ?? '') === '' || !hasValue) {
        fail('field/set requires field and value')
      }
      break
    case 'field/clear':
      if ((operation.field ?? '') === '' || hasValue) {
        fail('field/clear requires field and forbids value')
      }
      break
    case 'set/add':
      if ((operation.field ?? '') === '' || (operation.element_id ?? '') === '' || !hasValue) {
        fail('set/add requires field, element_id, and value')
      }
      break
    case 'set/remove':
      if (
        (operation.field ?? '') === '' ||
        (operation.element_id ?? '') === '' ||
        operation.observed_adds === undefined ||
        operation.observed_adds.length === 0 ||
        !sortedUniqueHexIds(operation.observed_adds)
      ) {
        fail('set/remove requires field, element_id, and sorted observed add event IDs')
      }
      break
    case 'dependency/add':
      if (
        operation.edge === undefined ||
        operation.edge.id === '' ||
        operation.edge.source === '' ||
        operation.edge.target === '' ||
        operation.edge.type === ''
      ) {
        fail('dependency/add requires a complete edge')
      }
      break
    case 'dependency/remove':
      if ((operation.edge_id ?? '') === '') {
        fail('dependency/remove requires edge_id')
      }
      break
    case 'comment/append': {
      const canonical = canonicalCommentAppendPayload(operation)
      validated = { ...operation, value: canonical.value }
      break
    }
    case 'gate/respond': {
      if (
        operation.domain !== 'gate' ||
        !validOperationIdentifier(operation.task_id ?? '') ||
        (operation.field ?? '') !== '' ||
        (operation.element_id ?? '') !== '' ||
        (operation.observed_adds?.length ?? 0) !== 0 ||
        (operation.edge_id ?? '') !== '' ||
        operation.edge !== undefined ||
        (operation.base_checkpoint ?? '') !== ''
      ) {
        fail('gate/respond requires task_id and forbids task field, set, dependency, and checkpoint selectors')
      }
      const canonical = canonicalGateResponseV1(operation.value)
      validated = { ...operation, value: canonical.value }
      break
    }
    default:
      if (!hasValue) {
        fail(`operation ${JSON.stringify(operation.op)} requires value`)
      }
  }
  validateProjectMembership(validated)
  validateCycleMembership(validated)
  return validated
}

/** Applies the content-only portion of Go's ValidateOperationEvent. */
export function validateOperationContent(content: string): Operation {
  let operation = decodeOperation(content)
  if (operation.schema !== SCHEMA_OPERATION_V1) {
    throw new WireError('operation', `unsupported manifest schema: ${JSON.stringify(operation.schema)}`)
  }
  if (operation.domain !== 'task' && operation.domain !== 'comment' && operation.domain !== 'gate') {
    fail(`unknown operation domain ${JSON.stringify(operation.domain)}`)
  }
  const expectedDomain = OPERATION_DOMAINS.get(operation.op)
  if (expectedDomain === undefined) {
    fail(`unknown operation ${JSON.stringify(operation.op)}`)
  }
  if (expectedDomain !== operation.domain) {
    fail(`operation ${JSON.stringify(operation.op)} does not belong to domain ${JSON.stringify(operation.domain)}`)
  }
  assertRepositoryCoordinate(operation.repository)
  assertPolicyCoordinate(operation.policy, operation.repository)
  if (!isHex(operation.policy_event_id, 32)) {
    fail('policy_event_id must be an event ID')
  }
  if ((operation.targets?.length ?? 0) > MAX_TARGETS) {
    fail(`targets exceed ${MAX_TARGETS}`)
  }
  for (const target of operation.targets ?? []) {
    coordinateKind(target)
  }
  if (!validOperationIdentifier(operation.task_id ?? '')) {
    fail(`task_id is required for ${JSON.stringify(operation.domain)} operations`)
  }
  if ((operation.parents?.length ?? 0) > MAX_PARENTS || !sortedUniqueHexIds(operation.parents ?? [])) {
    fail(`parents must be at most ${MAX_PARENTS} sorted unique event IDs`)
  }
  if (operation.base_checkpoint !== undefined && coordinateKind(operation.base_checkpoint) !== KIND_TASK_CHECKPOINT) {
    fail(`base_checkpoint must be a kind ${KIND_TASK_CHECKPOINT} coordinate`)
  }
  if (operation.grant !== undefined && !isHex(operation.grant, 32)) {
    fail('grant must be an event ID')
  }
  validateWorkflowPin(operation)
  if (operation.import !== undefined && (operation.import.batch_id === '' || operation.import.source === '')) {
    fail('import metadata requires batch_id and source')
  }
  operation = validateOperationShape(operation)
  return operation
}
