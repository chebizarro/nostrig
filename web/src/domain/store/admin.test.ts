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
// A real self-signed P-256 certificate in canonical padded base64 DER, so the
// fixture is a value the owner-signing path would actually accept rather than
// an arbitrary blob that only satisfies this decoder. Its DER length is
// deliberately not a multiple of three, so the encoding carries padding that
// the non-canonical case below can strip.
const samlAnchor = 'MIIBijCCATGgAwIBAgIUSqhutSjDpJYqntsZsIDIl0qB/hMwCgYIKoZIzj0EAwIwGzEZMBcGA1UEAwwQc2FtbC5leGFtcGxlLmNvbTAeFw0yNjA5MDgwNDE5MTNaFw0zNjA5MDUwNDE5MTNaMBsxGTAXBgNVBAMMEHNhbWwuZXhhbXBsZS5jb20wWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAASfDuosvycNAe2a85tT4dllEKPaSBJlUCc0PcxiN/t791d46pVc4dQr88TtUpuLz01TZUADaFj/dPErFgUtG8jbo1MwUTAdBgNVHQ4EFgQUEBqKE9eT2quJGx+OtTav3hwCdoUwHwYDVR0jBBgwFoAUEBqKE9eT2quJGx+OtTav3hwCdoUwDwYDVR0TAQH/BAUwAwEB/zAKBggqhkjOPQQDAgNHADBEAiA8cG654561QAGNmEdfXvogl/lvcS6OusCCTJvQnbKjYAIgSqpo9VtamZquKZtjifP7ocQu7bZRbbjPY1HIDo1iqzo='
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

  // An authority carrying saml_issuers decodes, and a binding whose issuer is a
  // SAML entity ID renders.
  //
  // Previously the field list was exact and did not name saml_issuers, so any
  // authority that carried one decoded to null and the whole panel blanked --
  // it failed closed, but it reported "no signed identity authority observed"
  // about a repository that had one. The binding check then compounded it by
  // requiring the issuer to be in oidc_issuers, which a SAML binding never is:
  // the SAML flow hashes the subject under the IdP entity ID.
  it('decodes SAML issuers additively and renders bindings from either allowlist', () => {
    const samlEntityID = 'https://saml.example.com'
    const samlIssuer = { entity_id: samlEntityID, trust_anchors: [samlAnchor], sso_url: 'https://saml.example.com/sso' }
    const authorityData = JSON.parse(identityAuthority.data) as Record<string, unknown>

    // Both allowlists present, which is the shape a repository migrating from
    // OIDC to SAML actually holds.
    const both = entity('identity-authority', identityAuthorityCoordinate, repository, 'current', owner, { ...authorityData, saml_issuers: [samlIssuer] }, id('8'))
    const samlBinding = entity('identity-binding', `30910:${coordinator}:${buildDValue('identity-binding', repository, subjectHash)}`, repository, subjectHash, coordinator, { schema: 'manifest.identity-binding.v1', repository, policy: policyCoordinate, policy_event_id: id('1'), identity_authority: identityAuthorityCoordinate, identity_authority_event_id: id('8'), issuer: samlEntityID, subject_hash: subjectHash, pubkey: member, action: 'bind' }, id('9'))

    const view = buildAdminSnapshot([policy, both, samlBinding], repository, owner, evidence, 10)
    expect(view.identity.authority).toMatchObject({ authorityPubkey: coordinator, issuerCount: 1, samlIssuerCount: 1 })
    expect(view.identity.bindings.rows).toEqual([{ pubkey: member, issuer: samlEntityID, state: 'active', action: 'bind', sourceEventId: id('9') }])

    // An OIDC binding against the same authority still renders, so SAML support
    // was added rather than swapped in.
    expect(buildAdminSnapshot([policy, both, identityBinding], repository, owner, evidence, 10).identity.bindings.count).toBe(1)

    // SAML-only, with no oidc_issuers and no SCIM at all.
    const { oidc_issuers: _oidc, scim: _scim, ...withoutOIDC } = authorityData
    const samlOnly = entity('identity-authority', identityAuthorityCoordinate, repository, 'current', owner, { ...withoutOIDC, saml_issuers: [samlIssuer] }, id('8'))
    const samlOnlyView = buildAdminSnapshot([policy, samlOnly, samlBinding], repository, owner, evidence, 10)
    expect(samlOnlyView.identity.authority).toMatchObject({ issuerCount: 0, samlIssuerCount: 1, scimConfigured: false })
    expect(samlOnlyView.identity.bindings.count).toBe(1)

    // An authority with no saml_issuers decodes exactly as before.
    expect(buildAdminSnapshot([policy, identityAuthority, identityBinding], repository, owner, evidence, 10).identity.authority).toMatchObject({ issuerCount: 1, samlIssuerCount: 0 })
  })

  // The decoder mirrors what the signer refuses, so a projection the signer
  // could not have produced does not render as signed state.
  it('fails closed on malformed SAML issuer allowlists', () => {
    const authorityData = JSON.parse(identityAuthority.data) as Record<string, unknown>
    const withSAML = (issuers: unknown) => buildAdminSnapshot(
      [policy, entity('identity-authority', identityAuthorityCoordinate, repository, 'current', owner, { ...authorityData, saml_issuers: issuers }, id('8'))],
      repository, owner, evidence, 10,
    ).identity.authority
    const valid = { entity_id: 'https://saml.example.com', trust_anchors: [samlAnchor], sso_url: 'https://saml.example.com/sso' }
    expect(withSAML([valid])).not.toBeNull()

    expect(withSAML([{ ...valid, entity_id: 'http://saml.example.com' }]), 'a non-https entity ID').toBeNull()
    expect(withSAML([{ ...valid, sso_url: 'not-a-url' }]), 'an unusable sign-on endpoint').toBeNull()
    expect(withSAML([{ ...valid, trust_anchors: [] }]), 'an issuer pinning no trust anchor').toBeNull()
    expect(withSAML([{ ...valid, trust_anchors: ['not base64!'] }]), 'a trust anchor that is not base64').toBeNull()
    // Non-canonical base64: unpadded spellings of one certificate would be two
    // distinct allowlist entries. The fixture is asserted to carry padding
    // first, because a fixture without any would make this a no-op that passes
    // for the wrong reason.
    expect(samlAnchor.endsWith('='), 'the anchor fixture must carry padding to strip').toBe(true)
    expect(withSAML([{ ...valid, trust_anchors: [samlAnchor.replace(/=+$/, '')] }]), 'an unpadded trust anchor').toBeNull()
    expect(withSAML([{ ...valid, email: 'employee@example.com' }]), 'an unknown field carrying PII').toBeNull()
    expect(withSAML([valid, valid]), 'a duplicated entity ID').toBeNull()
    expect(withSAML([
      { ...valid, entity_id: 'https://zzz.example.com' },
      { ...valid, entity_id: 'https://aaa.example.com' },
    ]), 'issuers out of signed order').toBeNull()
    expect(withSAML('https://saml.example.com'), 'a string where a list belongs').toBeNull()

    // SCIM stays deliberately OIDC-only: a SCIM externalId is defined as the
    // OIDC subject, so a SCIM block naming a SAML entity ID is not signed state
    // the coordinator could have produced.
    const scimOnSAML = entity('identity-authority', identityAuthorityCoordinate, repository, 'current', owner, { ...authorityData, saml_issuers: [valid], scim: { issuer: 'https://saml.example.com', groups: [] } }, id('8'))
    expect(buildAdminSnapshot([policy, scimOnSAML], repository, owner, evidence, 10).identity.authority).toBeNull()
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

  // nostrig-ifro. An app installation is an ordinary grant carrying one extra
  // block, and before this the browser did worse than hide the block: the v3
  // schema was not in the accepted set at all, so the whole row was dropped and
  // an installed app was invisible in the grants panel.
  //
  // Dropping it cost more than the display. Every grant and revocation this
  // client plans cites the team's grant-operation frontier, assembled from the
  // rows it can see, so a team with an installed app produced operations whose
  // parents were missing the installation's own frontier.
  it('surfaces the app an installation installs and refuses a block that breaks the installation rules', () => {
    const install = (overrides: Record<string, unknown> = {}, block: Record<string, unknown> | null = {}) => {
      const data = { ...JSON.parse(grant().data), schema: 'manifest.role-grant-snapshot.v3', roles: ['integration-bot'], ...overrides }
      if (block === null) delete data['app']
      else data['app'] = {
        app_coordinate: appCoordinate, app_event_id: id('a'), challenge_event_id: id('b'),
        installer_pubkey: owner, scope_profiles: ['task:read'], ...block,
      }
      return { ...grant(), data: JSON.stringify(data) }
    }
    const rows = (row: EntityProjection) => buildAdminSnapshot([policy, org, teamRow, row, appRegistration], repository, owner, evidence, 10).grants

    const installed = rows(install())
    expect(installed.count, 'a v3 installation is a grant this client must show').toBe(1)
    expect(installed.rows[0]?.appCoordinate).toBe(appCoordinate)
    // And an ordinary grant is not an installation, which is the distinction
    // the panel renders. Null rather than absent: "installs nothing" is a fact.
    expect(buildAdminSnapshot([policy, org, teamRow, grant()], repository, owner, evidence, 10).grants.rows[0]?.appCoordinate).toBeNull()

    // The v3-and-the-block imply each other rule, in both directions.
    expect(rows(install({}, null)).count, 'v3 claiming an installation it does not carry').toBe(0)
    expect(rows(install({ schema: 'manifest.role-grant-snapshot.v2' })).count, 'a block a deployed v2 reader would ignore').toBe(0)

    // Each rule that makes an installation a BOUNDED delegation. Any of these
    // admitted here would show an authority the coordinator never granted.
    expect(rows(install({ roles: ['admin', 'integration-bot'] })).count, 'an app holding a human role').toBe(0)
    expect(rows(install({ method_scopes: ['task/update'] })).count, 'method scopes outside the consented profiles').toBe(0)
    expect(rows(install({ parent_grant_id: id('7') })).count, 'a sub-delegated installation').toBe(0)
    expect(rows(install({}, { scope_profiles: ['task:invent'] })).count, 'an unknown scope profile').toBe(0)
    expect(rows(install({}, { scope_profiles: [] })).count, 'consent to nothing').toBe(0)
    expect(rows(install({}, { installer_pubkey: member })).count, 'an app that installed itself').toBe(0)
    expect(rows(install({}, { app_coordinate: `30910:${owner}:${buildDValue('app', `30617:${owner}:other`, 'helpdesk')}` })).count,
      'an app anchored in another repository').toBe(0)
    expect(rows(install({}, { app_coordinate: team })).count, 'a coordinate that is not an app registration').toBe(0)
    for (const field of ['app_event_id', 'challenge_event_id']) {
      expect(rows(install({}, { [field]: 'not-an-event-id' })).count, `${field} must pin a real revision`).toBe(0)
    }

    // Narrowing WITHIN the consented profiles is the one method-scope shape an
    // installation may carry, so the refusal above is proved to be about
    // exceeding the profile rather than about method scopes existing.
    expect(rows(install({ method_scopes: ['task/get'] }, { scope_profiles: ['task:read'] })).count).toBe(1)
    expect(rows(install({}, { scope_profiles: ['task:read', 'task:read'] })).count, 'a duplicated profile').toBe(0)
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
