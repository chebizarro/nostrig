import type {
  AdminAuthority, AdminCollection, AdminRole, AdminSnapshot, AppRegistrationAdminRow, CustomerOpsAdmin, CustomerOpsConfigRow, GrantAdminRow,
  IdentityAdmin, IdentityAuthorityAdminRow, IdentityBindingAdminRow, OrganizationAdminRow, TeamAdminRow, TemplateAdminRow, WorkflowAdminRow,
} from '../entities/admin-types'
import { decodeAppRegistration } from '../entities/app-registration'
import { APP_SCOPE_PROFILE_NAMES, appScopeProfileSetMethods, parseAppRegistrationCoordinate } from '../protocol/app-install'
import { validateConversationOriginsData, validateRoutingRulesData, validateSLAPolicyData } from '../entities/customer-entities'
import {
  assertPolicyCoordinate, assertRepositoryCoordinate, buildDValue, coordinateParts, parseOrganizationCoordinate, parseProjectCoordinate,
  parseTeamCoordinate, parseWorkflowConfigurationCoordinate, teamAnchorRepository,
} from '../protocol/coordinates'
import { decodeTemplate } from '../tasktemplate'
import type { FreshnessEvidence } from './evidence'
import type { EntityProjection, ManifestDatabase } from './schema'

const ROLES = new Set<AdminRole>([
  'admin', 'operator', 'maintainer', 'dispatcher', 'worker', 'reviewer', 'read-only',
  'organization-owner', 'organization-admin', 'team-lead', 'team-member', 'team-guest',
  'triager', 'integration-bot', 'notification-worker',
])
const HEX64 = /^[0-9a-f]{64}$/
const GRANT_SNAPSHOT_SCHEMAS = new Set([
  'manifest.role-grant-snapshot.v1', 'manifest.role-grant-snapshot.v2', 'manifest.role-grant-snapshot.v3',
])
const STATUS = new Set(['triage', 'backlog', 'unstarted', 'started', 'completed', 'canceled'])

function object(data: string): Record<string, unknown> | null {
  try {
    const value = JSON.parse(data) as unknown
    return typeof value === 'object' && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : null
  } catch { return null }
}
const text = (value: unknown): string | null => typeof value === 'string' && value.length > 0 ? value : null
const strings = (value: unknown): string[] | null => Array.isArray(value) && value.every((item) => typeof item === 'string') ? [...value] as string[] : null
function optionalScope(data: Record<string, unknown> | null, name: string): string[] | null {
  if (data === null || !Object.prototype.hasOwnProperty.call(data, name)) return []
  const values = strings(data[name])
  if (values === null || values.some((value) => value.length === 0) || new Set(values).size !== values.length) return null
  return values.sort()
}
const validTaskID = (value: string): boolean => value.length > 0 && new TextEncoder().encode(value).length <= 256 && value.trim() === value && !/[\0\r\n]/.test(value)
const validMethod = (value: string): boolean => /^[a-z][a-z0-9]*(?:-[a-z0-9]+)*\/[a-z][a-z0-9]*(?:-[a-z0-9]+)*$/.test(value) && value.split('/').every((part) => part.length <= 64)
const collection = <T>(rows: readonly T[]): AdminCollection<T> => ({ rows, count: rows.length })
const unique = (values: readonly string[]): string[] => [...new Set(values)].sort()
const exactFields = (value: Record<string, unknown>, allowed: readonly string[]): boolean => Object.keys(value).every((key) => allowed.includes(key))
const canonicalIssuer = (value: string): boolean => {
  try { const url = new URL(value); return value.length <= 512 && value.trim() === value && url.protocol === 'https:' && url.host.length > 0 && url.username === '' && url.password === '' && url.hash === '' } catch { return false }
}
const sortedUnique = (values: readonly string[]): boolean => values.every((value, index) => index === 0 || values[index - 1]! < value)
const GRANTABLE_ROLES = new Set<AdminRole>([...ROLES].filter((role) => role !== 'organization-owner'))
function validSCIMConfig(value: unknown, repository: string, issuers: readonly string[]): boolean {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false
  const scim = value as Record<string, unknown>
  if (!exactFields(scim, ['issuer', 'groups']) || typeof scim['issuer'] !== 'string' || !issuers.includes(scim['issuer']) || !Array.isArray(scim['groups']) || scim['groups'].length > 256) return false
  const hashes = new Set<string>(); const teams = new Set<string>()
  let previousHash = ''
  for (const candidate of scim['groups']) {
    if (typeof candidate !== 'object' || candidate === null || Array.isArray(candidate)) return false
    const group = candidate as Record<string, unknown>
    if (!exactFields(group, ['external_id_hash', 'team', 'roles', 'repository_scopes', 'project_scopes', 'method_scopes'])) return false
    const hash = group['external_id_hash']; const team = group['team']; const roles = strings(group['roles']); const repositories = strings(group['repository_scopes'])
    const projects = group['project_scopes'] === undefined ? [] : strings(group['project_scopes']); const methods = group['method_scopes'] === undefined ? [] : strings(group['method_scopes'])
    if (typeof hash !== 'string' || !HEX64.test(hash) || hash <= previousHash || hashes.has(hash) || typeof team !== 'string' || teams.has(team) || roles === null || roles.length === 0 || roles.length > 16 || !sortedUnique(roles) || !roles.every((role) => GRANTABLE_ROLES.has(role as AdminRole)) || repositories === null || repositories.length !== 1 || repositories[0] !== repository || projects === null || projects.length > 128 || !sortedUnique(projects) || methods === null || methods.length > 256 || !sortedUnique(methods) || !methods.every(validMethod)) return false
    try { if (teamAnchorRepository(team) !== repository || !projects.every((scope) => parseProjectCoordinate(scope).repository === repository)) return false } catch { return false }
    previousHash = hash; hashes.add(hash); teams.add(team)
  }
  return true
}

