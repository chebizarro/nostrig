import { describe, expect, it, vi } from 'vitest'
import type { Signer } from '../auth/signer'
import type { AdminSnapshot } from '../entities/admin-types'
import { buildDValue } from '../protocol/coordinates'
import { canonicalTemplate } from '../tasktemplate'
import type { NostrEvent } from '../wire/nostr-event'
import { appRegistrationDraftRefusal, planAdminAction, signAdminPlan, withSignedAdminEvent } from './admin-planner'

const owner = 'a'.repeat(64), coordinator = 'b'.repeat(64), principal = 'c'.repeat(64), eventId = 'd'.repeat(64)
const repository = `30617:${owner}:repo`, organization = `30910:${owner}:${buildDValue('org', repository, 'org')}`, team = `30910:${owner}:${buildDValue('team', organization, 'team')}`
const policy = `30910:${owner}:${buildDValue('policy', repository, 'current')}`
const workflowCoordinate = `30910:${owner}:${buildDValue('workflow', team, 'current')}`
const template = canonicalTemplate({ schema: 'manifest.template.v1', repository, team, template_id: 'bug', variant: 'issue', policy, policy_event_id: eventId, name: 'Bug', issue: { title_pattern: 'Bug' } })
const snapshot: AdminSnapshot = {
  generationId: 'g', repository,
  organizations: { rows: [{ coordinate: organization, id: 'org', displayName: 'Org', visibility: 'private', sourceEventId: eventId }], count: 1 },
  teams: { rows: [{ coordinate: team, organization, parent: null, id: 'team', displayName: 'Team', visibility: 'public', sourceEventId: eventId }], count: 1 },
  grants: { rows: [{ coordinate: `30910:${coordinator}:${buildDValue('grant', team, coordinator)}`, team, principal: coordinator, grantId: 'e'.repeat(64), state: 'active', roles: ['admin'], repositoryScopes: [repository], methodScopes: [], expiresAt: null, policy, policyEventId: eventId, frontier: ['e'.repeat(64)], sourceEventId: 'f'.repeat(64), appCoordinate: null }], count: 1 },
  workflows: { rows: [{ coordinate: workflowCoordinate, scope: team, repository, team, policy, policyEventId: eventId, sourceEventId: eventId, initialStateId: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted', disabled: false }], data: { schema: 'manifest.workflow-configuration.v1', repository, team, policy, policy_event_id: eventId, initial_state_id: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted' }], priorities: [0,1,2,3,4].map((value) => ({ value, name: `P${value}` })) } }], count: 1 },
  templates: { rows: [{ coordinate: `30910:${owner}:${buildDValue('template', team, 'bug')}`, scope: team, sourceEventId: eventId, template }], count: 1 },
  apps: { rows: [], count: 0 },
  customerOps: { routingRules: null, slaPolicy: null, conversationOrigins: null },
  identity: { authority: null, bindings: { rows: [], count: 0 } },
  viewer: { level: 'grant', canGrant: true, canRevoke: true, canPublishWorkflow: true, canPublishTemplate: true, canConfigureCustomerOps: true, canManageApps: true, canViewIdentity: false, grantId: 'e'.repeat(64), methodScopes: null, policy, policyEventId: eventId, coordinator, evidenceEventIds: [eventId], complete: true, reason: null },
  evidence: { coverage: 'complete', offline: false, reasons: [], relays: ['wss://relay'], relaysAnswering: ['wss://relay'], filterDigests: ['f'], lastSuccessAt: 1, highWaterCreatedAt: 1 },
}
const context = { online: true, signerPubkey: coordinator, configuredCoordinator: coordinator, createdAt: 100 }

