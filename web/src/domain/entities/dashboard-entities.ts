/**
 * The certified browser validator for manifest.dashboard.v1 — the same
 * refusals, in the coordinator's exact words, and Go-identical canonical
 * bytes, proven against internal/protocol/testdata/web/v1/dashboard-entities.json.
 *
 * A dashboard stores QUESTIONS, never answers: validation admits only the
 * closed chart and question vocabularies, and an unknown value is refused
 * here exactly as the coordinator refuses it on the wire.
 */
import { encodeGoJson } from '../wire/canonical-json'
import type { JsonObject, JsonValue } from '../wire/types'
import {
  KIND_COLLABORATION_ENTITY,
  KIND_REPOSITORY,
  coordinateKind,
  coordinateParts,
  isLowerHex,
  isTeamPolicyIdentifier,
  parseCycleCoordinate,
  parseDValue,
  parseProjectCoordinate,
  teamAnchorRepository,
  utf8Length,
} from '../protocol/coordinates'

export const SCHEMA_DASHBOARD_V1 = 'manifest.dashboard.v1'
export const MAX_DASHBOARD_WIDGETS = 24

const DASHBOARD_ACTIONS = new Set(['create', 'update', 'delete'])
const DASHBOARD_SCOPES = new Set(['personal', 'team', 'repository'])
const DASHBOARD_CHARTS = new Set(['number', 'line', 'bar', 'table'])
const SERIES_MEASURES = ['cycle_time', 'lead_time', 'points', 'scope_change', 'throughput', 'wip']
const SERIES_DIMENSIONS = ['assignee', 'customer_tier', 'cycle', 'project', 'state_category', 'team']
const SERIES_BUCKETS = ['day', 'week', 'window']

/** The frozen question/chart matrix, in Go's declared chart order. */
const CHART_MATRIX: Readonly<Record<string, readonly string[]>> = {
  series: ['number', 'line', 'bar', 'table'],
  'velocity-chain': ['line', 'bar', 'table'],
  'burnup-cycle': ['line', 'table'],
  'project-trend': ['number', 'line', 'table'],
  'initiative-trend': ['number', 'line', 'table'],
  'saved-view': ['number', 'table'],
}

export interface DashboardWindow {
  from: number
  to: number
}

export interface DashboardQuestion {
  kind: string
  measure?: string
  dimension?: string
  bucket?: string
  window?: DashboardWindow
  cycle?: string
  project?: string
  view?: string
  mode?: string
}

export interface DashboardWidget {
  id: string
  title: string
  chart: string
  question: DashboardQuestion
}

export interface DashboardV1 {
  schema: string
  repository: string
  scope: string
  scope_token: string
  id: string
  dashboard_coordinate: string
  action: string
  owner: string
  team?: string
  visibility: string
  policy: string
  policy_event_id: string
  previous_event_id?: string
  name: string
  description?: string
  widgets?: DashboardWidget[]
}

export interface ValidatedDashboard {
  readonly value: DashboardV1
  readonly canonical: string
}

function fail(message: string): never { throw new Error(message) }
function object(value: JsonValue | undefined, message: string): JsonObject {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) fail(message)
  return value as JsonObject
}
function str(value: JsonValue | undefined): string { return typeof value === 'string' ? value : '' }
function num(value: JsonValue | undefined): number | undefined {
  return typeof value === 'number' ? value : undefined
}

function displayName(value: string, max: number): boolean {
  return value.length > 0 && utf8Length(value) <= max && value === value.trim() && !/[\0\r\n\t]/u.test(value)
}