const MAX_SAML_ISSUERS = 64
const MAX_SAML_TRUST_ANCHORS = 8
const MAX_SAML_TRUST_ANCHOR_BYTES = 8 << 10
// A trust anchor must be canonical padded base64: decoding and re-encoding has
// to reproduce the input exactly, because otherwise two spellings of one
// certificate are two distinct allowlist entries and signed state stops being
// canonical.
//
// The signer additionally requires each anchor to parse as an X.509
// certificate. This decoder deliberately does not, because a read-only panel
// gaining a certificate parser buys nothing: the anchors it shows were already
// validated by the owner-signing path, and a malformed one is refused there.
// What is checked here is everything that decides whether two projections of
// one authority agree.
const canonicalTrustAnchor = (value: string): boolean => {
  if (typeof value !== 'string' || value.length === 0) return false
  try {
    const der = atob(value)
    return der.length > 0 && der.length <= MAX_SAML_TRUST_ANCHOR_BYTES && btoa(der) === value
  } catch { return false }
}
/**
 * Decodes the signed SAML issuer allowlist into its entity IDs.
 *
 * Returns null for a malformed list so the caller fails closed, and [] when the
 * authority carries no SAML issuers at all -- the ordinary case for an
 * OIDC-only repository, which must keep decoding exactly as it did before.
 */
function samlIssuerEntityIDs(value: unknown): string[] | null {
  if (value === undefined) return []
  if (!Array.isArray(value) || value.length > MAX_SAML_ISSUERS) return null
  const entityIDs: string[] = []
  for (const candidate of value) {
    if (typeof candidate !== 'object' || candidate === null || Array.isArray(candidate)) return null
    const issuer = candidate as Record<string, unknown>
    if (!exactFields(issuer, ['entity_id', 'trust_anchors', 'sso_url'])) return null
    const entityID = issuer['entity_id']; const ssoURL = issuer['sso_url']; const anchors = strings(issuer['trust_anchors'])
    if (typeof entityID !== 'string' || !canonicalIssuer(entityID) || typeof ssoURL !== 'string' || !canonicalIssuer(ssoURL) ||
        anchors === null || anchors.length === 0 || anchors.length > MAX_SAML_TRUST_ANCHORS || !sortedUnique(anchors) || !anchors.every(canonicalTrustAnchor)) return null
    entityIDs.push(entityID)
  }
  // The signer sorts the list by entity_id and rejects duplicates, so a
  // projection that arrived in any other order did not come from it.
  return sortedUnique(entityIDs) ? entityIDs : null
}