describe('typed administration planner', () => {
  it('plans registry-typed grant, revoke, workflow and template publications', () => {
    const actions = [
      { type: 'grant' as const, team, principal, roles: ['team-member' as const], methodScopes: ['task/update'] },
      { type: 'revoke' as const, grant: snapshot.grants.rows[0]! },
      { type: 'publish-workflow' as const, workflow: snapshot.workflows.rows[0]!, stateNames: { open: 'Ready' } },
      { type: 'publish-template' as const, template: snapshot.templates.rows[0]!, name: 'Bug report', description: 'Typed template' },
    ]
    expect(actions.map((action) => planAdminAction(snapshot, action, context))).toMatchObject([
      { kind: 'mutation', cliOperation: 'grant-issue', eventParameter: 'security_event' },
      { kind: 'mutation', cliOperation: 'grant-revoke', eventParameter: 'security_event' },
      { kind: 'mutation', cliOperation: 'workflow-publish', expectedEventId: eventId },
      { kind: 'mutation', cliOperation: 'template-publish', expectedEventId: eventId },
    ])
  })

  it('refuses partial private-team membership plans', () => {
    const privateSnapshot = { ...snapshot, teams: { rows: [{ ...snapshot.teams.rows[0]!, visibility: 'private' as const }], count: 1 } }
    expect(planAdminAction(privateSnapshot, { type: 'grant', team, principal, roles: ['team-member'], methodScopes: [] }, context)).toMatchObject({ kind: 'refused', reason: expect.stringContaining('epoch-rotation') })
    expect(planAdminAction(privateSnapshot, { type: 'revoke', grant: snapshot.grants.rows[0]! }, context)).toMatchObject({ kind: 'refused', reason: expect.stringContaining('epoch-rotation') })
  })

  it.each([
    ['offline', { ...context, online: false }, 'online-only'],
    ['wrong coordinator', { ...context, configuredCoordinator: principal }, 'does not match'],
    ['wrong signing key', { ...context, signerPubkey: principal }, 'epoch authority'],
  ])('refuses %s before signing', (_name, changed, reason) => {
    expect(planAdminAction(snapshot, { type: 'grant', team, principal, roles: ['team-member'], methodScopes: [] }, changed)).toMatchObject({ kind: 'refused', reason: expect.stringContaining(reason) })
  })

  it('refuses stale CAS, wrong repository/team and invalid typed forms', () => {
    const stale = { ...snapshot.workflows.rows[0]!, sourceEventId: '0'.repeat(64) }
    expect(planAdminAction(snapshot, { type: 'publish-workflow', workflow: stale, stateNames: {} }, context)).toMatchObject({ kind: 'refused', reason: expect.stringContaining('revision') })
    expect(planAdminAction(snapshot, { type: 'grant', team: team.replace('team', 'other'), principal, roles: ['team-member'], methodScopes: [] }, context).kind).toBe('refused')
    expect(planAdminAction(snapshot, { type: 'grant', team, principal: 'BAD', roles: ['team-member'], methodScopes: [] }, context).kind).toBe('refused')
    expect(planAdminAction(snapshot, { type: 'grant', team, principal, roles: ['team-member'], methodScopes: ['made/up'] }, context).kind).toBe('refused')
    expect(planAdminAction(snapshot, { type: 'publish-template', template: snapshot.templates.rows[0]!, name: '', description: '' }, context).kind).toBe('refused')
  })

  it.each(['nip07', 'nip46'] as const)('propagates %s rejection/cancellation and never creates params', async (kind) => {
    const plan = planAdminAction(snapshot, { type: 'publish-template', template: snapshot.templates.rows[0]!, name: 'Bug', description: '' }, context)
    expect(plan.kind).toBe('mutation')
    if (plan.kind !== 'mutation') return
    const signer: Signer = { kind, pubkey: coordinator, label: kind, sign: vi.fn().mockRejectedValue(new Error(kind === 'nip07' ? 'user rejected' : 'remote signer disconnected')), nip44Encrypt: vi.fn(), nip44Decrypt: vi.fn(), disconnect: vi.fn() }
    await expect(signAdminPlan(plan, signer)).rejects.toThrow(kind === 'nip07' ? 'user rejected' : 'disconnected')
    expect(signer.sign).toHaveBeenCalledOnce()
  })

  it('inserts only the returned signed event into the declared registry parameter', () => {
    const plan = planAdminAction(snapshot, { type: 'publish-template', template: snapshot.templates.rows[0]!, name: 'Bug', description: '' }, context)
    expect(plan.kind).toBe('mutation'); if (plan.kind !== 'mutation') return
    const event = { id: '1'.repeat(64), pubkey: coordinator, created_at: 100, kind: 30910, tags: [], content: '', sig: '2'.repeat(128) } satisfies NostrEvent
    expect(withSignedAdminEvent(plan, event)).toMatchObject({ template_event: event, expected_event_id: eventId })
  })
})

