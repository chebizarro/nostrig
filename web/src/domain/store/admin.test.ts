import 'fake-indexeddb/auto'
import { describe, expect, it } from 'vitest'
import { buildDValue } from '../protocol/coordinates'
import { canonicalTemplate } from '../tasktemplate'
import { openManifestDatabase, type EntityProjection } from './schema'
import type { FreshnessEvidence } from './evidence'
import { assembleAdminSnapshot, buildAdminSnapshot } from './admin'

const owner = 'a'.repeat(64), coordinator = 'b'.repeat(64), member = 'c'.repeat(64), stranger = 'd'.repeat(64)
const repository = `30617:${owner}:repo`
const policyCoordinate = `30910:${owner}:${buildDValue('policy', repository, 'current')}`
const organization = `30910:${owner}:${buildDValue('org', repository, 'engineering')}`
const team = `30910:${owner}:${buildDValue('team', organization, 'web')}`
const id = (char: string) => char.repeat(64)
const evidence: FreshnessEvidence = { coverage: 'complete', offline: false, reasons: [], relays: ['wss://relay'], relaysAnswering: ['wss://relay'], filterDigests: ['f'], lastSuccessAt: 1, highWaterCreatedAt: 1 }
function entity(type: EntityProjection['type'], coordinate: string, scope: string, entityId: string, author: string, data: unknown, event = id('1')): EntityProjection {
  return { type, coordinate, scope, entityId, author, data: JSON.stringify(data), sourceEventId: event, sourceCreatedAt: 1, projectionVersion: 1 }
}
const policy = entity('policy', policyCoordinate, repository, 'current', owner, { schema: 'manifest.repository-policy.v1', writers: [], checkpoint_publishers: [], coordination: { mode: 'coordinated', authorities: [coordinator], default_lease_seconds: 60, max_lease_seconds: 600 } }, id('1'))
const org = entity('organization', organization, repository, 'engineering', owner, { schema: 'manifest.organization-team.v1', id: 'engineering', display_name: 'Engineering', authority_repository: repository, visibility: 'private', repository_scopes: [repository], policy: policyCoordinate, policy_event_id: id('1') }, id('2'))
const teamRow = entity('team', team, organization, 'web', owner, { schema: 'manifest.organization-team.v1', id: 'web', display_name: 'Web', authority_repository: repository, organization, visibility: 'private', repository_scopes: [repository], policy: policyCoordinate, policy_event_id: id('1') }, id('3'))
function grant(state: 'active' | 'revoked' = 'active', author = coordinator, methods: string[] = []): EntityProjection {
  return entity('role-grant-snapshot', `30910:${author}:${buildDValue('grant', team, member)}`, team, member, author, { schema: 'manifest.role-grant-snapshot.v1', team, principal: member, grant_id: id('4'), state, roles: ['maintainer'], repository_scopes: [repository], method_scopes: methods, policy: policyCoordinate, policy_event_id: id('1'), grant_operation_frontier: [id('4')] }, id('5'))
}
const workflow = entity('workflow-configuration', `30910:${owner}:${buildDValue('workflow', team, 'current')}`, team, 'current', owner, { schema: 'manifest.workflow-configuration.v1', repository, team, policy: policyCoordinate, policy_event_id: id('1'), initial_state_id: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted' }], priorities: [0,1,2,3,4].map((value) => ({ value, name: `P${value}` })) }, id('6'))
const templateData = canonicalTemplate({ schema: 'manifest.template.v1', repository, team, template_id: 'bug', variant: 'issue', policy: policyCoordinate, policy_event_id: id('1'), name: 'Bug', issue: { title_pattern: 'Bug' } })
const template = entity('template', `30910:${owner}:${buildDValue('template', team, 'bug')}`, team, 'bug', owner, templateData, id('7'))
const identityAuthorityCoordinate = `30910:${owner}:${buildDValue('identity-authority', repository, 'current')}`
const identityAuthority = entity('identity-authority', identityAuthorityCoordinate, repository, 'current', owner, { schema: 'manifest.identity-authority.v1', repository, policy: policyCoordinate, policy_event_id: id('1'), authority_pubkey: coordinator, salt: id('0'), oidc_issuers: ['https://idp.example'], scim: { issuer: 'https://idp.example', groups: [] } }, id('8'))
const subjectHash = id('f')
const identityBinding = entity('identity-binding', `30910:${coordinator}:${buildDValue('identity-binding', repository, subjectHash)}`, repository, subjectHash, coordinator, { schema: 'manifest.identity-binding.v1', repository, policy: policyCoordinate, policy_event_id: id('1'), identity_authority: identityAuthorityCoordinate, identity_authority_event_id: id('8'), issuer: 'https://idp.example', subject_hash: subjectHash, pubkey: member, action: 'bind' }, id('9'))
const scheme = `${'http'}s://`
const appCoordinate = `30910:${owner}:${buildDValue('app', repository, 'helpdesk')}`
const appData = {
  schema: 'manifest.app-registration.v1', id: 'helpdesk', app_coordinate: appCoordinate, repository,
  policy: policyCoordinate, policy_event_id: id('1'), action: 'register', name: 'Helpdesk Bridge',
  homepage_url: `${scheme}apps.example.com/helpdesk`,
  redirect_uri_patterns: [`${scheme}apps.example.com/callback`, `${scheme}apps.example.com/hooks/*`],
  contact_pubkey: id('c'), scope_profiles: ['comment:write', 'task:read'], origins_event_id: id('9'),
}
const appRegistration = entity('app-registration', appCoordinate, repository, 'helpdesk', owner, appData, id('a'))
const all = [policy, org, teamRow, grant(), workflow, template, identityAuthority, identityBinding, appRegistration]

describe('admin snapshot authority and visibility', () => {
  it('assembles one IndexedDB query cut and reconstructs it identically after restart', async () => {
    const name = `admin-snapshot-${crypto.randomUUID()}`
    let db = await openManifestDatabase(name)
    const tx = db.transaction('projection_entities', 'readwrite')
    for (const row of all) await tx.store.put(row)
    await tx.done
    const first = await assembleAdminSnapshot(db, repository, owner, evidence, 10)
    db.close()
    db = await openManifestDatabase(name)
    const replay = await assembleAdminSnapshot(db, repository, owner, evidence, 10)
    expect(replay).toEqual(first)
    db.close()
  })

  it('builds every collection for the owner and is permutation/restart stable', () => {
    const first = buildAdminSnapshot(all, repository, owner, evidence, 10)
    const replay = buildAdminSnapshot([...all].reverse(), repository, owner, evidence, 10)
    expect(first.viewer.level).toBe('owner')
    expect([first.organizations.count, first.teams.count, first.grants.count, first.workflows.count, first.templates.count]).toEqual([1,1,1,1,1])
    expect(replay).toEqual(first)
  })

  it('shows owner-only typed binding status without relay subject identifiers or PII', () => {
    const ownerView = buildAdminSnapshot(all, repository, owner, evidence, 10)
    expect(ownerView.viewer.canViewIdentity).toBe(true)
    expect(ownerView.identity.authority).toMatchObject({ authorityPubkey: coordinator, issuerCount: 1, scimConfigured: true })
    expect(ownerView.identity.bindings.rows).toEqual([{ pubkey: member, issuer: 'https://idp.example', state: 'active', action: 'bind', sourceEventId: id('9') }])
    expect(JSON.stringify(ownerView.identity)).not.toContain(subjectHash)
    const nonOwner = buildAdminSnapshot(all, repository, member, evidence, 10)
    expect(nonOwner.viewer.canViewIdentity).toBe(false)
    expect(nonOwner.identity.bindings.count).toBe(0)
    const pii = { ...identityBinding, data: JSON.stringify({ ...JSON.parse(identityBinding.data), email: 'employee@example.com' }) }
    expect(buildAdminSnapshot([...all.filter((row) => row !== identityBinding), pii], repository, owner, evidence, 10).identity.bindings.count).toBe(0)

    const outsiderAuthority = entity('identity-authority', `30910:${stranger}:${buildDValue('identity-authority', repository, 'current')}`, repository, 'current', stranger, JSON.parse(identityAuthority.data), id('7'))
    const withOutsiderFirst = buildAdminSnapshot([policy, outsiderAuthority, identityAuthority, identityBinding], repository, owner, evidence, 10)
    expect(withOutsiderFirst.identity).toEqual(ownerView.identity)

    const invalidSCIM = { ...identityAuthority, data: JSON.stringify({ ...JSON.parse(identityAuthority.data), scim: { issuer: 'https://idp.example', groups: [], email: 'employee@example.com' } }) }
    expect(buildAdminSnapshot([policy, invalidSCIM, identityBinding], repository, owner, evidence, 10).identity.authority).toBeNull()
  })

  it('accepts v2 task scopes and rejects task scopes under v1', () => {
    const base = grant()
    const v2 = { ...base, data: JSON.stringify({ ...JSON.parse(base.data), schema: 'manifest.role-grant-snapshot.v2', task_scopes: ['task-1'] }) }
    expect(buildAdminSnapshot([policy, org, teamRow, v2], repository, owner, evidence, 10).grants.rows[0]?.taskScopes).toEqual(['task-1'])
    const invalidV1 = { ...v2, data: JSON.stringify({ ...JSON.parse(v2.data), schema: 'manifest.role-grant-snapshot.v1' }) }
    expect(buildAdminSnapshot([policy, org, teamRow, invalidV1], repository, owner, evidence, 10).grants.count).toBe(0)
    const emptyV1 = { ...base, data: JSON.stringify({ ...JSON.parse(base.data), task_scopes: [] }) }
    expect(buildAdminSnapshot([policy, org, teamRow, emptyV1], repository, owner, evidence, 10).grants.count).toBe(0)
    for (const methodScopes of [null, 'task/get', [''], ['task/get', 'task/get']]) {
      const malformed = { ...v2, data: JSON.stringify({ ...JSON.parse(v2.data), method_scopes: methodScopes }) }
      expect(buildAdminSnapshot([policy, org, teamRow, malformed], repository, owner, evidence, 10).grants.count).toBe(0)
    }
  })

  it('applies method-scoped visibility before every count and follows account switches', () => {
    const scoped = buildAdminSnapshot([policy, org, teamRow, grant('active', coordinator, ['workflow/publish']), workflow, template], repository, member, evidence, 10)
    expect(scoped.viewer.canPublishWorkflow).toBe(true)
    expect(scoped.viewer.canPublishTemplate).toBe(false)
    expect([scoped.organizations.count, scoped.teams.count, scoped.grants.count, scoped.workflows.count, scoped.templates.count]).toEqual([1,1,0,1,0])
    const switched = buildAdminSnapshot(all, repository, stranger, evidence, 10)
    expect([switched.organizations.count, switched.teams.count, switched.grants.count, switched.workflows.count, switched.templates.count, switched.apps.count]).toEqual([0,0,0,0,0,0])
  })

  it.each([
    ['removed member', [policy, org, teamRow, grant('revoked'), workflow, template]],
    ['wrong coordinator', [policy, org, teamRow, grant('active', stranger), workflow, template]],
  ])('%s cannot discover rows or counts', (_name, rows) => {
    const snapshot = buildAdminSnapshot(rows, repository, member, evidence, 10)
    expect(snapshot.viewer.level).toBe('none')
    expect(Object.values(snapshot).filter((value) => typeof value === 'object' && value !== null && 'count' in value).map((value) => (value as { count: number }).count)).toEqual([0,0,0,0,0,0])
  })

  it('cannot expand signed authority from a local preference object', () => {
    const result = (buildAdminSnapshot as unknown as (...args: unknown[]) => ReturnType<typeof buildAdminSnapshot>)(all, repository, stranger, evidence, 10, { showAdmin: true, role: 'owner' })
    expect(result.viewer.level).toBe('none')
    expect(result.organizations.count).toBe(0)
  })

  it('never turns incomplete evidence into signing authority', () => {
    const stale = buildAdminSnapshot(all, repository, owner, { ...evidence, coverage: 'stale', offline: true }, 10)
    expect(stale.viewer.level).toBe('owner')
    expect(stale.viewer.complete).toBe(false)
  })
})

describe('app registrations in the administrative snapshot', () => {
  it('shows the owner every signed registration, tombstones included', () => {
    const spent = entity('app-registration', `30910:${owner}:${buildDValue('app', repository, 'legacy')}`, repository, 'legacy', owner, {
      ...appData, id: 'legacy', app_coordinate: `30910:${owner}:${buildDValue('app', repository, 'legacy')}`,
      action: 'revoke', previous_event_id: id('a'), revoked_at: 1700000000,
    }, id('b'))
    const snapshot = buildAdminSnapshot([...all, spent], repository, owner, evidence, 10)
    expect(snapshot.apps.count).toBe(2)
    expect(snapshot.apps.rows.map((row) => [row.id, row.state])).toEqual([['helpdesk', 'active'], ['legacy', 'revoked']])
    // A revoked registration stays readable: hiding it would make "this app was
    // retired" indistinguishable from "this app never existed".
    expect(snapshot.apps.rows[1]?.revokedAt).toBe(1700000000)
    expect(snapshot.apps.rows[0]?.redirectUriPatterns).toEqual(appData.redirect_uri_patterns)
  })

  it('refuses a registration signed by anyone but the repository owner', () => {
    const forged = entity('app-registration', `30910:${stranger}:${buildDValue('app', repository, 'helpdesk')}`, repository, 'helpdesk', stranger, appData, id('b'))
    const snapshot = buildAdminSnapshot([policy, org, teamRow, grant(), forged], repository, owner, evidence, 10)
    expect(snapshot.apps.count).toBe(0)
  })

  it('shows no row and no count to an identity with no administrative grant', () => {
    const snapshot = buildAdminSnapshot(all, repository, stranger, evidence, 10)
    expect(snapshot.viewer.canManageApps).toBe(false)
    expect([snapshot.apps.rows.length, snapshot.apps.count]).toEqual([0, 0])
  })

  it('carries the viewer method narrowing that decides a scope-exceeding consent', () => {
    // An unnarrowed active grant means the viewer is not narrowed at all, which
    // is what an unscoped grant means everywhere else in the registry.
    expect(buildAdminSnapshot([policy, org, teamRow, grant('active', coordinator, [])], repository, member, evidence, 10).viewer.methodScopes).toBeNull()
    const narrowed = buildAdminSnapshot(
      [policy, org, teamRow, grant('active', coordinator, ['app/register', 'task/get'])], repository, member, evidence, 10,
    )
    expect(narrowed.viewer.canManageApps).toBe(true)
    expect(narrowed.viewer.methodScopes).toEqual(['app/register', 'task/get'])
    // The owner is the implicit root authority no signed grant can name.
    expect(buildAdminSnapshot(all, repository, owner, evidence, 10).viewer.methodScopes).toBeNull()
  })
})