interface DecodedIdentityAuthority { readonly coordinate: string; readonly eventId: string; readonly pubkey: string; readonly issuers: readonly string[]; readonly samlIssuers: readonly string[]; readonly admin: IdentityAuthorityAdminRow }
function identityAuthority(entities: readonly EntityProjection[], repository: string, owner: string, policy: string, policyEventId: string): DecodedIdentityAuthority | null {
  const expected = `30910:${owner}:${buildDValue('identity-authority', repository, 'current')}`
  const row = entities.find((entity) => entity.coordinate === expected && entity.type === 'identity-authority' && entity.scope === repository && entity.entityId === 'current' && entity.author.toLowerCase() === owner)
  if (row === undefined) return null
  const data = object(row.data)
  if (data === null || !exactFields(data, ['schema', 'repository', 'policy', 'policy_event_id', 'previous_event_id', 'authority_pubkey', 'salt', 'oidc_issuers', 'saml_issuers', 'scim'])) return null
  const issuers = data['oidc_issuers'] === undefined ? [] : strings(data['oidc_issuers'])
  const samlIssuers = samlIssuerEntityIDs(data['saml_issuers'])
  const previous = data['previous_event_id']
  if (data['schema'] !== 'manifest.identity-authority.v1' || data['repository'] !== repository || data['policy'] !== policy || data['policy_event_id'] !== policyEventId ||
      !HEX64.test(String(data['authority_pubkey'] ?? '')) || !/^[0-9a-f]{64}$/.test(String(data['salt'] ?? '')) || issuers === null || issuers.length > 64 || !sortedUnique(issuers) || !issuers.every(canonicalIssuer) || samlIssuers === null ||
      (previous !== undefined && !HEX64.test(String(previous))) || (data['scim'] !== undefined && !validSCIMConfig(data['scim'], repository, issuers))) return null
  if (row.coordinate !== expected) return null
  const pubkey = String(data['authority_pubkey'])
  return { coordinate: expected, eventId: row.sourceEventId, pubkey, issuers, samlIssuers, admin: { authorityPubkey: pubkey, issuerCount: issuers.length, samlIssuerCount: samlIssuers.length, scimConfigured: data['scim'] !== undefined, sourceEventId: row.sourceEventId } }
}
function identityBinding(row: EntityProjection, repository: string, policy: string, policyEventId: string, authority: DecodedIdentityAuthority): IdentityBindingAdminRow | null {
  const data = object(row.data)
  if (data === null || !exactFields(data, ['schema', 'repository', 'policy', 'policy_event_id', 'identity_authority', 'identity_authority_event_id', 'issuer', 'subject_hash', 'pubkey', 'previous_event_id', 'action'])) return null
  const action = data['action']; const previous = data['previous_event_id']; const subjectHash = data['subject_hash']; const issuer = data['issuer']
  if (row.scope !== repository || row.author.toLowerCase() !== authority.pubkey || data['schema'] !== 'manifest.identity-binding.v1' || data['repository'] !== repository || data['policy'] !== policy || data['policy_event_id'] !== policyEventId ||
      data['identity_authority'] !== authority.coordinate || data['identity_authority_event_id'] !== authority.eventId || typeof issuer !== 'string' || !(authority.issuers.includes(issuer) || authority.samlIssuers.includes(issuer)) || subjectHash !== row.entityId || !HEX64.test(String(subjectHash ?? '')) || !HEX64.test(String(data['pubkey'] ?? '')) ||
      (action !== 'bind' && action !== 'rotate' && action !== 'unbind') || (action === 'bind' ? previous !== undefined : !HEX64.test(String(previous ?? '')))) return null
  const expected = `30910:${authority.pubkey}:${buildDValue('identity-binding', repository, row.entityId)}`
  return row.coordinate === expected ? { pubkey: String(data['pubkey']), issuer, state: action === 'unbind' ? 'unbound' : 'active', action, sourceEventId: row.sourceEventId } : null
}

function repositoryPolicy(entities: readonly EntityProjection[], repository: string) {
  const owner = coordinateParts(assertRepositoryCoordinate(repository)).author.toLowerCase()
  const row = entities.find((entity) => entity.type === 'policy' && entity.scope === repository && entity.entityId === 'current' && entity.author.toLowerCase() === owner)
  if (row === undefined) return null
  const data = object(row.data)
  const coordination = data === null ? null : data['coordination']
  if (data?.['schema'] !== 'manifest.repository-policy.v1' || typeof coordination !== 'object' || coordination === null || Array.isArray(coordination)) return null
  const record = coordination as Record<string, unknown>
  const authorities = strings(record['authorities'])
  if (record['mode'] !== 'coordinated' || authorities?.length !== 1 || !HEX64.test(authorities[0]!)) return null
  const coordinate = row.coordinate
  try { assertPolicyCoordinate(coordinate, repository) } catch { return null }
  return { row, owner, coordinate, coordinator: authorities[0]! }
}