/**
 * App registrations: the one admin family whose signer the protocol names.
 *
 * A registration is repository-wide state about who may integrate, so only the
 * repository owner signs one -- and the origin allowlist it pins is checked
 * here rather than discovered at the coordinator, because "some origin is not
 * allowlisted" is a refusal nobody can act on.
 */
/**
 * The grant path is the severe instance of the same defect, and it is the one
 * with no downstream net.
 *
 * A registration payload is run through `canonicalPublishableAppRegistration`,
 * which rejects a null policy -- so that path refused, if with a message about
 * a JSON type rather than about unobserved state. A security operation is
 * canonicalized by nothing. `['a', snapshot.viewer.policy!]` therefore put a
 * literal `null` into a tag position that must hold a coordinate, and
 * `planAdminAction` returned it as `kind: 'mutation'`: a plan the confirmation
 * dialog would present and a signer would be asked to sign.
 */
describe('an administrative event may not cite a policy nobody observed', () => {
  const unobserved: AdminSnapshot = { ...snapshot, viewer: { ...snapshot.viewer, policy: null, policyEventId: null } }

  // nostrig-ifro. A principal holds at most one live grant per team, so a
  // hand-issued grant to a principal that already holds an app installation
  // does not sit beside it -- the reducer retires the installation and replaces
  // a consented, profile-narrowed authorization with an unbounded one. Nothing
  // on the grant form says so, and before the app coordinate reached this row
  // type the planner could not have known either.
  it('refuses an ordinary grant that would silently supersede an app installation', () => {
    const app = `30910:${owner}:${buildDValue('app', repository, 'helpdesk')}`
    const installed: AdminSnapshot = { ...snapshot, grants: { count: 2, rows: [
      ...snapshot.grants.rows,
      { coordinate: `30910:${coordinator}:${buildDValue('grant', team, principal)}`, team, principal, grantId: 'a'.repeat(64),
        state: 'active', roles: ['integration-bot'], repositoryScopes: [repository], methodScopes: [], expiresAt: null,
        policy, policyEventId: eventId, frontier: ['a'.repeat(64)], sourceEventId: 'b'.repeat(64), appCoordinate: app },
    ] } }
    const plan = planAdminAction(installed, { type: 'grant', team, principal, roles: ['team-member'], methodScopes: [] }, context)
    expect(plan.kind).toBe('refused')
    // The refusal names the app, because "this principal is an app" is the
    // fact the operator is missing and a bare pubkey does not carry it.
    expect(plan.kind === 'refused' && plan.reason).toContain(app)

    // It is scoped to the team the supersede would happen in, and to a live
    // installation. A refusal wider than the reducer's own rule would block
    // ordinary administration for no reason.
    const other = `30910:${owner}:${buildDValue('team', organization, 'other')}`
    const elsewhere: AdminSnapshot = { ...installed,
      teams: { count: 2, rows: [...installed.teams.rows, { ...installed.teams.rows[0]!, coordinate: other, id: 'other' }] } }
    expect(planAdminAction(elsewhere, { type: 'grant', team: other, principal, roles: ['team-member'], methodScopes: [] }, context).kind).toBe('mutation')
    const revoked: AdminSnapshot = { ...installed, grants: { count: 2, rows: installed.grants.rows.map((row) =>
      row.appCoordinate === null ? row : { ...row, state: 'revoked' as const }) } }
    expect(planAdminAction(revoked, { type: 'grant', team, principal, roles: ['team-member'], methodScopes: [] }, context).kind,
      'an uninstalled app leaves the principal grantable again').toBe('mutation')
  })

  it('refuses a grant rather than planning an event with a null policy tag', () => {
    const plan = planAdminAction(unobserved, { type: 'grant', team, principal, roles: ['admin'], methodScopes: [] }, context)
    expect(plan).toMatchObject({ kind: 'refused', reason: expect.stringContaining('signed repository policy') })
    // Stated as its own assertion because this is the property that matters:
    // nothing signable is produced. A refusal with the right words but a plan
    // attached would still hand a null tag to a signer.
    expect(plan.kind).not.toBe('mutation')
  })

  it('refuses a revocation on the same terms', () => {
    // Narrowed rather than asserted with `!`, which is the habit this whole
    // describe block exists to remove.
    const [grantRow] = snapshot.grants.rows
    if (grantRow === undefined) throw new Error('the fixture snapshot must carry a grant to revoke')
    expect(planAdminAction(unobserved, { type: 'revoke', grant: grantRow, reason: 'no longer needed' }, context))
      .toMatchObject({ kind: 'refused', reason: expect.stringContaining('signed repository policy') })
  })

  it('refuses when only the policy event id is missing, so the pair is never half-cited', () => {
    const halfObserved: AdminSnapshot = { ...snapshot, viewer: { ...snapshot.viewer, policyEventId: null } }
    expect(planAdminAction(halfObserved, { type: 'grant', team, principal, roles: ['admin'], methodScopes: [] }, context))
      .toMatchObject({ kind: 'refused', reason: expect.stringContaining('signed repository policy') })
  })
})