function checkPolicy(policy: string, repository: string): void {
  let parts: ReturnType<typeof coordinateParts>
  try {
    parts = coordinateParts(policy)
  } catch {
    fail(`policy: policy coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  }
  if (parts.kind !== KIND_COLLABORATION_ENTITY) fail(`policy: policy coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  try {
    const d = parseDValue(parts.d)
    if (d.namespace !== 'policy' || d.scope !== repository || d.id !== 'current') throw new Error()
  } catch {
    fail('policy: policy coordinate must identify policy:<repository>:current')
  }
}

function dashboardScopeToken(scope: string, repository: string, team: string | undefined): string {
  if (coordinateKind(repository) !== KIND_REPOSITORY) fail('dashboard repository: repository coordinate must use kind 30617')
  if (scope === 'personal' || scope === 'repository') {
    if ((team ?? '').trim() !== '') fail(`a ${scope} dashboard must not name a team`)
    return repository
  }
  if (team === undefined || team === '' || team !== team.trim()) fail('a team dashboard must name a canonical team coordinate')
  const anchor = teamAnchorRepository(team)
  if (anchor !== repository) fail(`dashboard team is not anchored in repository ${repository}`)
  return team
}

function parseDashboardCoordinate(coordinate: string): { owner: string; scope: string; token: string; id: string } {
  let parts: ReturnType<typeof coordinateParts>
  try {
    parts = coordinateParts(coordinate)
  } catch (error) {
    fail((error as Error).message.replace(/^coordinate:\s*/u, ''))
  }
  if (parts.kind !== KIND_COLLABORATION_ENTITY) fail(`dashboard coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  const d = parseDValue(parts.d)
  if (d.namespace !== 'dashboard') fail('dashboard coordinate must use the "dashboard" namespace')
  const dot = d.id.indexOf('.')
  if (dot === -1) fail('dashboard coordinate id: dashboard entity id must be <scope>.<id>')
  const scope = d.id.slice(0, dot)
  const id = d.id.slice(dot + 1)
  if (!DASHBOARD_SCOPES.has(scope)) fail('dashboard coordinate id: dashboard scope must be personal, team, or repository')
  if (!isTeamPolicyIdentifier(id)) fail('dashboard coordinate id: dashboard id must be a canonical lowercase identifier no longer than 64 bytes')
  if (!isLowerHex(parts.author, 32)) fail('dashboard coordinate owner must be a lowercase public key')
  return { owner: parts.author, scope, token: d.scope, id }
}

function goList(values: readonly string[]): string {
  return `[${values.join(' ')}]`
}

function validateQuestion(widget: DashboardWidget, repository: string): void {
  const question = widget.question
  const charts = CHART_MATRIX[question.kind]
  if (charts === undefined) {
    fail(`widget ${JSON.stringify(widget.id)} question kind ${JSON.stringify(question.kind)} is not one of series, velocity-chain, burnup-cycle, project-trend, initiative-trend, or saved-view; the vocabulary is closed and an extension is a new schema name`)
  }
  if (!charts.includes(widget.chart)) {
    const admitted = [...charts].sort()
    fail(`widget ${JSON.stringify(widget.id)} chart ${JSON.stringify(widget.chart)} cannot carry a ${question.kind} question; it admits ${goList(admitted)}`)
  }
  const forbid = (name: string, value: string | undefined): void => {
    if (value !== undefined && value !== '') fail(`widget ${JSON.stringify(widget.id)} ${question.kind} question forbids ${name}`)
  }
  const range = question.window
  if (range !== undefined) {
    if (question.kind === 'velocity-chain' || question.kind === 'burnup-cycle' || question.kind === 'saved-view') {
      fail(`widget ${JSON.stringify(widget.id)} ${question.kind} question forbids a window; its subject carries its own signed boundaries`)
    }
    if (range.from <= 0 || range.to <= range.from) {
      fail(`widget ${JSON.stringify(widget.id)} window must be positive signed instants with to after from`)
    }
  }
  if (question.bucket !== undefined && question.bucket !== '') {
    if (question.kind === 'velocity-chain' || question.kind === 'saved-view') {
      fail(`widget ${JSON.stringify(widget.id)} ${question.kind} question forbids a bucket`)
    }
    if (!SERIES_BUCKETS.includes(question.bucket)) {
      fail(`widget ${JSON.stringify(widget.id)} bucket ${JSON.stringify(question.bucket)} is not one of ${goList(SERIES_BUCKETS)}; the vocabulary is closed`)
    }
  }
  switch (question.kind) {
    case 'series': {
      if (!SERIES_MEASURES.includes(question.measure ?? '')) {
        fail(`widget ${JSON.stringify(widget.id)} measure ${JSON.stringify(question.measure ?? '')} is not one of ${goList(SERIES_MEASURES)}; the vocabulary is closed and an extension is a new schema name`)
      }
      if (!SERIES_DIMENSIONS.includes(question.dimension ?? '')) {
        fail(`widget ${JSON.stringify(widget.id)} dimension ${JSON.stringify(question.dimension ?? '')} is not one of ${goList(SERIES_DIMENSIONS)}; the vocabulary is closed and an extension is a new schema name`)
      }
      forbid('cycle', question.cycle)
      forbid('project', question.project)
      forbid('view', question.view)
      forbid('mode', question.mode)
      return
    }
    case 'velocity-chain':
    case 'burnup-cycle': {
      let parsed: ReturnType<typeof parseCycleCoordinate>
      try {
        parsed = parseCycleCoordinate(question.cycle ?? '')
      } catch (error) {
        fail(`widget ${JSON.stringify(widget.id)} ${question.kind} question requires a cycle coordinate: ${(error as Error).message}`)
      }
      if (parsed.repository !== repository) fail(`widget ${JSON.stringify(widget.id)} cycle is not anchored in repository ${repository}`)
      forbid('measure', question.measure)
      forbid('dimension', question.dimension)
      forbid('project', question.project)
      forbid('view', question.view)
      forbid('mode', question.mode)
      return
    }
    case 'project-trend':
    case 'initiative-trend': {
      let parsed: ReturnType<typeof parseProjectCoordinate>
      try {
        parsed = parseProjectCoordinate(question.project ?? '')
      } catch (error) {
        fail(`widget ${JSON.stringify(widget.id)} ${question.kind} question requires a project-family coordinate: ${(error as Error).message}`)
      }
      if (parsed.repository !== repository) fail(`widget ${JSON.stringify(widget.id)} project is not anchored in repository ${repository}`)
      forbid('measure', question.measure)
      forbid('dimension', question.dimension)
      forbid('cycle', question.cycle)
      forbid('view', question.view)
      forbid('mode', question.mode)
      return
    }
    case 'saved-view': {
      let parts: ReturnType<typeof coordinateParts>
      try {
        parts = coordinateParts(question.view ?? '')
        const d = parseDValue(parts.d)
        if (parts.kind !== KIND_COLLABORATION_ENTITY || d.namespace !== 'view') throw new Error('not a saved view coordinate')
        const viewRepository = d.id.startsWith('team.') ? teamAnchorRepository(d.scope) : d.scope
        if (viewRepository !== repository) fail(`widget ${JSON.stringify(widget.id)} saved view is not anchored in repository ${repository}`)
      } catch (error) {
        if ((error as Error).message.includes('is not anchored')) throw error
        fail(`widget ${JSON.stringify(widget.id)} saved-view question requires a saved-view coordinate: ${(error as Error).message}`)
      }
      if (question.mode !== 'count' && question.mode !== 'list') {
        fail(`widget ${JSON.stringify(widget.id)} saved-view mode ${JSON.stringify(question.mode ?? '')} is not count or list; the vocabulary is closed`)
      }
      if (question.mode === 'count' && widget.chart !== 'number') {
        fail(`widget ${JSON.stringify(widget.id)} saved-view count renders as a number`)
      }
      if (question.mode === 'list' && widget.chart !== 'table') {
        fail(`widget ${JSON.stringify(widget.id)} saved-view list renders as a table`)
      }
      forbid('measure', question.measure)
      forbid('dimension', question.dimension)
      forbid('cycle', question.cycle)
      forbid('project', question.project)
      return
    }
    default:
      return
  }
}

function decodeQuestion(raw: JsonObject): DashboardQuestion {
  const question: DashboardQuestion = { kind: str(raw['kind']) }
  const measure = str(raw['measure'])
  if (measure !== '') question.measure = measure
  const dimension = str(raw['dimension'])
  if (dimension !== '') question.dimension = dimension
  const bucket = str(raw['bucket'])
  if (bucket !== '') question.bucket = bucket
  if (raw['window'] !== undefined) {
    const bounds = object(raw['window'], 'widget window must be an object')
    question.window = { from: num(bounds['from']) ?? 0, to: num(bounds['to']) ?? 0 }
  }
  const cycle = str(raw['cycle'])
  if (cycle !== '') question.cycle = cycle
  const project = str(raw['project'])
  if (project !== '') question.project = project
  const view = str(raw['view'])
  if (view !== '') question.view = view
  const mode = str(raw['mode'])
  if (mode !== '') question.mode = mode
  return question
}

function questionJson(question: DashboardQuestion): JsonValue {
  const out: Record<string, JsonValue> = { kind: question.kind }
  if (question.measure !== undefined) out.measure = question.measure
  if (question.dimension !== undefined) out.dimension = question.dimension
  if (question.bucket !== undefined) out.bucket = question.bucket
  const bounds = question.window
  if (bounds !== undefined) out.window = { from: bounds.from, to: bounds.to }
  if (question.cycle !== undefined) out.cycle = question.cycle
  if (question.project !== undefined) out.project = question.project
  if (question.view !== undefined) out.view = question.view
  if (question.mode !== undefined) out.mode = question.mode
  return out
}

/** Marshals a dashboard in Go struct field order with Go omitempty semantics. */
export function encodeDashboard(payload: DashboardV1): string {
  const out: Record<string, JsonValue> = {
    schema: payload.schema, repository: payload.repository,
    scope: payload.scope, scope_token: payload.scope_token, id: payload.id,
    dashboard_coordinate: payload.dashboard_coordinate, action: payload.action, owner: payload.owner,
  }
  if (payload.team !== undefined && payload.team !== '') out.team = payload.team
  out.visibility = payload.visibility
  out.policy = payload.policy
  out.policy_event_id = payload.policy_event_id
  if (payload.previous_event_id !== undefined && payload.previous_event_id !== '') out.previous_event_id = payload.previous_event_id
  out.name = payload.name
  if (payload.description !== undefined && payload.description !== '') out.description = payload.description
  if (payload.widgets !== undefined && payload.widgets.length > 0) {
    out.widgets = payload.widgets.map((widget) => ({
      id: widget.id, title: widget.title, chart: widget.chart, question: questionJson(widget.question),
    }))
  }
  return encodeGoJson(out)
}

/**
 * Validates one dashboard entity's data against the frozen contract and
 * returns Go-identical canonical bytes.
 */
export function validateDashboardData(data: string, scope: string, entityId: string): ValidatedDashboard {
  const raw = object(JSON.parse(data) as JsonValue, 'decode dashboard: not an object')
  if (str(raw['schema']) !== SCHEMA_DASHBOARD_V1) fail(`dashboard schema must be ${SCHEMA_DASHBOARD_V1}`)
  const action = str(raw['action'])
  if (!DASHBOARD_ACTIONS.has(action)) fail('action must be one of create, update, or delete')
  const dashboardScope = str(raw['scope'])
  if (!DASHBOARD_SCOPES.has(dashboardScope)) fail('scope must be personal, team, or repository')
  const repository = str(raw['repository'])
  const team = str(raw['team'])
  const token = dashboardScopeToken(dashboardScope, repository, team === '' ? undefined : team)
  if (str(raw['scope_token']) !== token) fail('scope_token does not match the dashboard repository and team')
  const id = str(raw['id'])
  if (!isTeamPolicyIdentifier(id)) fail('id must be a canonical lowercase identifier no longer than 64 bytes')
  const visibility = str(raw['visibility'])
  if (visibility !== dashboardScope) fail(`visibility of a ${dashboardScope} dashboard must be ${dashboardScope}`)
  const policy = str(raw['policy'])
  checkPolicy(policy, repository)
  const policyEventId = str(raw['policy_event_id'])
  if (!isLowerHex(policyEventId, 32)) fail('policy_event_id must be a lowercase event ID')
  const owner = str(raw['owner'])
  if (!isLowerHex(owner, 32)) fail('owner must be a lowercase public key')

  const coordinate = str(raw['dashboard_coordinate'])
  let parsed: ReturnType<typeof parseDashboardCoordinate>
  try {
    parsed = parseDashboardCoordinate(coordinate)
  } catch (error) {
    fail(`dashboard_coordinate: ${(error as Error).message}`)
  }
  if (parsed.scope !== dashboardScope || parsed.token !== token || parsed.id !== id) {
    fail('dashboard_coordinate does not match the dashboard scope and id')
  }
  if (parsed.owner !== owner) fail('owner must be the dashboard_coordinate author')

  const previous = str(raw['previous_event_id'])
  if (action === 'create' && previous !== '') fail('a create revision opens a lineage and names no predecessor')
  if (action !== 'create') {
    if (previous === '') fail(`a ${action} revision must name the revision it replaces`)
    if (!isLowerHex(previous, 32)) fail('previous_event_id must be a lowercase event ID')
  }
  const name = str(raw['name'])
  if (!displayName(name, 128)) fail('name must be canonical non-empty UTF-8 no longer than 128 bytes')
  const description = str(raw['description'])
  if (description !== '' && !displayName(description, 4096)) fail('description must be canonical UTF-8 no longer than 4096 bytes')

  const widgetsRaw = raw['widgets']
  const widgets: DashboardWidget[] = []
  if (Array.isArray(widgetsRaw)) {
    for (const entry of widgetsRaw) {
      const widget = object(entry, 'widget must be an object')
      widgets.push({
        id: str(widget['id']), title: str(widget['title']), chart: str(widget['chart']),
        question: decodeQuestion(object(widget['question'] ?? {}, 'widget question must be an object')),
      })
    }
  }
  const deleted = action === 'delete'
  if (deleted) {
    if (widgets.length !== 0) fail('a delete revision must not carry widgets')
    if (description !== '') fail('a delete revision must not carry a description')
  } else {
    if (widgets.length === 0) fail('a dashboard carries at least one widget')
    if (widgets.length > MAX_DASHBOARD_WIDGETS) fail(`a dashboard carries at most ${MAX_DASHBOARD_WIDGETS} widgets`)
    const seen = new Set<string>()
    for (const widget of widgets) {
      if (!isTeamPolicyIdentifier(widget.id)) fail(`widget id ${JSON.stringify(widget.id)} must be a canonical lowercase identifier`)
      if (seen.has(widget.id)) fail(`widget id ${JSON.stringify(widget.id)} is repeated; widget ids are unique within a dashboard`)
      seen.add(widget.id)
      if (!displayName(widget.title, 128)) fail(`widget ${JSON.stringify(widget.id)} title must be canonical non-empty UTF-8 no longer than 128 bytes`)
      if (!DASHBOARD_CHARTS.has(widget.chart)) {
        fail(`widget ${JSON.stringify(widget.id)} chart ${JSON.stringify(widget.chart)} is not one of number, line, bar, or table; the vocabulary is closed and an extension is a new schema name`)
      }
      validateQuestion(widget, repository)
    }
  }

  const value: DashboardV1 = {
    schema: SCHEMA_DASHBOARD_V1, repository,
    scope: dashboardScope, scope_token: token, id,
    dashboard_coordinate: coordinate, action, owner,
    ...(team !== '' ? { team } : {}),
    visibility, policy, policy_event_id: policyEventId,
    ...(previous !== '' ? { previous_event_id: previous } : {}),
    name,
    ...(description !== '' ? { description } : {}),
    ...(widgets.length > 0 ? { widgets } : {}),
  }
  // The entity's generic identity must agree with the typed payload.
  if (scope !== token || entityId !== `${dashboardScope}.${id}`) {
    fail('dashboard entity identity does not match data')
  }
  return { value, canonical: encodeDashboard(value) }
}