function organization(row: EntityProjection, repository: string, owner: string): OrganizationAdminRow | null {
  try {
    const parsed = parseOrganizationCoordinate(row.coordinate)
    const data = object(row.data)
    if (row.author.toLowerCase() !== owner || parsed.anchorRepository !== repository || row.scope !== repository || data?.['schema'] !== 'manifest.organization-team.v1' || data['id'] !== row.entityId || data['authority_repository'] !== repository) return null
    const displayName = text(data['display_name'])
    const visibility = text(data['visibility'])
    return displayName === null || visibility === null ? null : { coordinate: row.coordinate, id: row.entityId, displayName, visibility, sourceEventId: row.sourceEventId }
  } catch { return null }
}

function team(row: EntityProjection, repository: string, owner: string): TeamAdminRow | null {
  try {
    const parsed = parseTeamCoordinate(row.coordinate)
    const data = object(row.data)
    if (row.author.toLowerCase() !== owner || teamAnchorRepository(row.coordinate) !== repository || row.scope !== parsed.organizationCoordinate || data?.['schema'] !== 'manifest.organization-team.v1' || data['id'] !== row.entityId || data['authority_repository'] !== repository || data['organization'] !== parsed.organizationCoordinate) return null
    const displayName = text(data['display_name'])
    const visibility = text(data['visibility'])
    return displayName === null || visibility === null ? null : {
      coordinate: row.coordinate, organization: parsed.organizationCoordinate,
      parent: text(data['parent']), id: row.entityId, displayName, visibility, sourceEventId: row.sourceEventId,
    }
  } catch { return null }
}

/**
 * The app installation a v3 grant snapshot carries, as a coordinate.
 *
 * It throws rather than returning null on every violation, because `grant`
 * catches and drops the whole row: a snapshot whose installation block breaks
 * the protocol's rules is not a grant to render with one field missing, it is a
 * grant this client must not present at all.
 *
 * The rules are the coordinator's own, restated because a relay-only client has
 * no coordinator to ask and a reader that admitted more than the authority does
 * would show an authority nobody granted:
 *
 *   - v3 and the block imply each other. A v3 grant with no block claims a
 *     capability it does not carry; a block on v1/v2 is a widening that every
 *     already-deployed reader ignores.
 *   - Exactly the integration-bot role. An installation carrying `admin` would
 *     be an app holding a human's authority.
 *   - Method scopes may only NARROW the consented profiles, never exceed them.
 *   - No delegation: an app that could sub-delegate could widen its own blast
 *     radius past what the installer approved.
 */
function grantAppCoordinate(
  data: Record<string, unknown>, repository: string, principal: string,
  roles: readonly string[], methodScopes: readonly string[],
): string | null {
  const block = data['app']
  const present = block !== undefined && block !== null
  if ((data['schema'] === 'manifest.role-grant-snapshot.v3') !== present) {
    throw new Error('a grant carries an app installation exactly when it uses the v3 schema')
  }
  if (!present) return null
  if (typeof block !== 'object' || Array.isArray(block)) throw new Error('the app installation must be an object')
  const app = block as Record<string, unknown>
  const coordinate = text(app['app_coordinate'])
  if (coordinate === null) throw new Error('an app installation must name its app coordinate')
  // Throws on a coordinate that is not an app registration coordinate at all.
  if (parseAppRegistrationCoordinate(coordinate).repository !== repository) {
    throw new Error('the app installation names an app outside this repository')
  }
  if (!HEX64.test(String(app['app_event_id'] ?? '')) || !HEX64.test(String(app['challenge_event_id'] ?? ''))) {
    throw new Error('an app installation must pin the app revision and the consent it was issued against')
  }
  const installer = String(app['installer_pubkey'] ?? '')
  if (!HEX64.test(installer)) throw new Error('an app installation must name its installer')
  // The installer delegates to the app; a block naming the app as its own
  // installer is a self-issued authorization wearing a consent's clothes.
  if (installer === principal) throw new Error('an app installation installer must differ from the installed principal')
  const profiles = strings(app['scope_profiles'])
  if (profiles === null) throw new Error('an app installation must name its consented scope profiles')
  // The emptiness and duplication checks are here rather than borrowed from
  // appScopeProfileSetMethods, which refuses an unknown profile BY NAME but
  // returns an empty method set for an empty profile list rather than refusing
  // it -- as does its Go counterpart. Both languages refuse the empty set one
  // layer up, in the block's canonicalization, and this is that layer: an
  // installation consented to nothing is not a narrow installation, it is a
  // grant whose block says nothing about what was approved.
  if (profiles.length === 0 || profiles.length > APP_SCOPE_PROFILE_NAMES.length || new Set(profiles).size !== profiles.length) {
    throw new Error('an app installation must name a non-empty set of distinct scope profiles')
  }
  // Throws by name on an unknown profile: silently dropping one would make a
  // wider consent look narrower.
  const admitted = appScopeProfileSetMethods(profiles)
  for (const method of methodScopes) {
    if (!admitted.includes(method)) throw new Error(`method scope ${method} is outside the consented scope profiles`)
  }
  if (roles.length !== 1 || roles[0] !== 'integration-bot') {
    throw new Error('an app installation must carry exactly the integration-bot role')
  }
  if (data['parent_grant_id'] !== undefined) throw new Error('an app installation may not be delegated')
  return coordinate
}

