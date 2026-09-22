import type { TaskSummary } from '../../worker/messages'
import { assertRepositoryCoordinate, coordinateParts, KIND_OPERATION, parseProjectCoordinate } from '../protocol/coordinates'
import { buildAdminSnapshot } from './admin'
import type { FreshnessEvidence } from './evidence'
import type { EntityProjection, StoredEvent } from './schema'

interface VisibilityRule {
  readonly allTasks: boolean
  readonly allProjects: boolean
  readonly taskIds: ReadonlySet<string>
  readonly projectIds: ReadonlySet<string>
  readonly methods: ReadonlySet<string>
}

export interface GuestVisibility {
  readonly kind: 'denied' | 'restricted'
  readonly rules: readonly VisibilityRule[]
}

const BROAD_READ_ROLES = new Set(['admin', 'operator', 'maintainer', 'dispatcher', 'worker', 'reviewer', 'read-only', 'organization-admin', 'team-lead', 'team-member'])
const COMPLETE_EVIDENCE: FreshnessEvidence = {
  coverage: 'complete', reasons: [], relays: [], relaysAnswering: [], filterDigests: [],
  lastSuccessAt: null, highWaterCreatedAt: null,
}
const denied = (): GuestVisibility => ({ kind: 'denied', rules: [] })
const methodAdmitted = (rule: VisibilityRule, method: string): boolean => rule.methods.size === 0 || rule.methods.has(method)
const strings = (value: unknown): string[] | null => Array.isArray(value) && value.every((item) => typeof item === 'string') ? [...value].sort() : null
const same = (left: readonly string[], right: unknown): boolean => {
  const values = strings(right)
  return values !== null && JSON.stringify([...left].sort()) === JSON.stringify(values)
}
const hex64 = (value: unknown): value is string => typeof value === 'string' && /^[0-9a-f]{64}$/.test(value)
const tagsEqual = (event: StoredEvent, name: string, expected: readonly string[]): boolean => {
  const actual = event.tags.filter((tag) => tag[0] === name && tag.length === 2).map((tag) => tag[1]!).sort()
  return JSON.stringify(actual) === JSON.stringify([...expected].sort())
}
const exactFields = (value: Record<string, unknown>, allowed: readonly string[]): boolean => Object.keys(value).every((key) => allowed.includes(key))
const boundedStrings = (value: unknown, max: number, required = false): string[] | null => {
  const values = strings(value)
  return values !== null && (!required || values.length > 0) && values.length <= max && values.every((item) => item.length > 0) && new Set(values).size === values.length ? values : null
}
const methodName = (value: string): boolean => /^[a-z][a-z0-9]*(?:-[a-z0-9]+)*\/[a-z][a-z0-9]*(?:-[a-z0-9]+)*$/.test(value) && value.split('/').every((part) => part.length <= 64)
const taskID = (value: string): boolean => new TextEncoder().encode(value).length <= 256 && value.trim() === value && !/[\0\r\n]/.test(value)
const grantRoles = new Set(['admin', 'operator', 'maintainer', 'dispatcher', 'worker', 'reviewer', 'read-only', 'organization-owner', 'organization-admin', 'team-lead', 'team-member', 'team-guest', 'triager', 'integration-bot', 'notification-worker'])

function validSecurityValue(op: unknown, value: Record<string, unknown>, team: string): boolean {
  if (op === 'security/revoke') return exactFields(value, ['schema', 'team', 'grant_id', 'reason']) && value['schema'] === 'manifest.security-revoke.v1' && value['team'] === team && hex64(value['grant_id']) && (value['reason'] === undefined || (typeof value['reason'] === 'string' && new TextEncoder().encode(value['reason']).length <= 512))
  if (op !== 'security/grant' || !exactFields(value, ['schema', 'team', 'principal', 'roles', 'repository_scopes', 'project_scopes', 'task_scopes', 'method_scopes', 'worker_identity', 'reviewer_identity', 'delegated_key', 'expires_at', 'parent_grant_id', 'delegate_event_id'])) return false
  const schema = value['schema']; const roles = boundedStrings(value['roles'], 16, true); const repositories = boundedStrings(value['repository_scopes'], 64, true)
  const projects = value['project_scopes'] === undefined ? [] : boundedStrings(value['project_scopes'], 128)
  const tasks = value['task_scopes'] === undefined ? [] : boundedStrings(value['task_scopes'], 512)
  const methods = value['method_scopes'] === undefined ? [] : boundedStrings(value['method_scopes'], 256)
  return (schema === 'manifest.security-grant.v1' || schema === 'manifest.security-grant.v2') && !(schema === 'manifest.security-grant.v1' && Object.prototype.hasOwnProperty.call(value, 'task_scopes')) &&
    value['team'] === team && hex64(value['principal']) && roles !== null && roles.every((role) => grantRoles.has(role)) && repositories !== null &&
    repositories.every((scope) => { try { assertRepositoryCoordinate(scope); return true } catch { return false } }) &&
    projects !== null && projects.every((scope) => { try { return parseProjectCoordinate(scope).type === 'project' } catch { return false } }) &&
    tasks !== null && tasks.every(taskID) && methods !== null && methods.every(methodName) &&
    value['parent_grant_id'] === undefined && value['delegate_event_id'] === undefined && value['worker_identity'] === undefined && value['reviewer_identity'] === undefined && value['delegated_key'] === undefined &&
    (value['expires_at'] === undefined || (Number.isSafeInteger(value['expires_at']) && Number(value['expires_at']) > 0))
}

