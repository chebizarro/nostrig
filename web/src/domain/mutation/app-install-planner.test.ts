import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { AdminSnapshot, AppRegistrationAdminRow } from '../entities/admin-types'
import { buildDValue } from '../protocol/coordinates'
import {
  CONSENT_TTL_SECONDS, appInstallReturnUrl, planAppInstall, scopeProfileRefusal, type AppInstallRequest,
} from './app-install-planner'

/**
 * The browser's half of a delegated installation, held to two things it must
 * never get wrong.
 *
 * First, REFUSE-BEFORE-MINT. A return URL the app never declared has to produce
 * no state token at all: a token that exists is a token that can be logged or
 * handed to the wrong service, and "we checked afterwards" is not a check.
 *
 * Second, the WORDS. A scope-exceeding install is refused in the coordinator's
 * own sentence, taken from the certified corpus rather than retyped here. A
 * browser that invented its own phrasing would tell a user something no
 * operator could find in any log.
 */
const owner = 'a'.repeat(64)
// The installing principal, matching the Go corpus vector exactly so the token
// this planner derives can be compared to the one Go derived.
const installer = 'c'.repeat(64)
const target = 'd'.repeat(64)
const repository = `30617:${owner}:manifest`
const organization = `30910:${owner}:${buildDValue('org', repository, 'cascadia')}`
const team = `30910:${owner}:${buildDValue('team', organization, 'fleet')}`
const appCoordinate = `30910:${owner}:${buildDValue('app', repository, 'helpdesk')}`
const revision = 'b'.repeat(64)
const scheme = `${'http'}s://`
const callback = `${scheme}apps.example.com/callback`

const corpus = JSON.parse(readFileSync(join(
  resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', '..', '..'),
  'internal', 'protocol', 'testdata/web/v1/app-install-challenge.json',
), 'utf8')) as {
  states: { name: string; state?: { state_token: string } }[]
  scope_messages: { profile: string; exceeding: string[]; message: string }[]
}

const app: AppRegistrationAdminRow = {
  coordinate: appCoordinate, id: 'helpdesk', repository, name: 'Helpdesk Bridge',
  homepageUrl: `${scheme}apps.example.com/helpdesk`,
  redirectUriPatterns: [callback, `${scheme}apps.example.com/hooks/*`],
  scopeProfiles: ['comment:write', 'task:read'], contactPubkey: '5'.repeat(64),
  action: 'register', state: 'active', revokedAt: null, originsEventId: '9'.repeat(64),
  previousEventId: null, sourceEventId: revision,
}

const snapshot: AdminSnapshot = {
  generationId: 'g', repository,
  organizations: { rows: [{ coordinate: organization, id: 'cascadia', displayName: 'Cascadia', visibility: 'public', sourceEventId: '1'.repeat(64) }], count: 1 },
  teams: { rows: [{ coordinate: team, organization, parent: null, id: 'fleet', displayName: 'Fleet', visibility: 'public', sourceEventId: '2'.repeat(64) }], count: 1 },
  grants: { rows: [], count: 0 },
  workflows: { rows: [], count: 0 },
  templates: { rows: [], count: 0 },
  apps: { rows: [app], count: 1 },
  customerOps: { routingRules: null, slaPolicy: null, conversationOrigins: null },
  identity: { authority: null, bindings: { rows: [], count: 0 } },
  viewer: {
    level: 'owner', canGrant: true, canRevoke: true, canPublishWorkflow: true, canPublishTemplate: true,
    canConfigureCustomerOps: true, canManageApps: true, canViewIdentity: true, grantId: null,
    methodScopes: null, policy: `30910:${owner}:${buildDValue('policy', repository, 'current')}`,
    policyEventId: '3'.repeat(64), coordinator: owner, evidenceEventIds: ['3'.repeat(64)],
    complete: true, reason: null,
  },
  evidence: { coverage: 'complete', offline: false, reasons: [], relays: ['wss://relay'], relaysAnswering: ['wss://relay'], filterDigests: ['f'], lastSuccessAt: 1, highWaterCreatedAt: 1 },
}

const request: AppInstallRequest = {
  app, team, targetPubkey: target, scopeProfiles: ['task:read', 'comment:write'], redirectUri: callback,
}
const context = { online: true, signerPubkey: installer, createdAt: 1700000000, nonce: 'e'.repeat(64), ttlSeconds: 180 }