function grant(row: EntityProjection, repository: string, coordinator: string, policy: string, policyEventId: string): GrantAdminRow | null {
  try {
    if (teamAnchorRepository(row.scope) !== repository || row.author.toLowerCase() !== coordinator) return null
    const data = object(row.data)
    const roles = strings(data?.['roles'])
    const repositories = strings(data?.['repository_scopes'])
    const projects = optionalScope(data, 'project_scopes')
    const tasks = optionalScope(data, 'task_scopes')
    const methods = optionalScope(data, 'method_scopes')
    const frontier = strings(data?.['grant_operation_frontier'])
    if (data === null || projects === null || tasks === null || methods === null) return null
    const state = data['state']
    const expires = data['expires_at']
    const schema = data['schema']
    if (!GRANT_SNAPSHOT_SCHEMAS.has(String(schema)) || (schema === 'manifest.role-grant-snapshot.v1' && Object.prototype.hasOwnProperty.call(data, 'task_scopes')) || data['team'] !== row.scope || data['principal'] !== row.entityId || !HEX64.test(String(data['principal'] ?? '')) || !HEX64.test(String(data['grant_id'] ?? '')) || (state !== 'active' && state !== 'revoked') ||
        roles === null || roles.length === 0 || roles.length > 16 || new Set(roles).size !== roles.length || !roles.every((role) => ROLES.has(role as AdminRole)) ||
        repositories === null || repositories.length === 0 || repositories.length > 64 || new Set(repositories).size !== repositories.length || !repositories.includes(repository) ||
        projects.length > 128 || tasks.length > 512 || methods.length > 256 || frontier === null || frontier.length === 0 || frontier.length > 256 || new Set(frontier).size !== frontier.length ||
        !tasks.every(validTaskID) || !methods.every(validMethod) || !frontier.every((id) => HEX64.test(id)) || data['policy'] !== policy || data['policy_event_id'] !== policyEventId ||
        (expires !== undefined && (!Number.isSafeInteger(expires) || Number(expires) <= 0))) return null
    for (const scope of repositories) assertRepositoryCoordinate(scope)
    for (const scope of projects) if (parseProjectCoordinate(scope).type !== 'project') return null
    return {
      coordinate: row.coordinate, team: row.scope, principal: data['principal'] as string,
      grantId: data['grant_id'] as string, state, roles: roles as AdminRole[], repositoryScopes: repositories,
      projectScopes: projects, taskScopes: tasks, methodScopes: methods, expiresAt: typeof expires === 'number' ? expires : null, policy, policyEventId,
      frontier, sourceEventId: row.sourceEventId,
      appCoordinate: grantAppCoordinate(data, repository, data['principal'] as string, roles, methods),
    }
  } catch { return null }
}