function directGrantAgrees(
  grant: ReturnType<typeof buildAdminSnapshot>['grants']['rows'][number] & { authority: string; repository: string },
  events: readonly StoredEvent[], entities: readonly EntityProjection[],
): boolean {
  const snapshotRow = entities.find((row) => row.coordinate === grant.coordinate)
  if (snapshotRow === undefined) return false
  let snapshot: Record<string, unknown>
  try { snapshot = JSON.parse(snapshotRow.data) as Record<string, unknown> } catch { return false }
  if (snapshot['parent_grant_id'] !== undefined || snapshot['delegated_key'] !== undefined || snapshot['worker_identity'] !== undefined || snapshot['reviewer_identity'] !== undefined) return false
  const operations = events.flatMap((event) => {
    if (event.kind !== KIND_OPERATION || event.pubkey.toLowerCase() !== grant.authority) return []
    try {
      const body = JSON.parse(event.content) as Record<string, unknown>
      const value = body['value'] as Record<string, unknown> | undefined
      const parents = body['parents'] === undefined ? [] : strings(body['parents'])
      const op = body['op']
      if (body['schema'] !== 'manifest.operation.v1' || body['domain'] !== 'security' || body['repository'] !== grant.repository || body['policy'] !== grant.policy || body['policy_event_id'] !== grant.policyEventId ||
          !Array.isArray(body['targets']) || body['targets'].length !== 1 || body['targets'][0] !== grant.team || typeof value !== 'object' || value === null ||
          !exactFields(body, ['schema', 'domain', 'op', 'repository', 'targets', 'policy', 'policy_event_id', 'parents', 'value']) || !validSecurityValue(op, value, grant.team) ||
          parents === null || parents.length > 256 || parents.some((parent) => !hex64(parent)) || new Set(parents).size !== parents.length ||
          !tagsEqual(event, 's', ['manifest.operation.v1']) || !tagsEqual(event, 't', ['manifest:security']) || !tagsEqual(event, 'o', [String(op)]) || !tagsEqual(event, 'a', [grant.repository, grant.policy, grant.team])) return []
      return [{ event, body, value }]
    } catch { return [] }
  })
  const operationIDs = new Set(operations.map(({ event }) => event.id))
  if (operations.length === 0 || operations.some(({ body }) => (strings(body['parents']) ?? []).some((parent) => !operationIDs.has(parent)))) return false
  const visiting = new Set<string>(); const visited = new Set<string>()
  const acyclic = (id: string): boolean => {
    if (visiting.has(id)) return false
    if (visited.has(id)) return true
    visiting.add(id)
    const operation = operations.find(({ event }) => event.id === id)
    if (operation === undefined || !(strings(operation.body['parents']) ?? []).every(acyclic)) return false
    visiting.delete(id); visited.add(id); return true
  }
  if (![...operationIDs].every(acyclic)) return false
  const creating = operations.find(({ event, body, value }) => event.id === grant.grantId && body['op'] === 'security/grant' && value['team'] === grant.team && value['principal'] === grant.principal)
  const expectedGrantSchema = (grant.taskScopes?.length ?? 0) === 0 ? 'manifest.security-grant.v1' : 'manifest.security-grant.v2'
  if (creating === undefined || creating.value['schema'] !== expectedGrantSchema || creating.value['parent_grant_id'] !== undefined || creating.value['delegate_event_id'] !== undefined ||
      !same(grant.roles, creating.value['roles']) || !same(grant.repositoryScopes, creating.value['repository_scopes']) ||
      !same(grant.projectScopes ?? [], creating.value['project_scopes'] ?? []) || !same(grant.taskScopes ?? [], creating.value['task_scopes'] ?? []) ||
      !same(grant.methodScopes, creating.value['method_scopes'] ?? []) || (creating.value['expires_at'] ?? null) !== grant.expiresAt) return false
  if (operations.some(({ body, value }) => body['op'] === 'security/revoke' && value['grant_id'] === grant.grantId)) return false
  const referenced = new Set(operations.flatMap(({ body }) => strings(body['parents']) ?? []))
  const heads = operations.map(({ event }) => event.id).filter((id) => !referenced.has(id)).sort()
  if (JSON.stringify(heads) !== JSON.stringify([...grant.frontier].sort())) return false

  const teamRow = entities.find((row) => row.type === 'team' && row.coordinate === grant.team)
  if (teamRow === undefined) return false
  try {
    const team = JSON.parse(teamRow.data) as Record<string, unknown>
    // The browser does not duplicate the canonical private-team epoch reducer.
    // Private projections therefore fail closed here; the admin panel may still
    // display owner-signed metadata and the backend remains the authority.
    return team['visibility'] === 'public'
  } catch { return false }
}

