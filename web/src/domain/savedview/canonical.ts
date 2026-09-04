import {
  KIND_COLLABORATION_ENTITY,
  KIND_REPOSITORY,
  coordinateParts,
  isLowerHex,
  isTeamPolicyIdentifier,
  parseCycleCoordinate,
  parseDValue,
  parseProjectCoordinate,
  teamAnchorRepository,
  utf8Length,
} from '../protocol/coordinates'
import { encodeTaskState } from '../protocol/task-state'
import { compareGoStrings, encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import type { JsonObject, JsonValue } from '../wire/types'
import {
  SCHEMA_SAVED_VIEW_V1,
  type EvaluationInput,
  type FactSnapshot,
  type GraphEdgeFact,
  type SavedViewV1,
  type ScopeFacts,
  type SearchDocument,
  type SearchField,
  type TaskFact,
  type ViewDateBoundV1,
  type ViewDisplayV1,
  type ViewExpressionV1,
  type ViewGraphRelation,
  type ViewGroupV1,
  type ViewPredicateField,
  type ViewPredicateOperator,
  type ViewPredicateV1,
  type ViewSortField,
  type ViewSortV1,
} from './types'

const MAX_NAME_BYTES = 128
const MAX_DESCRIPTION_BYTES = 4 << 10
const MAX_PAYLOAD_BYTES = 96 << 10
const MAX_FILTER_BYTES = 64 << 10
const MAX_FILTER_NODES = 256
const MAX_FILTER_DEPTH = 16
const MIN_BRANCH_CHILDREN = 2
const MAX_BRANCH_CHILDREN = 32
const MAX_PREDICATE_VALUES = 64
const MAX_TERMS = 32
const MAX_TERM_CODE_POINTS = 64
const MAX_MATCH_VALUE_BYTES = 128
const MAX_SORT_KEYS = 3
const MAX_COLUMNS = 16
const MIN_GRAPH_DEPTH = 1
const MAX_GRAPH_DEPTH = 16
const MAX_RELATIVE_DAYS = 3650
const MAX_WORKFLOW_PRIORITY = 4

const NODE_KINDS = new Set(['and', 'not', 'or', 'predicate'])
const SCOPES = new Set(['personal', 'repository', 'team'])
const ACTIONS = new Set(['create', 'delete', 'share', 'update'])
const STATUS_CATEGORIES = new Set(['triage', 'backlog', 'unstarted', 'started', 'completed', 'canceled'])
const GRAPH_RELATIONS = new Set<ViewGraphRelation>([
  'blocked-by', 'blocks', 'caused-by', 'discovered-from', 'parent-child',
  'related', 'supersedes', 'tracks', 'until', 'validates',
])
const SORT_FIELDS = new Set<ViewSortField>([
  'assignee', 'created-at', 'cycle', 'due-at', 'priority', 'project', 'relevance',
  'status', 'status-category', 'task-id', 'team', 'title', 'updated-at',
])
const GROUP_FIELDS = new Set([
  'assignee', 'cycle', 'issue-type', 'priority', 'project', 'status', 'status-category', 'team',
])
const COLUMNS = new Set([
  'assignee', 'created-at', 'cycle', 'due-at', 'issue-type', 'labels', 'priority',
  'project', 'status', 'team', 'title', 'updated-at',
])
const FIELD_OPERATORS: Readonly<Record<ViewPredicateField, readonly ViewPredicateOperator[]>> = {
  status: ['in'],
  'status-category': ['in'],
  assignee: ['in', 'is-missing'],
  priority: ['in', 'is-missing'],
  'issue-type': ['in', 'is-missing'],
  labels: ['contains-all', 'contains-any', 'is-missing'],
  'created-at': ['range', 'is-missing'],
  'updated-at': ['range', 'is-missing'],
  'due-at': ['range', 'is-missing'],
  project: ['in', 'is-missing'],
  cycle: ['in', 'is-missing'],
  team: ['in', 'is-missing'],
  'full-text': ['all-terms'],
  'dependency-to': ['traverse'],
  'dependency-from': ['traverse'],
  'descendant-of': ['traverse'],
  'ancestor-of': ['traverse'],
}

function fail(message: string): never {
  throw new Error(message)
}

function sorted<T extends string>(values: readonly T[]): T[] {
  return [...values].sort(compareGoStrings)
}

function nonempty<T>(values: readonly T[] | undefined): T[] | undefined {
  return values === undefined || values.length === 0 ? undefined : [...values]
}

function stringField(value: string | undefined): string | undefined {
  return value === undefined || value === '' ? undefined : value
}

function trueField(value: boolean | undefined): boolean | undefined {
  return value === true ? true : undefined
}

function integer(value: number, message: string): void {
  if (!Number.isSafeInteger(value)) fail(message)
}

function canonicalText(value: string): boolean {
  return value === value.trim() && !/[\0\r\n\t]/u.test(value)
}

function validIdentifier(value: string): boolean {
  return value.length !== 0 && utf8Length(value) <= 256 && value === value.trim() && !/[\0\r\n]/u.test(value)
}

function coordinateKind(value: string): number {
  try {
    return coordinateParts(value).kind
  } catch {
    return fail('invalid addressable coordinate')
  }
}

function validateRepositoryCoordinate(value: string): void {
  if (coordinateKind(value) !== KIND_REPOSITORY) fail('repository coordinate must use kind 30617')
}

function validatePolicyCoordinate(value: string, repository: string): void {
  let parts: ReturnType<typeof coordinateParts>
  try {
    parts = coordinateParts(value)
  } catch {
    fail(`policy coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  }
  if (parts.kind !== KIND_COLLABORATION_ENTITY) fail(`policy coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  try {
    const d = parseDValue(parts.d)
    if (d.namespace !== 'policy' || d.scope !== repository || d.id !== 'current') throw new Error()
  } catch {
    fail('policy coordinate must identify policy:<repository>:current')
  }
}

function scopeToken(scope: SavedViewV1['scope'], repository: string, team: string | undefined): string {
  try {
    validateRepositoryCoordinate(repository)
  } catch (error) {
    fail(`view repository: ${(error as Error).message}`)
  }
  if (scope === 'personal' || scope === 'repository') {
    if ((team ?? '').trim() !== '') fail(`a ${scope} view must not name a team`)
    return repository
  }
  if (scope === 'team') {
    if (team === undefined || team === '' || team !== team.trim()) fail('a team view must name a canonical team coordinate')
    let anchor: string
    try {
      anchor = teamAnchorRepository(team)
    } catch (error) {
      fail(`view team: ${(error as Error).message}`)
    }
    if (anchor !== repository) fail(`view team is not anchored in repository ${repository}`)
    return team
  }
  return fail('view scope must be personal, team, or repository')
}

function parseSavedViewCoordinate(coordinate: string): {
  owner: string
  scope: SavedViewV1['scope']
  token: string
  id: string
} {
  let parts: ReturnType<typeof coordinateParts>
  try {
    parts = coordinateParts(coordinate)
  } catch (error) {
    fail((error as Error).message.replace(/^coordinate:\s*/u, ''))
  }
  if (parts.kind !== KIND_COLLABORATION_ENTITY) fail(`saved view coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  let d: ReturnType<typeof parseDValue>
  try {
    d = parseDValue(parts.d)
  } catch (error) {
    fail((error as Error).message.replace(/^d:\s*/u, ''))
  }
  if (d.namespace !== 'view') fail('saved view coordinate must use the "view" namespace')
  const dot = d.id.indexOf('.')
  if (dot === -1) fail('view coordinate id: view entity id must be <scope>.<id>')
  const rawScope = d.id.slice(0, dot)
  const id = d.id.slice(dot + 1)
  if (!SCOPES.has(rawScope)) fail('view coordinate id: view scope must be personal, team, or repository')
  if (!isTeamPolicyIdentifier(id)) fail('view coordinate id: view id must be a canonical lowercase identifier no longer than 64 bytes')
  const scope = rawScope as SavedViewV1['scope']
  try {
    scopeToken(scope, scope === 'team' ? teamAnchorRepository(d.scope) : d.scope, scope === 'team' ? d.scope : undefined)
  } catch (error) {
    fail((error as Error).message)
  }
  if (!isLowerHex(parts.author, 32)) fail('view coordinate owner must be a lowercase public key')
  return { owner: parts.author, scope, token: d.scope, id }
}

function lineage(payload: SavedViewV1): void {
  if (payload.previous_event_id !== undefined && payload.previous_event_id !== '' && !isLowerHex(payload.previous_event_id, 32)) {
    fail('previous_event_id must be a lowercase event ID')
  }
  const root = payload.action === 'create' || payload.action === 'share'
  if (root && stringField(payload.previous_event_id) !== undefined) {
    fail(`a ${payload.action} revision opens a lineage and must not name a previous_event_id`)
  }
  if (!root && stringField(payload.previous_event_id) === undefined) {
    fail(`a ${payload.action} revision must name the previous_event_id it replaces`)
  }
  if (payload.action === 'create' && payload.scope !== 'personal') {
    fail(`create opens a personal view; a ${payload.scope} view is opened by share`)
  }
  if (payload.action === 'share' && payload.scope === 'personal') {
    fail('share opens a team or repository view; a personal view is opened by create')
  }
  const source = stringField(payload.source_view)
  const sourceEvent = stringField(payload.source_view_event_id)
  if (source === undefined && sourceEvent === undefined) return
  if (payload.action !== 'share') fail('share provenance belongs only to a share revision')
  if (source === undefined || sourceEvent === undefined) fail('source_view and source_view_event_id must be set together')
  if (source === payload.view_coordinate) fail('source_view must not name this view')
  if (!isLowerHex(sourceEvent, 32)) fail('source_view_event_id must be a lowercase event ID')
  const sourceCoordinate = parseSavedViewCoordinate(source)
  const sourceRepository = sourceCoordinate.scope === 'team' ? teamAnchorRepository(sourceCoordinate.token) : sourceCoordinate.token
  if (sourceRepository !== payload.repository) fail(`source_view is not anchored in repository ${payload.repository}`)
}

function graphField(field: ViewPredicateField): boolean {
  return field === 'dependency-to' || field === 'dependency-from' || field === 'descendant-of' || field === 'ancestor-of'
}

function graphTarget(value: string): boolean {
  if (!canonicalText(value)) fail(`target ${JSON.stringify(value)} is not canonical text`)
  if (value.includes(':')) {
    try {
      coordinateKind(value)
    } catch {
      fail(`target ${JSON.stringify(value)} is not an addressable coordinate`)
    }
    return false
  }
  if (!validIdentifier(value)) fail(`target ${JSON.stringify(value)} is not a task id`)
  return true
}

function validateMatchValue(field: ViewPredicateField, value: string, repository: string): void {
  switch (field) {
    case 'status':
    case 'issue-type':
      if (!canonicalText(value) || value === '' || utf8Length(value) > MAX_MATCH_VALUE_BYTES || value !== value.toLowerCase()) {
        fail(`${field} value ${JSON.stringify(value)} must be canonical lowercase text no longer than ${MAX_MATCH_VALUE_BYTES} bytes`)
      }
      return
    case 'status-category':
      if (!STATUS_CATEGORIES.has(value)) fail(`status-category value ${JSON.stringify(value)} is unknown`)
      return
    case 'assignee':
    case 'labels':
      if (!canonicalText(value) || value === '' || utf8Length(value) > MAX_MATCH_VALUE_BYTES) {
        fail(`${field} value ${JSON.stringify(value)} must be canonical text no longer than ${MAX_MATCH_VALUE_BYTES} bytes`)
      }
      return
    case 'project': {
      let anchor: string
      try { anchor = parseProjectCoordinate(value).repository } catch (error) { fail(`project value: ${(error as Error).message}`) }
      if (anchor !== repository) fail(`project value ${JSON.stringify(value)} is not anchored in repository ${repository}`)
      return
    }
    case 'cycle': {
      let anchor: string
      try { anchor = parseCycleCoordinate(value).repository } catch (error) { fail(`cycle value: ${(error as Error).message}`) }
      if (anchor !== repository) fail(`cycle value ${JSON.stringify(value)} is not anchored in repository ${repository}`)
      return
    }
    case 'team': {
      let anchor: string
      try { anchor = teamAnchorRepository(value) } catch (error) { fail(`team value: ${(error as Error).message}`) }
      if (anchor !== repository) fail(`team value ${JSON.stringify(value)} is not anchored in repository ${repository}`)
      return
    }
    case 'dependency-to':
      try { graphTarget(value) } catch (error) { fail(`dependency-to value: ${(error as Error).message}`) }
      return
    case 'dependency-from':
    case 'descendant-of':
    case 'ancestor-of': {
      let local = false
      try { local = graphTarget(value) } catch (error) { fail(`${field} value: ${(error as Error).message}`) }
      if (!local) fail(`${field} value ${JSON.stringify(value)} must be a local task id`)
      return
    }
    default:
      fail(`field ${JSON.stringify(field)} does not take string values`)
  }
}

function canonicalValues(field: ViewPredicateField, input: readonly string[] | undefined, repository: string): string[] {
  if (input === undefined || input.length === 0) fail(`${field} requires at least one value`)
  if (input.length > MAX_PREDICATE_VALUES) fail(`${field} must carry at most ${MAX_PREDICATE_VALUES} values`)
  const values = sorted(input)
  values.forEach((value, index) => {
    if (index > 0 && values[index - 1] === value) fail(`${field} repeats value ${JSON.stringify(value)}`)
    validateMatchValue(field, value, repository)
  })
  return values
}

function canonicalNumbers(input: readonly number[] | undefined): number[] {
  if (input === undefined || input.length === 0) fail('priority in requires at least one value')
  if (input.length > MAX_PREDICATE_VALUES) fail(`priority in must carry at most ${MAX_PREDICATE_VALUES} values`)
  const numbers = [...input].sort((left, right) => left - right)
  numbers.forEach((number, index) => {
    integer(number, `priority value ${number} is outside P0-P${MAX_WORKFLOW_PRIORITY}`)
    if (index > 0 && numbers[index - 1] === number) fail(`priority in repeats value ${number}`)
    if (number < 0 || number > MAX_WORKFLOW_PRIORITY) fail(`priority value ${number} is outside P0-P${MAX_WORKFLOW_PRIORITY}`)
  })
  return numbers
}

function normalizeTerms(input: string): string[] {
  const terms: string[] = []
  let current = ''
  const flush = (): void => {
    if (current !== '') terms.push(current)
    current = ''
  }
  for (const point of input) {
    if (/^[\p{L}\p{N}]$/u.test(point)) current += point.toLowerCase()
    else flush()
  }
  flush()
  return terms
}

function canonicalTerms(input: readonly string[] | undefined): string[] {
  if (input === undefined || input.length === 0) fail('full-text all-terms requires at least one term')
  if (input.length > MAX_TERMS) fail(`full-text all-terms must carry at most ${MAX_TERMS} terms`)
  const terms = sorted(input)
  terms.forEach((term, index) => {
    if (index > 0 && terms[index - 1] === term) fail(`full-text all-terms repeats term ${JSON.stringify(term)}`)
    if ([...term].length > MAX_TERM_CODE_POINTS) fail(`full-text term ${JSON.stringify(term)} exceeds ${MAX_TERM_CODE_POINTS} code points`)
    const normalized = sorted([...new Set(normalizeTerms(term))])
    if (normalized.length !== 1 || normalized[0] !== term) {
      fail(`full-text term ${JSON.stringify(term)} is not a single normalized term`)
    }
  })
  return terms
}

function validateBound(field: ViewPredicateField, side: 'from' | 'to', bound: ViewDateBoundV1): ViewDateBoundV1 {
  const hasAt = bound.at !== undefined
  const hasRelative = bound.relative_days !== undefined
  if (hasAt && hasRelative) fail(`${field} range ${side} sets both at and relative_days`)
  if (!hasAt && !hasRelative) fail(`${field} range ${side} sets neither at nor relative_days`)
  if (bound.at !== undefined) integer(bound.at, `${field} range ${side} at must be an integer`)
  if (bound.relative_days !== undefined) {
    integer(bound.relative_days, `${field} range ${side} relative_days must be within +/-${MAX_RELATIVE_DAYS}`)
    if (bound.relative_days < -MAX_RELATIVE_DAYS || bound.relative_days > MAX_RELATIVE_DAYS) {
      fail(`${field} range ${side} relative_days must be within +/-${MAX_RELATIVE_DAYS}`)
    }
  }
  return { at: bound.at, relative_days: bound.relative_days }
}

function canonicalRange(predicate: ViewPredicateV1): { from?: ViewDateBoundV1; to?: ViewDateBoundV1 } {
  if (predicate.from === undefined && predicate.to === undefined) fail(`${predicate.field} range requires at least one bound`)
  const from = predicate.from === undefined ? undefined : validateBound(predicate.field, 'from', predicate.from)
  const to = predicate.to === undefined ? undefined : validateBound(predicate.field, 'to', predicate.to)
  if (from?.at !== undefined && to?.at !== undefined && from.at >= to.at) {
    fail(`${predicate.field} range is empty: from must be before to`)
  }
  if (from?.relative_days !== undefined && to?.relative_days !== undefined && from.relative_days >= to.relative_days) {
    fail(`${predicate.field} range is empty: from must be before to`)
  }
  return { from, to }
}

function canonicalGraph(predicate: ViewPredicateV1, values: readonly string[]): ViewGraphRelation[] | undefined {
  const depth = predicate.depth ?? 0
  integer(depth, `${predicate.field} depth must be between ${MIN_GRAPH_DEPTH} and ${MAX_GRAPH_DEPTH}`)
  if (depth < MIN_GRAPH_DEPTH || depth > MAX_GRAPH_DEPTH) {
    fail(`${predicate.field} depth must be between ${MIN_GRAPH_DEPTH} and ${MAX_GRAPH_DEPTH}`)
  }
  let relations: ViewGraphRelation[] | undefined
  if (predicate.field === 'dependency-to' || predicate.field === 'dependency-from') {
    if (predicate.relations === undefined || predicate.relations.length === 0) fail(`${predicate.field} requires at least one relation`)
    if (predicate.relations.length > GRAPH_RELATIONS.size) fail(`${predicate.field} must carry at most ${GRAPH_RELATIONS.size} relations`)
    relations = sorted(predicate.relations)
    relations.forEach((relation, index) => {
      if (index > 0 && relations?.[index - 1] === relation) fail(`${predicate.field} repeats relation ${JSON.stringify(relation)}`)
      if (!GRAPH_RELATIONS.has(relation)) fail(`${predicate.field} relation ${JSON.stringify(relation)} is unknown`)
    })
  } else if ((predicate.relations?.length ?? 0) !== 0) {
    fail(`${predicate.field} traverses the task hierarchy and takes no relations`)
  }
  if (predicate.field === 'dependency-to' && depth > 1) {
    for (const value of values) {
      if (!graphTarget(value)) fail(`dependency-to may name external coordinate ${JSON.stringify(value)} only at depth 1`)
    }
  }
  return relations
}

function canonicalPredicate(input: ViewPredicateV1, repository: string): ViewPredicateV1 {
  const allowed = FIELD_OPERATORS[input.field]
  if (allowed === undefined) fail(`predicate field ${JSON.stringify(input.field)} is unknown`)
  if (!['all-terms', 'contains-all', 'contains-any', 'in', 'is-missing', 'range', 'traverse'].includes(input.operator)) {
    fail(`predicate operator ${JSON.stringify(input.operator)} is unknown`)
  }
  if (!allowed.includes(input.operator)) fail(`predicate field ${JSON.stringify(input.field)} does not admit operator ${JSON.stringify(input.operator)}`)

  const usesRange = input.operator === 'range'
  const usesTerms = input.operator === 'all-terms'
  const usesGraph = graphField(input.field)
  const usesValues = input.operator === 'traverse' || ((input.operator === 'in' || input.operator === 'contains-all' || input.operator === 'contains-any') && input.field !== 'priority')
  const usesNumbers = input.operator === 'in' && input.field === 'priority'

  if (!usesValues && (input.values?.length ?? 0) !== 0) fail(`${input.field} ${input.operator} must not carry values`)
  if (!usesNumbers && (input.numbers?.length ?? 0) !== 0) fail(`${input.field} ${input.operator} must not carry numbers`)
  if (!usesTerms && (input.terms?.length ?? 0) !== 0) fail(`${input.field} ${input.operator} must not carry terms`)
  if (!usesRange && (input.from !== undefined || input.to !== undefined)) fail(`${input.field} ${input.operator} must not carry a date range`)
  if (!usesGraph && ((input.relations?.length ?? 0) !== 0 || (input.depth ?? 0) !== 0)) fail(`${input.field} ${input.operator} must not carry graph traversal fields`)

  const values = usesValues ? canonicalValues(input.field, input.values, repository) : undefined
  const numbers = usesNumbers ? canonicalNumbers(input.numbers) : undefined
  const terms = usesTerms ? canonicalTerms(input.terms) : undefined
  const range = usesRange ? canonicalRange(input) : {}
  const relations = usesGraph ? canonicalGraph(input, values ?? []) : undefined
  return {
    field: input.field,
    operator: input.operator,
    values,
    numbers,
    terms,
    from: range.from,
    to: range.to,
    relations,
    depth: usesGraph ? input.depth : undefined,
  }
}

interface CanonicalNode {
  node: ViewExpressionV1
  digest: string
}

function canonicalExpression(input: ViewExpressionV1, repository: string, depth: number, count: { value: number }): CanonicalNode {
  if (depth > MAX_FILTER_DEPTH) fail(`filter exceeds depth ${MAX_FILTER_DEPTH}`)
  count.value += 1
  if (count.value > MAX_FILTER_NODES) fail(`filter exceeds ${MAX_FILTER_NODES} nodes`)
  if (!NODE_KINDS.has(input.kind)) fail(`filter node kind ${JSON.stringify(input.kind)} is unknown`)
  let node: ViewExpressionV1
  if (input.kind === 'and' || input.kind === 'or') {
    if (input.predicate !== undefined) fail(`a ${input.kind} node must not carry a predicate`)
    const children = input.children ?? []
    if (children.length < MIN_BRANCH_CHILDREN || children.length > MAX_BRANCH_CHILDREN) {
      fail(`a ${input.kind} node must have ${MIN_BRANCH_CHILDREN}..${MAX_BRANCH_CHILDREN} children`)
    }
    const ordered = children.map((child) => canonicalExpression(child, repository, depth + 1, count))
      .sort((left, right) => compareGoStrings(left.digest, right.digest))
    ordered.forEach((child, index) => {
      if (index > 0 && ordered[index - 1]?.digest === child.digest) fail(`a ${input.kind} node repeats an identical child`)
    })
    node = { kind: input.kind, children: ordered.map((child) => child.node) }
  } else if (input.kind === 'not') {
    if (input.predicate !== undefined) fail('a not node must not carry a predicate')
    if ((input.children?.length ?? 0) !== 1) fail('a not node must have exactly one child')
    node = { kind: 'not', children: [canonicalExpression(input.children?.[0] as ViewExpressionV1, repository, depth + 1, count).node] }
  } else {
    if ((input.children?.length ?? 0) !== 0) fail('a predicate node must not have children')
    if (input.predicate === undefined) fail('a predicate node must carry a predicate')
    node = { kind: 'predicate', predicate: canonicalPredicate(input.predicate, repository) }
  }
  const digest = sha256HexOfString(encodeGoJson(encodeExpression(node)))
  return { node, digest }
}

function canonicalFilter(input: ViewExpressionV1 | undefined, repository: string): ViewExpressionV1 | undefined {
  if (input === undefined) return undefined
  const node = canonicalExpression(input, repository, 1, { value: 0 }).node
  if (utf8Length(encodeGoJson(encodeExpression(node))) > MAX_FILTER_BYTES) fail(`filter exceeds ${MAX_FILTER_BYTES} bytes`)
  return node
}

function canonicalSort(input: readonly ViewSortV1[] | undefined): ViewSortV1[] | undefined {
  if (input === undefined || input.length === 0) return undefined
  if (input.length > MAX_SORT_KEYS) fail(`sort must carry at most ${MAX_SORT_KEYS} keys`)
  const seen = new Set<ViewSortField>()
  return input.map((key) => {
    if (!SORT_FIELDS.has(key.field)) fail(`sort field ${JSON.stringify(key.field)} is unknown`)
    if (key.direction !== 'asc' && key.direction !== 'desc') fail('sort direction must be asc or desc')
    if (key.nulls !== 'nulls-first' && key.nulls !== 'nulls-last') fail('sort nulls must be nulls-first or nulls-last')
    if (seen.has(key.field)) fail(`sort repeats field ${JSON.stringify(key.field)}`)
    seen.add(key.field)
    return { ...key }
  })
}

function canonicalDisplay(input: ViewDisplayV1 | undefined, group: ViewGroupV1 | undefined): ViewDisplayV1 {
  if (input === undefined) fail('display is required')
  if (input.layout !== 'list' && input.layout !== 'table' && input.layout !== 'board') fail('display.layout must be list, table, or board')
  if (input.density !== 'compact' && input.density !== 'comfortable') fail('display.density must be compact or comfortable')
  if (input.columns.length === 0 || input.columns.length > MAX_COLUMNS) fail(`display.columns must carry 1..${MAX_COLUMNS} columns`)
  const seen = new Set<string>()
  let titles = 0
  for (const column of input.columns) {
    if (!COLUMNS.has(column)) fail(`display column ${JSON.stringify(column)} is unknown`)
    if (seen.has(column)) fail(`display.columns repeats ${JSON.stringify(column)}`)
    seen.add(column)
    if (column === 'title') titles += 1
  }
  if (titles !== 1) fail('display.columns must contain title exactly once')
  if (input.layout === 'board' && group === undefined) fail('a board layout requires a group')
  return { ...input, columns: [...input.columns] }
}

function fullTextCensus(node: ViewExpressionV1 | undefined, negated: boolean): [number, number] {
  if (node === undefined) return [0, 0]
  if (node.kind === 'predicate') {
    return node.predicate?.field === 'full-text' ? (negated ? [0, 1] : [1, 0]) : [0, 0]
  }
  let positive = 0
  let negative = 0
  for (const child of node.children ?? []) {
    const [childPositive, childNegative] = fullTextCensus(child, node.kind === 'not' ? !negated : negated)
    positive += childPositive
    negative += childNegative
  }
  return [positive, negative]
}

function firstFullTextTerms(node: ViewExpressionV1 | undefined, negated: boolean): string[] | undefined {
  if (node === undefined) return undefined
  if (node.kind === 'predicate') return !negated && node.predicate?.field === 'full-text' ? node.predicate.terms : undefined
  for (const child of node.children ?? []) {
    const terms = firstFullTextTerms(child, node.kind === 'not' ? !negated : negated)
    if (terms !== undefined && terms.length !== 0) return terms
  }
  return undefined
}

export function savedViewRelevanceTerms(view: SavedViewV1): string[] | undefined {
  const [positive] = fullTextCensus(view.filter, false)
  if (positive !== 1) return undefined
  const terms = firstFullTextTerms(view.filter, false)
  return terms === undefined || terms.length === 0 ? undefined : [...terms]
}

export function canonicalSavedViewV1(input: SavedViewV1): SavedViewV1 {
  if (input.schema !== SCHEMA_SAVED_VIEW_V1) fail(`saved view schema must be ${SCHEMA_SAVED_VIEW_V1}`)
  if (!ACTIONS.has(input.action)) fail('action must be one of create, share, update, or delete')
  if (!SCOPES.has(input.scope)) fail('scope must be personal, team, or repository')
  const expectedToken = scopeToken(input.scope, input.repository, input.team)
  if (input.scope_token !== expectedToken) fail('scope_token does not match the view repository and team')
  if (!isTeamPolicyIdentifier(input.id)) fail('id must be a canonical lowercase identifier no longer than 64 bytes')
  if (input.visibility !== input.scope) fail(`visibility of a ${input.scope} view must be ${input.scope}`)
  try { validatePolicyCoordinate(input.policy, input.repository) } catch (error) { fail(`policy: ${(error as Error).message}`) }
  if (!isLowerHex(input.policy_event_id, 32)) fail('policy_event_id must be a lowercase event ID')
  if (!isLowerHex(input.owner, 32)) fail('owner must be a lowercase public key')
  let coordinate: ReturnType<typeof parseSavedViewCoordinate>
  try { coordinate = parseSavedViewCoordinate(input.view_coordinate) } catch (error) { fail(`view_coordinate: ${(error as Error).message}`) }
  if (coordinate.scope !== input.scope || coordinate.token !== input.scope_token || coordinate.id !== input.id) {
    fail('view_coordinate does not match the view scope and id')
  }
  if (coordinate.owner !== input.owner) fail('owner must be the view_coordinate author')
  lineage(input)
  if (input.name === '' || utf8Length(input.name) > MAX_NAME_BYTES || !canonicalText(input.name)) {
    fail(`name must be canonical non-empty UTF-8 no longer than ${MAX_NAME_BYTES} bytes`)
  }
  if (input.description !== undefined && input.description !== '' && (utf8Length(input.description) > MAX_DESCRIPTION_BYTES || input.description !== input.description.trim() || /[\0\r]/u.test(input.description))) {
    fail(`description must be canonical UTF-8 no longer than ${MAX_DESCRIPTION_BYTES} bytes`)
  }
  savedViewLocation(input.time_zone)

  let filter: ViewExpressionV1 | undefined
  let sort: ViewSortV1[] | undefined
  let group: ViewGroupV1 | undefined
  let display: ViewDisplayV1 | undefined
  if (input.action === 'delete') {
    if (input.filter !== undefined || (input.sort?.length ?? 0) !== 0 || input.group !== undefined || input.display !== undefined) {
      fail('a delete revision must not carry filter, sort, group, or display')
    }
    if (stringField(input.description) !== undefined) fail('a delete revision must not carry a description')
  } else {
    filter = canonicalFilter(input.filter, input.repository)
    sort = canonicalSort(input.sort)
    if (input.group !== undefined) {
      if (!GROUP_FIELDS.has(input.group.field)) fail('group.field is unknown')
      if (input.group.direction !== 'asc' && input.group.direction !== 'desc') fail('group.direction must be asc or desc')
      group = { ...input.group }
    }
    display = canonicalDisplay(input.display, group)
    const wantsRelevance = sort?.some((key) => key.field === 'relevance') ?? false
    const [positive, negative] = fullTextCensus(filter, false)
    if (negative > 0 && wantsRelevance) fail('relevance sort requires a full-text predicate that is not negated')
    if (wantsRelevance && positive !== 1) fail('relevance sort requires exactly one positive full-text predicate')
  }

  const payload: SavedViewV1 = {
    schema: input.schema,
    repository: input.repository,
    scope: input.scope,
    scope_token: input.scope_token,
    id: input.id,
    view_coordinate: input.view_coordinate,
    action: input.action,
    owner: input.owner,
    team: stringField(input.team),
    visibility: input.visibility,
    policy: input.policy,
    policy_event_id: input.policy_event_id,
    previous_event_id: stringField(input.previous_event_id),
    source_view: stringField(input.source_view),
    source_view_event_id: stringField(input.source_view_event_id),
    name: input.name,
    description: stringField(input.description),
    time_zone: input.time_zone,
    filter,
    sort,
    group,
    display,
  }
  if (utf8Length(encodeGoJson(encodeSavedView(payload))) > MAX_PAYLOAD_BYTES) fail(`saved view payload exceeds ${MAX_PAYLOAD_BYTES} bytes`)
  return payload
}

function sortedUnique(values: readonly string[] | undefined): string[] | undefined {
  if (values === undefined || values.length === 0) return undefined
  const out = sorted(values)
  out.forEach((value, index) => {
    if (value === '') fail('collection contains an empty value')
    if (index > 0 && out[index - 1] === value) fail(`collection repeats ${JSON.stringify(value)}`)
  })
  return out
}

function canonicalScopeFacts(name: string, facts: ScopeFacts): ScopeFacts {
  try {
    return { complete: facts.complete, reason: stringField(facts.reason), coordinates: sortedUnique(facts.coordinates) }
  } catch (error) {
    fail(`${name} facts: ${(error as Error).message}`)
  }
}

export function canonicalFactSnapshot(input: FactSnapshot): FactSnapshot {
  if (input.repository === '') fail('fact snapshot must name its repository')
  if (input.generation_id === '') fail('fact snapshot must name its generation')
  const tasks = [...input.tasks].sort((left, right) => compareGoStrings(left.task_id, right.task_id))
  tasks.forEach((task, index) => {
    if (task.task_id === '') fail('fact snapshot contains a task with no id')
    if (index > 0 && tasks[index - 1]?.task_id === task.task_id) fail(`fact snapshot repeats task ${JSON.stringify(task.task_id)}`)
    if (task.state.id !== '' && task.state.id !== task.task_id) fail(`task ${JSON.stringify(task.task_id)} carries state for task ${JSON.stringify(task.state.id)}`)
  })
  const edges = [...(input.graph.edges ?? [])].sort((left, right) => {
    return compareGoStrings(left.source_task_id, right.source_task_id)
      || compareGoStrings(left.relation, right.relation)
      || compareGoStrings(left.target, right.target)
  })
  edges.forEach((edge, index) => {
    if (edge.source_task_id === '' || edge.target === '') fail('graph facts contain an edge with no source or target')
    if (!GRAPH_RELATIONS.has(edge.relation)) fail(`graph facts contain unknown relation ${JSON.stringify(edge.relation)}`)
    const previous = edges[index - 1]
    if (previous !== undefined && previous.source_task_id === edge.source_task_id && previous.relation === edge.relation && previous.target === edge.target) {
      if (previous.target_is_task !== edge.target_is_task) fail(`graph facts classify target ${JSON.stringify(edge.target)} two ways`)
      fail(`graph facts repeat edge ${edge.source_task_id} -${edge.relation}-> ${edge.target}`)
    }
  })
  let openGaps: string[] | undefined
  try { openGaps = sortedUnique(input.open_gaps) } catch (error) { fail(`open gaps: ${(error as Error).message}`) }
  return {
    repository: input.repository,
    generation_id: input.generation_id,
    tasks,
    projects: canonicalScopeFacts('projects', input.projects),
    cycles: canonicalScopeFacts('cycles', input.cycles),
    teams: canonicalScopeFacts('teams', input.teams),
    graph: { complete: input.graph.complete, reason: stringField(input.graph.reason), edges: nonempty(edges) },
    open_gaps: openGaps,
  }
}

export function canonicalEvaluationInput(input: EvaluationInput): EvaluationInput {
  return {
    view: canonicalSavedViewV1(input.view),
    view_event_id: input.view_event_id,
    facts: canonicalFactSnapshot(input.facts),
    evaluated_at: input.evaluated_at,
  }
}

export function savedViewLocation(name: string): Intl.DateTimeFormat {
  if (name === '') fail('time_zone is required')
  if (name !== name.trim()) fail('time_zone must not carry surrounding whitespace')
  if (name === 'Local') fail("time_zone must name an IANA zone, not the reader's local zone")
  try {
    const formatter = new Intl.DateTimeFormat('en-US', {
      timeZone: name,
      year: 'numeric', month: '2-digit', day: '2-digit',
      hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
    })
    const resolved = formatter.resolvedOptions().timeZone
    // ECMA-402 canonicalizes tzdb links (for example Etc/UTC -> UTC), while
    // Go's time.LoadLocation preserves and accepts the link name. Reject only
    // case-folded spellings of the same identifier; accepting links is required
    // for parity with the embedded Go tzdata.
    if (resolved !== name && resolved.toLowerCase() === name.toLowerCase()) {
      fail(`time_zone ${JSON.stringify(name)} is not canonically named`)
    }
    return formatter
  } catch (error) {
    if (error instanceof Error && error.message.startsWith('time_zone ')) throw error
    return fail(`time_zone ${JSON.stringify(name)} is not a known IANA zone`)
  }
}

function zoneParts(formatter: Intl.DateTimeFormat, epochSeconds: number): [number, number, number, number, number, number] {
  const values = new Map(formatter.formatToParts(new Date(epochSeconds * 1000)).map((part) => [part.type, Number(part.value)]))
  return [values.get('year') ?? 0, values.get('month') ?? 0, values.get('day') ?? 0, values.get('hour') ?? 0, values.get('minute') ?? 0, values.get('second') ?? 0]
}

function addLocalDays(year: number, month: number, day: number, days: number): [number, number, number] {
  const normalized = new Date(Date.UTC(year, month - 1, day + days))
  return [normalized.getUTCFullYear(), normalized.getUTCMonth() + 1, normalized.getUTCDate()]
}

function localMidnight(formatter: Intl.DateTimeFormat, year: number, month: number, day: number): number {
  const guess = Date.UTC(year, month - 1, day) / 1000
  let candidate = guess
  for (let attempt = 0; attempt < 4; attempt += 1) {
    const [localYear, localMonth, localDay, hour, minute, second] = zoneParts(formatter, candidate)
    const represented = Date.UTC(localYear, localMonth - 1, localDay, hour, minute, second) / 1000
    const next = candidate + (guess - represented)
    if (next === candidate) break
    candidate = next
  }
  return candidate
}

export function resolveViewDateBound(bound: ViewDateBoundV1, evaluatedAt: number, timeZone: string): number {
  if (bound.at !== undefined && bound.relative_days !== undefined) fail('a date bound sets exactly one of at or relative_days')
  if (bound.at !== undefined) return bound.at
  if (bound.relative_days === undefined) fail('a date bound sets exactly one of at or relative_days')
  const formatter = savedViewLocation(timeZone)
  const [year, month, day] = zoneParts(formatter, evaluatedAt)
  const [targetYear, targetMonth, targetDay] = addLocalDays(year, month, day, bound.relative_days)
  return localMidnight(formatter, targetYear, targetMonth, targetDay)
}

function encodeBound(bound: ViewDateBoundV1): JsonObject {
  return { at: bound.at, relative_days: bound.relative_days }
}

function encodePredicate(predicate: ViewPredicateV1): JsonObject {
  return {
    field: predicate.field,
    operator: predicate.operator,
    values: nonempty(predicate.values),
    numbers: nonempty(predicate.numbers),
    terms: nonempty(predicate.terms),
    from: predicate.from === undefined ? undefined : encodeBound(predicate.from),
    to: predicate.to === undefined ? undefined : encodeBound(predicate.to),
    relations: nonempty(predicate.relations),
    depth: predicate.depth === undefined || predicate.depth === 0 ? undefined : predicate.depth,
  }
}

export function encodeExpression(node: ViewExpressionV1): JsonObject {
  return {
    kind: node.kind,
    children: node.children === undefined || node.children.length === 0 ? undefined : node.children.map(encodeExpression),
    predicate: node.predicate === undefined ? undefined : encodePredicate(node.predicate),
  }
}

function encodeSort(key: ViewSortV1): JsonObject {
  return { field: key.field, direction: key.direction, nulls: key.nulls }
}

function encodeGroup(group: ViewGroupV1): JsonObject {
  return { field: group.field, direction: group.direction }
}

function encodeDisplay(display: ViewDisplayV1): JsonObject {
  return {
    layout: display.layout,
    columns: [...display.columns],
    density: display.density,
    show_subtasks: trueField(display.show_subtasks),
    show_empty_groups: trueField(display.show_empty_groups),
  }
}

export function encodeSavedView(view: SavedViewV1): JsonObject {
  return {
    schema: view.schema,
    repository: view.repository,
    scope: view.scope,
    scope_token: view.scope_token,
    id: view.id,
    view_coordinate: view.view_coordinate,
    action: view.action,
    owner: view.owner,
    team: stringField(view.team),
    visibility: view.visibility,
    policy: view.policy,
    policy_event_id: view.policy_event_id,
    previous_event_id: stringField(view.previous_event_id),
    source_view: stringField(view.source_view),
    source_view_event_id: stringField(view.source_view_event_id),
    name: view.name,
    description: stringField(view.description),
    time_zone: view.time_zone,
    filter: view.filter === undefined ? undefined : encodeExpression(view.filter),
    sort: view.sort === undefined || view.sort.length === 0 ? undefined : view.sort.map(encodeSort),
    group: view.group === undefined ? undefined : encodeGroup(view.group),
    display: view.display === undefined ? undefined : encodeDisplay(view.display),
  }
}

function encodeSearchField(field: SearchField): JsonObject {
  return { name: field.name, text: stringField(field.text), tokens: [...field.tokens] }
}

function encodeSearchDocument(document: SearchDocument): JsonObject {
  return {
    fields: document.fields.map(encodeSearchField),
    unique_terms: [...document.unique_terms],
    hashed_terms: [...document.hashed_terms],
    hashed_stream: document.hashed_stream,
  }
}

function encodeTaskFact(task: TaskFact): JsonObject {
  return {
    task_id: task.task_id,
    state: encodeTaskState(task.state),
    document: encodeSearchDocument(task.document),
    text_complete: task.text_complete,
    complete: task.complete,
    incomplete_reason: stringField(task.incomplete_reason),
    projection_revision: stringField(task.projection_revision),
    frontier_digest: stringField(task.frontier_digest),
  }
}

function encodeScopeFacts(facts: ScopeFacts): JsonObject {
  return { complete: facts.complete, reason: stringField(facts.reason), coordinates: nonempty(facts.coordinates) }
}

function encodeEdge(edge: GraphEdgeFact): JsonObject {
  return {
    source_task_id: edge.source_task_id,
    relation: edge.relation,
    target: edge.target,
    target_is_task: edge.target_is_task,
  }
}

export function encodeFactSnapshot(facts: FactSnapshot): JsonObject {
  return {
    repository: facts.repository,
    generation_id: facts.generation_id,
    // CanonicalFactSnapshot deliberately normalizes an empty Go slice to nil;
    // this field has no omitempty tag, so its digest spelling is null, not [].
    tasks: facts.tasks.length === 0 ? null : facts.tasks.map(encodeTaskFact),
    projects: encodeScopeFacts(facts.projects),
    cycles: encodeScopeFacts(facts.cycles),
    teams: encodeScopeFacts(facts.teams),
    graph: {
      complete: facts.graph.complete,
      reason: stringField(facts.graph.reason),
      edges: facts.graph.edges === undefined || facts.graph.edges.length === 0 ? undefined : facts.graph.edges.map(encodeEdge),
    },
    open_gaps: nonempty(facts.open_gaps),
  }
}

export function encodeEvaluationInput(input: EvaluationInput): JsonObject {
  return {
    view: encodeSavedView(input.view),
    view_event_id: input.view_event_id,
    facts: encodeFactSnapshot(input.facts),
    evaluated_at: input.evaluated_at,
  }
}

export function savedViewPayloadDigest(view: SavedViewV1): string {
  return sha256HexOfString(encodeGoJson(encodeSavedView(canonicalSavedViewV1(view))))
}

export function evaluationInputDigest(input: EvaluationInput): string {
  return sha256HexOfString(encodeGoJson(encodeEvaluationInput(canonicalEvaluationInput(input))))
}

export function digestJson(value: JsonValue): string {
  return sha256HexOfString(encodeGoJson(value))
}