function workflow(row: EntityProjection, repository: string, policy: string, policyEventId: string): WorkflowAdminRow | null {
  try {
    const parsed = parseWorkflowConfigurationCoordinate(row.coordinate)
    const data = object(row.data)
    const states = Array.isArray(data?.['states']) ? data['states'] : null
    if (parsed.repository !== repository || row.scope !== parsed.scope || data?.['schema'] !== 'manifest.workflow-configuration.v1' || data['repository'] !== repository || data['policy'] !== policy || data['policy_event_id'] !== policyEventId || states === null) return null
    const mapped = states.map((candidate) => {
      if (typeof candidate !== 'object' || candidate === null || Array.isArray(candidate)) return null
      const state = candidate as Record<string, unknown>
      const id = text(state['id']); const name = text(state['name']); const category = text(state['category'])
      return id === null || name === null || category === null || !STATUS.has(category) ? null : { id, name, category, disabled: state['disabled'] === true }
    })
    if (mapped.some((state) => state === null)) return null
    const team = text(data['team'])
    if ((team ?? parsed.scope) !== parsed.scope && parsed.scope !== repository) return null
    return {
      coordinate: row.coordinate, scope: parsed.scope, repository, team: parsed.scope === repository ? null : parsed.scope,
      policy: String(data['policy'] ?? ''), policyEventId: String(data['policy_event_id'] ?? ''), sourceEventId: row.sourceEventId,
      initialStateId: String(data['initial_state_id'] ?? ''), states: mapped as WorkflowAdminRow['states'], data,
    }
  } catch { return null }
}

function template(row: EntityProjection, repository: string, policy: string, policyEventId: string): TemplateAdminRow | null {
  try {
    const decoded = decodeTemplate(JSON.parse(row.data) as never)
    if (decoded.repository !== repository || (decoded.team ?? repository) !== row.scope || decoded.policy !== policy || decoded.policy_event_id !== policyEventId) return null
    return { coordinate: row.coordinate, scope: row.scope, sourceEventId: row.sourceEventId, template: decoded }
  } catch { return null }
}

/**
 * One projected app registration.
 *
 * The signer rule is the one the whole family rests on: a registration is
 * repository-wide state about who may integrate, so only the repository OWNER
 * signs one. A revision from anyone else is not a registration this repository
 * made, whatever it says about itself.
 */
function appRegistration(row: EntityProjection, repository: string, owner: string, policy: string, policyEventId: string): AppRegistrationAdminRow | null {
  try {
    if (row.author.toLowerCase() !== owner || row.scope !== repository) return null
    const payload = decodeAppRegistration(row.data, row.scope, row.entityId)
    if (payload.policy !== policy || payload.policy_event_id !== policyEventId) return null
    const expected = `30910:${owner}:${buildDValue('app', repository, payload.id)}`
    if (row.coordinate !== expected) return null
    return {
      coordinate: row.coordinate, id: payload.id, repository,
      name: payload.name, homepageUrl: payload.homepage_url,
      redirectUriPatterns: payload.redirect_uri_patterns, scopeProfiles: payload.scope_profiles,
      contactPubkey: payload.contact_pubkey, action: payload.action,
      state: payload.revoked_at === undefined ? 'active' : 'revoked',
      revokedAt: payload.revoked_at ?? null, originsEventId: payload.origins_event_id,
      previousEventId: payload.previous_event_id ?? null, sourceEventId: row.sourceEventId,
    }
  } catch { return null }
}

function methodAllowed(grant: GrantAdminRow, method: string): boolean {
  return grant.methodScopes.length === 0 || grant.methodScopes.includes(method)
}
function hasRole(grant: GrantAdminRow, allowed: readonly AdminRole[]): boolean {
  return grant.roles.some((role) => allowed.includes(role))
}