describe('delegated app installation planning', () => {
  it('plans one consent challenge bound to the admitted return URL', () => {
    const plan = planAppInstall(snapshot, request, context)
    expect(plan.kind).toBe('consent')
    if (plan.kind !== 'consent') return
    expect(plan.challenge.scope_profiles).toEqual(['comment:write', 'task:read'])
    expect(plan.challenge.installer_pubkey).toBe(installer)
    expect(plan.challenge.app_event_id).toBe(revision)
    expect(plan.challenge.expires_at - plan.challenge.issued_at).toBe(180)
    expect(plan.unsignedEvent.kind).toBe(27235)
    expect(plan.state.redirect_uri).toBe(callback)
    // Every method this installation would admit, so a consent screen can name
    // them rather than showing a profile label and hoping.
    expect(plan.admittedMethods).toEqual(['task/comment-add', 'task/get', 'task/graph', 'task/history', 'task/list', 'task/note-add', 'task/search'])
  })

  it('derives the token the Go corpus derives for the same consent', () => {
    const derived = corpus.states.find((vector) => vector.name === 'derived')?.state?.state_token
    const plan = planAppInstall(snapshot, request, { ...context, ttlSeconds: 180 })
    expect(plan.kind).toBe('consent')
    if (plan.kind !== 'consent') return
    // The corpus vector is the same challenge in every field, so the token must
    // be the same value -- this is the certified port reached through the
    // planner rather than directly.
    expect(plan.state.state_token).toBe(derived)
  })

  it('mints nothing for a return URL the registration never declared', () => {
    const plan = planAppInstall(snapshot, { ...request, redirectUri: `${scheme}evil.example.com/callback` }, context)
    expect(plan).toEqual({
      kind: 'refused',
      reason: `redirect_uri "${scheme}evil.example.com/callback" is not admitted by the app registration's redirect patterns`,
    })
  })

  it('refuses a scope-exceeding install in the coordinator’s exact words', () => {
    const vector = corpus.scope_messages.find((entry) => entry.profile === 'task:read' && entry.exceeding.length === 1)!
    // The installer holds a grant narrowed to everything task:read admits
    // EXCEPT one method, which is exactly the shape the corpus records.
    const narrowed = ['task/get', 'task/graph', 'task/history', 'task/list', 'task/comment-add', 'task/note-add']
    const plan = planAppInstall(
      { ...snapshot, viewer: { ...snapshot.viewer, level: 'grant', methodScopes: narrowed } },
      request, context,
    )
    expect(plan).toEqual({ kind: 'refused', reason: vector.message })
  })

  it('passes an unnarrowed authority through rather than admitting it here', () => {
    // No active grant narrows by method, so this client has nothing to decide
    // with: the coordinator's role gate is not reproduced in the browser.
    expect(scopeProfileRefusal(['task:read'], null)).toBeNull()
    expect(scopeProfileRefusal(['task:delete'], null)).toContain('is not one of')
  })

  it('refuses what the app never registered and what it can no longer honour', () => {
    expect(planAppInstall(snapshot, { ...request, scopeProfiles: ['project:write'] }, context))
      .toEqual({ kind: 'refused', reason: 'scope profile "project:write" is not one the app registration declares' })
    const revoked: AppRegistrationAdminRow = { ...app, state: 'revoked', revokedAt: 1700000000, action: 'revoke' }
    expect(planAppInstall({ ...snapshot, apps: { rows: [revoked], count: 1 } }, { ...request, app: revoked }, context))
      .toEqual({ kind: 'refused', reason: 'the app registration is revoked and admits no installation' })
  })

  it('refuses installing an app onto the installer’s own identity', () => {
    expect(planAppInstall(snapshot, { ...request, targetPubkey: installer }, context))
      .toEqual({ kind: 'refused', reason: 'target_pubkey must differ from installer_pubkey' })
  })

  it('refuses a consent longer-lived than the narrowed redirect ceiling', () => {
    const plan = planAppInstall(snapshot, request, { ...context, ttlSeconds: CONSENT_TTL_SECONDS + 1 })
    expect(plan).toEqual({
      kind: 'refused',
      reason: `a redirect-flow consent challenge ttl must not exceed ${CONSENT_TTL_SECONDS} seconds, got ${CONSENT_TTL_SECONDS + 1}`,
    })
  })

  it('refuses offline, unauthorized, and unproven', () => {
    expect(planAppInstall(snapshot, request, { ...context, online: false }).kind).toBe('refused')
    expect(planAppInstall(snapshot, request, { ...context, signerPubkey: null }))
      .toEqual({ kind: 'refused', reason: 'connect a signer before acting' })
    expect(planAppInstall({ ...snapshot, viewer: { ...snapshot.viewer, canManageApps: false } }, request, context))
      .toEqual({ kind: 'refused', reason: 'this identity is not authorized to install applications' })
    expect(planAppInstall(
      { ...snapshot, evidence: { ...snapshot.evidence, coverage: 'bounded_incomplete' } }, request, context,
    )).toEqual({ kind: 'refused', reason: 'complete signed policy and entity evidence is required before signing' })
  })

  it('carries correlation data in the query and never in the token’s preimage', () => {
    const plan = planAppInstall(snapshot, request, context)
    expect(plan.kind).toBe('consent')
    if (plan.kind !== 'consent') return
    const url = appInstallReturnUrl(plan, { id: '7'.repeat(64) } as never)
    expect(url).toBe(`${callback}?state=${plan.state.state_token}&challenge=${'7'.repeat(64)}`)
    // The token is bound to the BARE canonical return URL, which is what lets
    // the query carry per-installation data without two spellings of one URL
    // deriving two different tokens.
    expect(plan.state.redirect_uri).not.toContain('?')
  })
})