describe('app registration planning', () => {
  const scheme = `${'http'}s://`
  const originsRow = {
    sourceEventId: '9'.repeat(64),
    data: { schema: 'manifest.conversation-origins.v1', repository, policy, policy_event_id: eventId, origins: [`${scheme}apps.example.com`] },
  }
  const appCoordinate = `30910:${owner}:${buildDValue('app', repository, 'helpdesk')}`
  const appRow = {
    coordinate: appCoordinate, id: 'helpdesk', repository, name: 'Helpdesk Bridge',
    homepageUrl: `${scheme}apps.example.com/helpdesk`,
    redirectUriPatterns: [`${scheme}apps.example.com/callback`],
    scopeProfiles: ['comment:write', 'task:read'], contactPubkey: principal,
    action: 'register' as const, state: 'active' as const, revokedAt: null,
    originsEventId: originsRow.sourceEventId, previousEventId: null, sourceEventId: '7'.repeat(64),
  }
  const ownerSnapshot: AdminSnapshot = {
    ...snapshot,
    apps: { rows: [appRow], count: 1 },
    customerOps: { ...snapshot.customerOps, conversationOrigins: originsRow },
    viewer: { ...snapshot.viewer, level: 'owner', canManageApps: true },
  }
  const ownerContext = { ...context, signerPubkey: owner }
  const draft = {
    id: 'helpdesk2', name: 'Helpdesk Bridge', homepageUrl: `${scheme}apps.example.com/helpdesk`,
    redirectUriPatterns: [`${scheme}apps.example.com/callback`], scopeProfiles: ['task:read', 'comment:write'],
    contactPubkey: principal,
  }

  it('plans a registration as a typed app/register entity publication', () => {
    const plan = planAdminAction(ownerSnapshot, { type: 'register-app', draft }, ownerContext)
    expect(plan.kind).toBe('mutation'); if (plan.kind !== 'mutation') return
    expect(plan.cliOperation).toBe('app-register')
    expect(plan.eventParameter).toBe('app_event')
    // A root revision pins nothing: compare-and-set is meaningless against a
    // lineage that does not exist yet.
    expect(plan.expectedEventId).toBeNull()
    expect(plan.params).not.toHaveProperty('expected_event_id')
    expect(plan.unsignedEvent.kind).toBe(30910)
    expect(plan.unsignedEvent.tags).toContainEqual(['t', 'manifest:app-registration'])
    expect(plan.unsignedEvent.content).toContain('"scope_profiles":["comment:write","task:read"]')
    expect(plan.unsignedEvent.content).toContain(`"origins_event_id":"${originsRow.sourceEventId}"`)
  })

  it('revokes under compare-and-set and changes nothing else about the app', () => {
    const plan = planAdminAction(ownerSnapshot, { type: 'revoke-app', app: appRow }, ownerContext)
    expect(plan.kind).toBe('mutation'); if (plan.kind !== 'mutation') return
    expect(plan.cliOperation).toBe('app-revoke')
    expect(plan.expectedEventId).toBe(appRow.sourceEventId)
    const body = JSON.parse(plan.unsignedEvent.content) as { data: Record<string, unknown> }
    expect(body.data['action']).toBe('revoke')
    expect(body.data['revoked_at']).toBe(ownerContext.createdAt)
    // A tombstone states one fact. It may not also move the return targets or
    // widen the profiles, which would make revocation a way to publish a final
    // unreviewed registration.
    expect(body.data['redirect_uri_patterns']).toEqual(appRow.redirectUriPatterns)
    expect(body.data['scope_profiles']).toEqual(appRow.scopeProfiles)
  })

  it('plans a revision as app/update, compare-and-set against the observed revision', () => {
    // Everything except the id moves. The planner takes name, homepage,
    // redirect targets, contact key and scope profiles straight from the draft;
    // a UI that offered fewer of them would be narrowing the contract silently.
    const revised = {
      ...draft, id: 'helpdesk', name: 'Helpdesk Bridge II',
      homepageUrl: `${scheme}apps.example.com/helpdesk-v2`,
      redirectUriPatterns: [`${scheme}apps.example.com/return`],
      scopeProfiles: ['task:read'], contactPubkey: coordinator,
    }
    const plan = planAdminAction(ownerSnapshot, { type: 'update-app', app: appRow, draft: revised }, ownerContext)
    expect(plan.kind).toBe('mutation'); if (plan.kind !== 'mutation') return
    expect(plan.cliOperation).toBe('app-update')
    expect(plan.eventParameter).toBe('app_event')
    // A revision pins its predecessor: two owners revising the same observed
    // registration must not silently overwrite one another.
    expect(plan.expectedEventId).toBe(appRow.sourceEventId)
    expect(plan.params['expected_event_id']).toBe(appRow.sourceEventId)
    const body = JSON.parse(plan.unsignedEvent.content) as { data: Record<string, unknown> }
    expect(body.data['action']).toBe('update')
    expect(body.data['previous_event_id']).toBe(appRow.sourceEventId)
    expect(body.data['id']).toBe('helpdesk')
    expect(body.data['name']).toBe('Helpdesk Bridge II')
    expect(body.data['homepage_url']).toBe(`${scheme}apps.example.com/helpdesk-v2`)
    expect(body.data['redirect_uri_patterns']).toEqual([`${scheme}apps.example.com/return`])
    expect(body.data['scope_profiles']).toEqual(['task:read'])
    expect(body.data['contact_pubkey']).toBe(coordinator)
  })

  it('refuses a revision that moves the identity its installations point at', () => {
    expect(planAdminAction(ownerSnapshot, { type: 'update-app', app: appRow, draft: { ...draft, id: 'helpdesk-renamed' } }, ownerContext))
      .toEqual({ kind: 'refused', reason: 'an app registration revision may not change its identity' })
  })

  it('answers a form with the same words it would refuse the plan with', () => {
    // The form validator is the planner's own draft rules, so the sentence
    // shown at a field and the sentence a plan is refused with cannot drift.
    const wildcard = { ...draft, id: 'helpdesk', redirectUriPatterns: [`${scheme}*.example.com/callback`] }
    const refusal = appRegistrationDraftRefusal(ownerSnapshot, wildcard, appRow)
    expect(refusal).toEqual(expect.stringContaining('trailing /* wildcard'))
    expect(planAdminAction(ownerSnapshot, { type: 'update-app', app: appRow, draft: wildcard }, ownerContext))
      .toEqual({ kind: 'refused', reason: refusal })
    // And it says nothing at all about a draft signed state admits.
    expect(appRegistrationDraftRefusal(ownerSnapshot, { ...draft, id: 'helpdesk' }, appRow)).toBeNull()
    // It answers only about the DRAFT: a disconnected or wrong signer is not a
    // property of what was typed, and stays the plan's refusal to make.
    expect(planAdminAction(ownerSnapshot, { type: 'update-app', app: appRow, draft: { ...draft, id: 'helpdesk' } }, { ...ownerContext, signerPubkey: coordinator }))
      .toEqual({ kind: 'refused', reason: 'app registration signer is not repository owner' })
  })

  it('refuses a signer who is not the repository owner, in the protocol’s words', () => {
    expect(planAdminAction(ownerSnapshot, { type: 'register-app', draft }, { ...ownerContext, signerPubkey: coordinator }))
      .toEqual({ kind: 'refused', reason: 'app registration signer is not repository owner' })
  })

  it('names the origin the signed allowlist does not carry', () => {
    const wider = { ...draft, redirectUriPatterns: [`${scheme}other.example.net/callback`] }
    expect(planAdminAction(ownerSnapshot, { type: 'register-app', draft: wider }, ownerContext))
      .toEqual({ kind: 'refused', reason: `origin ${scheme}other.example.net is not in the signed conversation-origins allowlist` })
  })

  it('refuses to pin an allowlist nobody has observed', () => {
    const unpinned = { ...ownerSnapshot, customerOps: { ...ownerSnapshot.customerOps, conversationOrigins: null } }
    expect(planAdminAction(unpinned, { type: 'register-app', draft }, ownerContext))
      .toMatchObject({ kind: 'refused', reason: expect.stringContaining('conversation-origins allowlist') })
  })

  it('refuses to reclaim a live or spent app id and to revise a spent lineage', () => {
    expect(planAdminAction(ownerSnapshot, { type: 'register-app', draft: { ...draft, id: 'helpdesk' } }, ownerContext))
      .toEqual({ kind: 'refused', reason: 'that app id is already registered in this repository' })
    const spent = { ...appRow, state: 'revoked' as const, revokedAt: 1, action: 'revoke' as const }
    const spentSnapshot = { ...ownerSnapshot, apps: { rows: [spent], count: 1 } }
    expect(planAdminAction(spentSnapshot, { type: 'revoke-app', app: spent }, ownerContext))
      .toMatchObject({ kind: 'refused', reason: expect.stringContaining('already revoked') })
    expect(planAdminAction(spentSnapshot, { type: 'update-app', app: spent, draft: { ...draft, id: 'helpdesk' } }, ownerContext))
      .toMatchObject({ kind: 'refused', reason: expect.stringContaining('revoked') })
  })

  /**
   * The two nullable fields are independent, and only one of them was checked.
   *
   * `planAppRegistrationDraft` asserted `snapshot.viewer.policy!` and
   * `policyEventId!` while guarding on `customerOps.conversationOrigins` -- a
   * different field. A snapshot with an observed allowlist and an unobserved
   * policy satisfied the guard and reached the assertions, so the draft looked
   * publishable and the payload carried `policy: null`: an administrative event
   * citing no policy at all, which is the one thing every administrative event
   * exists to cite.
   *
   * Both halves are exercised because both are separately nullable: a policy
   * coordinate with no event id names a policy without saying which revision.
   */
  const unobservedPolicy = [
    ['coordinate', { policy: null, policyEventId: eventId }],
    ['event id', { policy, policyEventId: null }],
    ['pair', { policy: null, policyEventId: null }],
  ] as const

  for (const [half, viewerPolicy] of unobservedPolicy) {
    it(`refuses a registration whose policy ${half} was never observed, allowlist notwithstanding`, () => {
      const unobserved: AdminSnapshot = {
        ...ownerSnapshot,
        // Deliberately intact: this is the field the old guard checked, and
        // leaving it observed is what made the wrong guard pass.
        customerOps: { ...ownerSnapshot.customerOps, conversationOrigins: originsRow },
        viewer: { ...ownerSnapshot.viewer, ...viewerPolicy },
      }

      expect(planAdminAction(unobserved, { type: 'register-app', draft }, ownerContext))
        .toMatchObject({ kind: 'refused', reason: expect.stringContaining('signed repository policy') })

      // The revision and revocation paths build the same payload from the same
      // pair, so they refuse on the same terms rather than only the one the
      // report named.
      expect(planAdminAction(unobserved, { type: 'update-app', app: appRow, draft: { ...draft, id: 'helpdesk' } }, ownerContext))
        .toMatchObject({ kind: 'refused', reason: expect.stringContaining('signed repository policy') })
      expect(planAdminAction(unobserved, { type: 'revoke-app', app: appRow }, ownerContext))
        .toMatchObject({ kind: 'refused', reason: expect.stringContaining('signed repository policy') })

      // And the form says so at the field, in the same words, instead of
      // presenting a submit that would build that payload. This oracle never
      // passes through `planAdminAction`, so it needs its own guard.
      expect(appRegistrationDraftRefusal(unobserved, draft, null))
        .toEqual(expect.stringContaining('signed repository policy'))
    })
  }

  it('refuses a redirect pattern outside the frozen grammar', () => {
    expect(planAdminAction(ownerSnapshot, { type: 'register-app', draft: { ...draft, redirectUriPatterns: [`${scheme}*.example.com/callback`] } }, ownerContext))
      .toMatchObject({ kind: 'refused', reason: expect.stringContaining('trailing /* wildcard') })
  })
})