export function buildAdminSnapshot(
  entities: readonly EntityProjection[], repository: string, viewer: string | null,
  evidence: FreshnessEvidence, at: number,
): AdminSnapshot {
  const policy = repositoryPolicy(entities, repository)
  const emptyAuthority: AdminAuthority = {
    level: 'none', canGrant: false, canRevoke: false, canPublishWorkflow: false, canPublishTemplate: false, canConfigureCustomerOps: false, canManageApps: false, canViewIdentity: false,
    grantId: null, methodScopes: null, policy: policy?.coordinate ?? null, policyEventId: policy?.row.sourceEventId ?? null,
    coordinator: policy?.coordinator ?? null, evidenceEventIds: policy === null ? [] : [policy.row.sourceEventId],
    complete: evidence.coverage === 'complete' && policy !== null,
    reason: policy === null ? 'signed repository policy or single coordinator unavailable' : viewer === null ? 'connect an identity' : 'identity has no administrative grant',
  }
  if (policy === null || viewer === null || !HEX64.test(viewer)) return hidden(repository, entities, evidence, emptyAuthority)

  const grants = entities.filter((row) => row.type === 'role-grant-snapshot').map((row) => grant(row, repository, policy.coordinator, policy.coordinate, policy.row.sourceEventId)).filter((row): row is GrantAdminRow => row !== null)
  const active = grants.filter((row) => row.state === 'active' && row.principal === viewer && (row.expiresAt === null || row.expiresAt > at))
  const owner = viewer === policy.owner
  const grantFor = (method: string, roles: readonly AdminRole[]) => active.some((row) => methodAllowed(row, method) && hasRole(row, roles))
  const authority: AdminAuthority = {
    level: owner ? 'owner' : active.length > 0 ? 'grant' : 'none',
    canGrant: owner || grantFor('grant/issue', ['admin', 'operator', 'organization-admin']),
    canRevoke: owner || grantFor('grant/revoke', ['admin', 'operator', 'organization-admin']),
    canPublishWorkflow: owner || grantFor('workflow/publish', ['admin', 'operator', 'organization-admin', 'maintainer', 'team-lead']),
    canPublishTemplate: owner || grantFor('template/publish', ['admin', 'operator', 'organization-admin', 'maintainer', 'team-lead']),
    canConfigureCustomerOps: owner || ['routing/rules-set', 'sla/policy-set', 'conversation/origins-set'].some((method) => grantFor(method, ['admin', 'operator', 'organization-admin'])),
    // Reading registrations is what an app-scoped grant admits; PUBLISHING one
    // is the repository owner's alone, and the planner refuses anyone else with
    // the protocol's own words rather than hiding the button.
    canManageApps: owner || ['app/register', 'app/update', 'app/revoke'].some((method) => grantFor(method, ['admin', 'maintainer', 'operator'])),
    canViewIdentity: owner,
    grantId: owner ? null : active[0]?.grantId ?? null, methodScopes: viewerMethodScopes(owner, active), policy: policy.coordinate, policyEventId: policy.row.sourceEventId,
    coordinator: policy.coordinator, evidenceEventIds: unique([policy.row.sourceEventId, ...active.map((row) => row.sourceEventId)]),
    complete: evidence.coverage === 'complete', reason: null,
  }
  if (!authority.canGrant && !authority.canRevoke && !authority.canPublishWorkflow && !authority.canPublishTemplate && !authority.canConfigureCustomerOps && !authority.canManageApps) {
    return hidden(repository, entities, evidence, { ...authority, level: 'none', reason: 'identity has no administrative grant' })
  }
  const canAuthor = (row: EntityProjection, method: string) => row.author.toLowerCase() === policy.owner || grants.some((candidate) => candidate.state === 'active' && candidate.principal === row.author.toLowerCase() && (candidate.expiresAt === null || candidate.expiresAt > at) && methodAllowed(candidate, method) && hasRole(candidate, ['admin', 'operator', 'organization-admin', 'maintainer', 'team-lead']) && (row.scope === repository || candidate.team === row.scope))
  const visibleTeamCoordinates = new Set(owner ? entities.filter((row) => row.type === 'team').map((row) => row.coordinate) : active.map((row) => row.team))
  const teams = entities.filter((row) => row.type === 'team').map((row) => team(row, repository, policy.owner)).filter((row): row is TeamAdminRow => row !== null && visibleTeamCoordinates.has(row.coordinate)).sort((a, b) => a.coordinate.localeCompare(b.coordinate))
  const visibleOrganizations = new Set(teams.map((row) => row.organization))
  const organizations = entities.filter((row) => row.type === 'organization').map((row) => organization(row, repository, policy.owner)).filter((row): row is OrganizationAdminRow => row !== null && (owner || visibleOrganizations.has(row.coordinate))).sort((a, b) => a.coordinate.localeCompare(b.coordinate))
  const workflows = authority.canPublishWorkflow ? entities.filter((row) => row.type === 'workflow-configuration' && canAuthor(row, 'workflow/publish')).map((row) => workflow(row, repository, policy.coordinate, policy.row.sourceEventId)).filter((row): row is WorkflowAdminRow => row !== null).sort((a, b) => a.coordinate.localeCompare(b.coordinate)) : []
  const templates = authority.canPublishTemplate ? entities.filter((row) => row.type === 'template' && canAuthor(row, 'template/publish')).map((row) => template(row, repository, policy.coordinate, policy.row.sourceEventId)).filter((row): row is TemplateAdminRow => row !== null).sort((a, b) => a.coordinate.localeCompare(b.coordinate)) : []
  const visibleGrants = authority.canGrant || authority.canRevoke ? grants.filter((row) => owner || visibleTeamCoordinates.has(row.team)).sort((a, b) => a.coordinate.localeCompare(b.coordinate)) : []
  // Visibility first, counts second: a count taken before the filter would tell
  // an operator how many registrations exist that they are not shown.
  const apps = authority.canManageApps ? entities.filter((row) => row.type === 'app-registration').map((row) => appRegistration(row, repository, policy.owner, policy.coordinate, policy.row.sourceEventId)).filter((row): row is AppRegistrationAdminRow => row !== null).sort((a, b) => a.coordinate.localeCompare(b.coordinate)) : []
  const customerOps = authority.canConfigureCustomerOps ? customerOpsRows(entities, repository) : { routingRules: null, slaPolicy: null, conversationOrigins: null }
  const currentIdentityAuthority = owner ? identityAuthority(entities, repository, policy.owner, policy.coordinate, policy.row.sourceEventId) : null
  const identity: IdentityAdmin = {
    authority: currentIdentityAuthority?.admin ?? null,
    bindings: collection(currentIdentityAuthority === null ? [] : entities.filter((row) => row.type === 'identity-binding').map((row) => identityBinding(row, repository, policy.coordinate, policy.row.sourceEventId, currentIdentityAuthority)).filter((row): row is IdentityBindingAdminRow => row !== null).sort((a, b) => a.sourceEventId.localeCompare(b.sourceEventId) || a.pubkey.localeCompare(b.pubkey))),
  }
  return snapshot(repository, entities, evidence, authority, organizations, teams, visibleGrants, workflows, templates, apps, customerOps, identity)
}