/**
 * Derives the browser read boundary only from coordinator-authored grant rows
 * that pass the same policy/team/principal/pin checks as the admin projection.
 * Signed-in non-owners fail closed until the entity stream is complete.
 */
export function deriveGuestVisibility(
  entities: readonly EntityProjection[], repository: string, recipient: string | null, at: number,
  entityEvidenceComplete = true, securityEvents: readonly StoredEvent[] = [],
): GuestVisibility | null {
  const owner = coordinateParts(repository).author
  if (recipient === null || recipient === owner) return null
  if (!entityEvidenceComplete) return denied()

  let grants
  try {
    const snapshot = buildAdminSnapshot(entities, repository, owner, COMPLETE_EVIDENCE, at)
    grants = snapshot.grants.rows
      .map((grant) => ({ ...grant, authority: snapshot.viewer.coordinator ?? '', repository }))
      .filter((grant) => grant.principal === recipient && grant.state === 'active' && (grant.expiresAt === null || grant.expiresAt > at) && directGrantAgrees(grant, securityEvents, entities))
  } catch {
    return denied()
  }
  if (grants.length === 0) return denied()

  const rules: VisibilityRule[] = []
  for (const grant of grants) {
    const broad = grant.roles.some((role) => BROAD_READ_ROLES.has(role))
    if (!broad && !grant.roles.includes('team-guest')) continue
    const taskIds = new Set(grant.taskScopes ?? [])
    const projectIds = new Set(grant.projectScopes ?? [])
    if (broad && grant.methodScopes.length === 0 && taskIds.size === 0 && projectIds.size === 0) return null
    rules.push({
      allTasks: broad && taskIds.size === 0,
      allProjects: broad && projectIds.size === 0,
      taskIds,
      projectIds,
      methods: new Set(grant.methodScopes),
    })
  }
  return rules.length === 0 ? denied() : { kind: 'restricted', rules }
}

export function guestCanReadTask(visibility: GuestVisibility | null, method: string, taskId: string): boolean {
  if (visibility === null) return true
  return visibility.rules.some((rule) => methodAdmitted(rule, method) && (rule.allTasks || rule.taskIds.has(taskId)))
}

export function guestTaskIDs(visibility: GuestVisibility | null, method: string): ReadonlySet<string> | undefined {
  if (visibility === null || visibility.rules.some((rule) => methodAdmitted(rule, method) && rule.allTasks)) return undefined
  const ids = new Set<string>()
  for (const rule of visibility.rules) if (methodAdmitted(rule, method)) for (const id of rule.taskIds) ids.add(id)
  return ids
}

export function guestCanReadProject(visibility: GuestVisibility | null, method: string, project: string): boolean {
  if (visibility === null) return true
  return visibility.rules.some((rule) => methodAdmitted(rule, method) && (rule.allProjects || rule.projectIds.has(project)))
}

export function guestVisibleTasks(tasks: readonly TaskSummary[], visibility: GuestVisibility | null, method = 'task/list'): TaskSummary[] {
  return tasks.filter((task) => guestCanReadTask(visibility, method, task.taskId))
}
