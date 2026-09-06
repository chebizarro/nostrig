import { describe, expect, it, vi } from 'vitest'
import type { Signer } from '../auth/signer'
import type { AdminSnapshot } from '../entities/admin-types'
import { buildDValue } from '../protocol/coordinates'
import { canonicalTemplate } from '../tasktemplate'
import type { NostrEvent } from '../wire/nostr-event'
import { planAdminAction, signAdminPlan, withSignedAdminEvent } from './admin-planner'

const owner = 'a'.repeat(64), coordinator = 'b'.repeat(64), principal = 'c'.repeat(64), eventId = 'd'.repeat(64)
const repository = `30617:${owner}:repo`, organization = `30910:${owner}:${buildDValue('org', repository, 'org')}`, team = `30910:${owner}:${buildDValue('team', organization, 'team')}`
const policy = `30910:${owner}:${buildDValue('policy', repository, 'current')}`
const workflowCoordinate = `30910:${owner}:${buildDValue('workflow', team, 'current')}`
const template = canonicalTemplate({ schema: 'manifest.template.v1', repository, team, template_id: 'bug', variant: 'issue', policy, policy_event_id: eventId, name: 'Bug', issue: { title_pattern: 'Bug' } })
const snapshot: AdminSnapshot = {
  generationId: 'g', repository,
  organizations: { rows: [{ coordinate: organization, id: 'org', displayName: 'Org', visibility: 'private', sourceEventId: eventId }], count: 1 },
  teams: { rows: [{ coordinate: team, organization, parent: null, id: 'team', displayName: 'Team', visibility: 'public', sourceEventId: eventId }], count: 1 },
  grants: { rows: [{ coordinate: `30910:${coordinator}:${buildDValue('grant', team, coordinator)}`, team, principal: coordinator, grantId: 'e'.repeat(64), state: 'active', roles: ['admin'], repositoryScopes: [repository], methodScopes: [], expiresAt: null, policy, policyEventId: eventId, frontier: ['e'.repeat(64)], sourceEventId: 'f'.repeat(64) }], count: 1 },
  workflows: { rows: [{ coordinate: workflowCoordinate, scope: team, repository, team, policy, policyEventId: eventId, sourceEventId: eventId, initialStateId: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted', disabled: false }], data: { schema: 'manifest.workflow-configuration.v1', repository, team, policy, policy_event_id: eventId, initial_state_id: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted' }], priorities: [0,1,2,3,4].map((value) => ({ value, name: `P${value}` })) } }], count: 1 },
  templates: { rows: [{ coordinate: `30910:${owner}:${buildDValue('template', team, 'bug')}`, scope: team, sourceEventId: eventId, template }], count: 1 },
  customerOps: { routingRules: null, slaPolicy: null, conversationOrigins: null },
  identity: { authority: null, bindings: { rows: [], count: 0 } },
  viewer: { level: 'grant', canGrant: true, canRevoke: true, canPublishWorkflow: true, canPublishTemplate: true, canConfigureCustomerOps: true, canViewIdentity: false, grantId: 'e'.repeat(64), policy, policyEventId: eventId, coordinator, evidenceEventIds: [eventId], complete: true, reason: null },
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