/**
 * The viewer's own effective method narrowing.
 *
 * An active grant that names no method scopes is not narrowed at all, and one
 * such grant makes the whole authority unnarrowed -- so null is returned rather
 * than a union that would silently narrow a viewer who is not.
 */
function viewerMethodScopes(owner: boolean, active: readonly GrantAdminRow[]): readonly string[] | null {
  if (owner || active.some((row) => row.methodScopes.length === 0)) return null
  return unique(active.flatMap((row) => [...row.methodScopes]))
}

function customerOpsRows(entities: readonly EntityProjection[], repository: string): CustomerOpsAdmin {
  const config = (type: string, validate: (data: string, scope: string) => unknown): CustomerOpsConfigRow | null => {
    const row = entities.find((entity) => entity.type === type && entity.scope === repository && entity.entityId === 'current')
    if (row === undefined) return null
    try {
      validate(row.data, row.scope)
      const data = object(row.data)
      return data === null ? null : { sourceEventId: row.sourceEventId, data }
    } catch { return null }
  }
  return {
    routingRules: config('routing-rules', validateRoutingRulesData),
    slaPolicy: config('sla-policy', validateSLAPolicyData),
    conversationOrigins: config('conversation-origins', validateConversationOriginsData),
  }
}

function hidden(repository: string, entities: readonly EntityProjection[], evidence: FreshnessEvidence, authority: AdminAuthority): AdminSnapshot {
  return snapshot(repository, entities, evidence, authority, [], [], [], [], [], [], { routingRules: null, slaPolicy: null, conversationOrigins: null }, { authority: null, bindings: collection([]) })
}
function snapshot(repository: string, entities: readonly EntityProjection[], evidence: FreshnessEvidence, authority: AdminAuthority, organizations: readonly OrganizationAdminRow[], teams: readonly TeamAdminRow[], grants: readonly GrantAdminRow[], workflows: readonly WorkflowAdminRow[], templates: readonly TemplateAdminRow[], apps: readonly AppRegistrationAdminRow[], customerOps: CustomerOpsAdmin, identity: IdentityAdmin): AdminSnapshot {
  return {
    generationId: unique(entities.map((row) => row.sourceEventId)).join('|'), repository,
    organizations: collection(organizations), teams: collection(teams), grants: collection(grants),
    workflows: collection(workflows), templates: collection(templates), apps: collection(apps),
    customerOps, identity, viewer: authority, evidence,
  }
}

export async function assembleAdminSnapshot(db: ManifestDatabase, repository: string, viewer: string | null, evidence: FreshnessEvidence, at: number): Promise<AdminSnapshot> {
  const transaction = db.transaction('projection_entities', 'readonly')
  const entities = await transaction.store.getAll()
  await transaction.done
  return buildAdminSnapshot(entities, repository, viewer, evidence, at)
}
