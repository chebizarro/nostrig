import type { Signer, UnsignedEvent } from '../auth/signer'
import type { AdminRole, AdminSnapshot, AppRegistrationAdminRow, GrantAdminRow, TemplateAdminRow, WorkflowAdminRow } from '../entities/admin-types'
import {
  appRegistrationEntityData, canonicalPublishableAppRegistration, firstUnallowlistedOrigin,
  type AppRegistrationV1,
} from '../entities/app-registration'
import { buildDValue, isLowerHex, isTeamPolicyIdentifier, teamAnchorRepository } from '../protocol/coordinates'
import { canonicalTemplate, decodeWorkflowConfiguration, type TemplateV1 } from '../tasktemplate'
import { validateConversationOriginsData, validateRoutingRulesData, validateSLAPolicyData } from '../entities/customer-entities'
import { encodeGoJson } from '../wire/canonical-json'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonValue } from '../wire/types'
import { descriptorFor, MUTATIONS } from './registry'

const GRANTABLE = new Set<AdminRole>([
  'admin', 'operator', 'maintainer', 'dispatcher', 'worker', 'reviewer', 'read-only',
  'organization-admin', 'team-lead', 'team-member', 'team-guest', 'triager',
  'integration-bot', 'notification-worker',
])
const STATUS = new Set(['triage', 'backlog', 'unstarted', 'started', 'completed', 'canceled'])

export type AdminAction =
  | { readonly type: 'grant'; readonly team: string; readonly principal: string; readonly roles: readonly AdminRole[]; readonly methodScopes: readonly string[] }
  | { readonly type: 'revoke'; readonly grant: GrantAdminRow; readonly reason?: string }
  | { readonly type: 'publish-workflow'; readonly workflow: WorkflowAdminRow; readonly stateNames: Readonly<Record<string, string>> }
  | { readonly type: 'publish-template'; readonly template: TemplateAdminRow; readonly name: string; readonly description?: string }
  | { readonly type: 'set-routing-rules'; readonly data: Readonly<Record<string, unknown>>; readonly expectedEventId: string | null }
  | { readonly type: 'set-sla-policy'; readonly data: Readonly<Record<string, unknown>>; readonly expectedEventId: string | null }
  | { readonly type: 'set-conversation-origins'; readonly data: Readonly<Record<string, unknown>>; readonly expectedEventId: string | null }
  | { readonly type: 'register-app'; readonly draft: AppRegistrationDraft }
  | { readonly type: 'update-app'; readonly app: AppRegistrationAdminRow; readonly draft: AppRegistrationDraft }
  | { readonly type: 'revoke-app'; readonly app: AppRegistrationAdminRow }

/** What an operator actually fills in; everything else is read from signed state. */
export interface AppRegistrationDraft {
  readonly id: string
  readonly name: string
  readonly homepageUrl: string
  readonly redirectUriPatterns: readonly string[]
  readonly scopeProfiles: readonly string[]
  readonly contactPubkey: string
}

export interface AdminPlanningContext {
  readonly online: boolean
  readonly signerPubkey: string | null
  readonly configuredCoordinator: string
  readonly createdAt: number
}

export type AdminPlan =
  | { readonly kind: 'refused'; readonly reason: string }
  | {
      readonly kind: 'mutation'
      readonly cliOperation: 'grant-issue' | 'grant-revoke' | 'workflow-publish' | 'template-publish' | 'routing-rules-set' | 'sla-policy-set' | 'conversation-origins-set' | 'app-register' | 'app-update' | 'app-revoke'
      readonly unsignedEvent: UnsignedEvent
      readonly params: Readonly<Record<string, JsonValue>>
      readonly eventParameter: 'security_event' | 'workflow_event' | 'template_event' | 'routing_rules_event' | 'sla_policy_event' | 'origins_event' | 'app_event'
      readonly expectedEventId: string | null
    }

const refuse = (reason: string): AdminPlan => ({ kind: 'refused', reason })

/**
 * The signed policy this snapshot's administrative events must cite, or the
 * refusal for not having observed one.
 *
 * Every administrative payload names the policy it was authorized under, so a
 * planner that cannot name one has nothing publishable to build. Both halves
 * are checked because both are independently nullable and the pair is what gets
 * cited: a coordinate with no event id identifies a policy without saying which
 * revision of it, which is not a citation.
 *
 * This returns the narrowed pair rather than a boolean so that callers use the
 * values it proved non-null. A `snapshot.viewer.policy!` at the payload site
 * would be a claim TypeScript is obliged to believe and nothing is obliged to
 * establish -- which is exactly how these assertions came to sit behind a guard
 * on `conversationOrigins`, a different field entirely (nostrig-mr4e).
 */
function observedPolicy(
  snapshot: AdminSnapshot,
): { readonly policy: string; readonly policyEventId: string } | { readonly refusal: string } {
  const { policy, policyEventId } = snapshot.viewer
  if (policy === null || policyEventId === null) {
    return { refusal: 'a signed repository policy must be observed before an administrative event can cite one' }
  }
  return { policy, policyEventId }
}
function required(value: string, name: string): string {
  const normalized = value.trim()
  if (normalized.length === 0) throw new Error(`${name} is required`)
  return normalized
}
function sortedUnique(values: readonly string[]): string[] {
  return [...new Set(values)].sort()
}
function allowed(snapshot: AdminSnapshot, action: AdminAction['type']): boolean {
  if (action === 'grant') return snapshot.viewer.canGrant
  if (action === 'revoke') return snapshot.viewer.canRevoke
  if (action === 'publish-workflow') return snapshot.viewer.canPublishWorkflow
  if (action === 'set-routing-rules' || action === 'set-sla-policy' || action === 'set-conversation-origins') return snapshot.viewer.canConfigureCustomerOps
  if (action === 'register-app' || action === 'update-app' || action === 'revoke-app') return snapshot.viewer.canManageApps
  return snapshot.viewer.canPublishTemplate
}

/** Plans only registry-backed administration against the exact Worker-qualified cut. */
export function planAdminAction(snapshot: AdminSnapshot, action: AdminAction, context: AdminPlanningContext): AdminPlan {
  if (!context.online) return refuse('administrative publication is online-only')
  if (!snapshot.viewer.complete || snapshot.evidence.coverage !== 'complete') return refuse('complete signed policy and entity evidence is required before signing')
  if (context.signerPubkey === null) return refuse('connect a signer before acting')
  if (!allowed(snapshot, action.type)) return refuse('this identity is not authorized for that administrative action')
  if (snapshot.viewer.coordinator === null || context.configuredCoordinator !== snapshot.viewer.coordinator) return refuse('the configured coordinator does not match signed repository policy')

  try {
    if (action.type === 'grant' || action.type === 'revoke') {
      if (context.signerPubkey !== snapshot.viewer.coordinator) return refuse('grant and revocation events must be signed by the coordination epoch authority')
      const team = action.type === 'grant' ? action.team : action.grant.team
      const teamRow = snapshot.teams.rows.find((row) => row.coordinate === team)
      if (teamAnchorRepository(team) !== snapshot.repository || teamRow === undefined) return refuse('the team is not in this repository snapshot')
      if (teamRow.visibility === 'private') return refuse('private-team membership changes require the grouped CLI epoch-rotation workflow')
      const parents = sortedUnique(snapshot.grants.rows.filter((row) => row.team === team).flatMap((row) => row.frontier))
      let value: Record<string, unknown>
      let op: 'security/grant' | 'security/revoke'
      let cliOperation: 'grant-issue' | 'grant-revoke'
      if (action.type === 'grant') {
        if (!isLowerHex(action.principal, 32)) return refuse('principal must be a lowercase public key')
        // A principal holds at most one live grant per team: the reducer
        // retires the previous one when a new one is issued. So issuing an
        // ordinary grant to a principal that already holds an app installation
        // does not sit beside the installation -- it SUPERSEDES it, replacing a
        // consented, app-bound, profile-narrowed authorization with an
        // unbounded hand-issued one, and the installer's consent is discarded
        // without anyone being asked.
        //
        // Refusing is not a policy this client invents; it is a refusal to
        // perform a destructive act whose destructiveness is invisible on the
        // form. The uninstall path stays open: revoke the installation first,
        // and this same action then succeeds.
        const installation = snapshot.grants.rows.find((row) =>
          row.team === team && row.principal === action.principal && row.state === 'active' && row.appCoordinate !== null)
        if (installation !== undefined) {
          return refuse(`this principal holds the installation of ${installation.appCoordinate} in this team; issuing an ordinary grant would supersede it and discard the installer's consent, so revoke the installation first`)
        }
        const roles = sortedUnique(action.roles)
        if (roles.length === 0 || !roles.every((role) => GRANTABLE.has(role as AdminRole))) return refuse('select only grantable protocol roles')
        const methodScopes = sortedUnique(action.methodScopes.map((method) => method.trim()))
        if (methodScopes.some((method) => !MUTATIONS.some((descriptor) => descriptor.method === method))) return refuse('method scopes must name an exported registry method')
        value = {
          schema: 'manifest.security-grant.v1', team, principal: action.principal, roles,
          repository_scopes: [snapshot.repository], ...(methodScopes.length ? { method_scopes: methodScopes } : {}),
        }
        op = 'security/grant'; cliOperation = 'grant-issue'
      } else {
        if (!snapshot.grants.rows.some((row) => row.coordinate === action.grant.coordinate && row.sourceEventId === action.grant.sourceEventId && row.grantId === action.grant.grantId)) return refuse('the grant revision is not in this snapshot')
        if (action.grant.state !== 'active') return refuse('only an active grant can be revoked')
        const reason = action.reason?.trim() ?? ''
        if (new TextEncoder().encode(reason).length > 512) return refuse('revocation reason exceeds 512 bytes')
        value = { schema: 'manifest.security-revoke.v1', team, grant_id: action.grant.grantId, ...(reason ? { reason } : {}) }
        op = 'security/revoke'; cliOperation = 'grant-revoke'
      }
      const observed = observedPolicy(snapshot)
      if ('refusal' in observed) return refuse(observed.refusal)
      const operation = {
        schema: 'manifest.operation.v1', domain: 'security', op, repository: snapshot.repository,
        targets: [team], policy: observed.policy, policy_event_id: observed.policyEventId,
        ...(parents.length ? { parents } : {}), ...(snapshot.viewer.grantId ? { grant: snapshot.viewer.grantId } : {}), value,
      }
      const unsignedEvent: UnsignedEvent = {
        kind: 1900, created_at: context.createdAt,
        tags: [['s', 'manifest.operation.v1'], ['t', 'manifest:security'], ['o', op], ['a', snapshot.repository], ['a', observed.policy], ['a', team]],
        content: encodeGoJson(operation as never),
      }
      descriptorFor(cliOperation)
      return { kind: 'mutation', cliOperation, unsignedEvent, eventParameter: 'security_event', expectedEventId: null, params: { repo_addr: snapshot.repository, team, security_event: null } }
    }

    if (action.type === 'set-routing-rules' || action.type === 'set-sla-policy' || action.type === 'set-conversation-origins') {
      const encoded = encodeGoJson(action.data as never)
      const current = action.type === 'set-routing-rules' ? snapshot.customerOps.routingRules : action.type === 'set-sla-policy' ? snapshot.customerOps.slaPolicy : snapshot.customerOps.conversationOrigins
      if ((current?.sourceEventId ?? null) !== action.expectedEventId) return refuse('the configuration moved; refresh before publishing')
      // The same certified validators the ingest side runs decide here whether
      // this table is publishable at all, with the coordinator's exact words.
      if (action.type === 'set-routing-rules') {
        validateRoutingRulesData(encoded, snapshot.repository)
        return entityPlan(snapshot, 'routing-rules-set', 'routing_rules_event', 'routing-rules', 'routing-rules', snapshot.repository, 'current', action.expectedEventId ?? '', action.data, context.createdAt)
      }
      if (action.type === 'set-sla-policy') {
        validateSLAPolicyData(encoded, snapshot.repository)
        return entityPlan(snapshot, 'sla-policy-set', 'sla_policy_event', 'sla-policy', 'sla-policy', snapshot.repository, 'current', action.expectedEventId ?? '', action.data, context.createdAt)
      }
      validateConversationOriginsData(encoded, snapshot.repository)
      const owner = snapshot.repository.split(':')[1] ?? ''
      if (context.signerPubkey !== owner) return refuse('the origin allowlist is repository-owner signed')
      return entityPlan(snapshot, 'conversation-origins-set', 'origins_event', 'conversation-origins', 'conversation-origins', snapshot.repository, 'current', action.expectedEventId ?? '', action.data, context.createdAt)
    }

    if (action.type === 'register-app' || action.type === 'update-app' || action.type === 'revoke-app') {
      return planAppRegistration(snapshot, action, context)
    }

    if (action.type === 'publish-workflow') {
      const row = action.workflow
      if (!snapshot.workflows.rows.some((candidate) => candidate.coordinate === row.coordinate && candidate.sourceEventId === row.sourceEventId)) return refuse('the workflow revision is not in this snapshot')
      if (row.repository !== snapshot.repository || (row.team !== null && teamAnchorRepository(row.team) !== snapshot.repository)) return refuse('the workflow belongs to another repository or team')
      const states = row.states.map((state) => ({ ...state, name: required(action.stateNames[state.id] ?? state.name, `state ${state.id} name`), ...(state.disabled ? { disabled: true } : {}) })).sort((a, b) => a.id.localeCompare(b.id))
      const stateNames = states.map((state) => state.name.toLowerCase())
      if (states.length === 0 || new Set(states.map((state) => state.id)).size !== states.length || new Set(stateNames).size !== stateNames.length || states.some((state) => !isTeamPolicyIdentifier(state.id) || !STATUS.has(state.category) || new TextEncoder().encode(state.name).length > 128)) return refuse('workflow states are invalid')
      if (!states.some((state) => state.id === row.initialStateId && !state.disabled)) return refuse('the initial workflow state must exist and remain enabled')
      const priorities = Array.isArray(row.data['priorities']) ? row.data['priorities'] : []
      if (priorities.length !== 5 || priorities.some((value, index) => typeof value !== 'object' || value === null || Array.isArray(value) || (value as Record<string, unknown>)['value'] !== index)) return refuse('workflow priorities must cover P0-P4')
      const data = decodeWorkflowConfiguration({ ...row.data, previous_event_id: row.sourceEventId, states }, 'workflow')
      return entityPlan(snapshot, 'workflow-publish', 'workflow_event', 'workflow-configuration', 'workflow', row.scope, 'current', row.sourceEventId, data as unknown as Record<string, unknown>, context.createdAt)
    }

    const row = action.template
    if (!snapshot.templates.rows.some((candidate) => candidate.coordinate === row.coordinate && candidate.sourceEventId === row.sourceEventId)) return refuse('the template revision is not in this snapshot')
    if (row.template.repository !== snapshot.repository || (row.template.team ?? snapshot.repository) !== row.scope) return refuse('the template belongs to another repository or team')
    const candidate: TemplateV1 = {
      ...row.template, previous_event_id: row.sourceEventId, name: required(action.name, 'template name'),
      ...(action.description?.trim() ? { description: action.description.trim() } : { description: undefined }),
    }
    const data = canonicalTemplate(candidate)
    return entityPlan(snapshot, 'template-publish', 'template_event', 'template', 'template', row.scope, data.template_id, row.sourceEventId, data as unknown as Record<string, unknown>, context.createdAt)
  } catch (error) {
    return refuse((error as Error).message)
  }
}

/**
 * Plans one app-registration revision.
 *
 * Three things this refuses locally rather than letting a relay carry them:
 *
 *   - a signer who is not the repository owner. An app registration is
 *     repository-wide state about who may integrate, so the protocol admits one
 *     signer and this says so in the protocol's own words.
 *   - a registration committing to an origin the signed allowlist does not
 *     carry, naming the origin. "Some origin is not allowlisted" is a refusal
 *     nobody can act on.
 *   - a redirect pattern or scope profile outside the frozen grammar, through
 *     the certified port -- so what this client will publish is exactly what the
 *     certified admission check would later admit.
 *
 * A revocation deliberately carries its predecessor's payload UNCHANGED apart
 * from the tombstone. Letting it also move the redirect targets or widen the
 * profiles would make revocation a way to publish a final unreviewed
 * registration.
 */
function planAppRegistration(
  snapshot: AdminSnapshot,
  action: Extract<AdminAction, { type: 'register-app' | 'update-app' | 'revoke-app' }>,
  context: AdminPlanningContext,
): AdminPlan {
  const owner = snapshot.repository.split(':')[1] ?? ''
  if (context.signerPubkey !== owner) return refuse('app registration signer is not repository owner')
  const origins = snapshot.customerOps.conversationOrigins
  if (origins === null) {
    return refuse('a signed conversation-origins allowlist must be observed before an app registration can pin one')
  }
  const observed = observedPolicy(snapshot)
  if ('refusal' in observed) return refuse(observed.refusal)
  const allowlist = Array.isArray(origins.data['origins']) ? origins.data['origins'] as string[] : []

  let canonical: AppRegistrationV1
  let cliOperation: 'app-register' | 'app-update' | 'app-revoke'
  let expectedEventId: string
  if (action.type === 'revoke-app') {
    const current = snapshot.apps.rows.find((row) => row.coordinate === action.app.coordinate && row.sourceEventId === action.app.sourceEventId)
    if (current === undefined) return refuse('the app registration revision is not in this snapshot')
    if (current.state === 'revoked') return refuse('the app registration is already revoked and accepts no further revisions')
    const payload: AppRegistrationV1 = {
      schema: 'manifest.app-registration.v1', id: current.id, app_coordinate: current.coordinate,
      repository: snapshot.repository, policy: observed.policy, policy_event_id: observed.policyEventId,
      previous_event_id: current.sourceEventId, action: 'revoke', name: current.name,
      homepage_url: current.homepageUrl, redirect_uri_patterns: current.redirectUriPatterns,
      contact_pubkey: current.contactPubkey, scope_profiles: current.scopeProfiles,
      origins_event_id: current.originsEventId, revoked_at: context.createdAt,
    }
    canonical = canonicalPublishableAppRegistration(payload)
    const unallowlisted = firstUnallowlistedOrigin(allowlist, canonical)
    if (unallowlisted !== null) {
      return refuse(`origin ${unallowlisted} is not in the signed conversation-origins allowlist`)
    }
    cliOperation = 'app-revoke'
    expectedEventId = current.sourceEventId
  } else {
    const outcome = planAppRegistrationDraft(snapshot, action.draft, action.type === 'update-app' ? action.app : null)
    if ('refusal' in outcome) return refuse(outcome.refusal)
    canonical = outcome.canonical
    cliOperation = outcome.previous === null ? 'app-register' : 'app-update'
    expectedEventId = outcome.previous?.sourceEventId ?? ''
  }

  descriptorFor(cliOperation)
  const content = {
    schema: 'manifest.collaboration-entity.v1', type: 'app-registration',
    scope: canonical.repository, id: canonical.id, data: appRegistrationEntityData(canonical),
  }
  const unsignedEvent: UnsignedEvent = {
    kind: 30910, created_at: context.createdAt,
    tags: [
      ['s', 'manifest.collaboration-entity.v1'],
      ['d', buildDValue('app', canonical.repository, canonical.id)],
      ['t', 'manifest:app-registration'],
      ['a', canonical.repository],
    ],
    content: encodeGoJson(content as never),
  }
  return {
    kind: 'mutation', cliOperation, unsignedEvent, eventParameter: 'app_event',
    expectedEventId: expectedEventId === '' ? null : expectedEventId,
    params: {
      repo_addr: snapshot.repository, app_event: null,
      ...(expectedEventId === '' ? {} : { expected_event_id: expectedEventId }),
    },
  }
}

type AppRegistrationDraftOutcome =
  | { readonly refusal: string }
  | { readonly canonical: AppRegistrationV1; readonly previous: AppRegistrationAdminRow | null }

/**
 * Everything about a drafted registration that signed state alone decides.
 *
 * It is separated from the plan because a form needs the answer BEFORE there is
 * anything to sign: an operator who has to open a confirmation dialog to be told
 * their redirect pattern is outside the grammar has been told too late. The
 * planner delegates to it rather than repeating it, so the words a field shows
 * are the words the plan would refuse with, and the two cannot drift into
 * disagreeing about what is publishable.
 *
 * `previous` null means a registration; a row means a revision of it. The
 * identity check is the load-bearing one: an app's id is what its installations
 * point at, so a revision may move every other field and never that one.
 */
function planAppRegistrationDraft(
  snapshot: AdminSnapshot,
  draft: AppRegistrationDraft,
  app: AppRegistrationAdminRow | null,
): AppRegistrationDraftOutcome {
  const owner = snapshot.repository.split(':')[1] ?? ''
  const origins = snapshot.customerOps.conversationOrigins
  if (origins === null) {
    return { refusal: 'a signed conversation-origins allowlist must be observed before an app registration can pin one' }
  }
  // Checked here, next to the other snapshot-level precondition, because it is
  // a fact about what has been observed rather than about what was typed -- and
  // because this function is also the form's refusal oracle
  // (`appRegistrationDraftRefusal`), which never passes through
  // `planAdminAction` and so inherits no guard from it.
  const observed = observedPolicy(snapshot)
  if ('refusal' in observed) return observed
  const allowlist = Array.isArray(origins.data['origins']) ? origins.data['origins'] as string[] : []
  if (!isTeamPolicyIdentifier(draft.id)) return { refusal: 'app id must be a canonical lowercase identifier' }
  if (!isLowerHex(draft.contactPubkey, 32)) return { refusal: 'contact_pubkey must be a lowercase public key' }
  let previous: AppRegistrationAdminRow | null = null
  if (app !== null) {
    previous = snapshot.apps.rows.find((row) => row.coordinate === app.coordinate && row.sourceEventId === app.sourceEventId) ?? null
    if (previous === null) return { refusal: 'the app registration revision is not in this snapshot' }
    if (previous.state === 'revoked') return { refusal: 'the app registration is revoked and accepts no further revisions' }
    if (previous.id !== draft.id) return { refusal: 'an app registration revision may not change its identity' }
  } else if (snapshot.apps.rows.some((row) => row.id === draft.id)) {
    // A spent or live id is claimed. Re-registering one would create a new
    // app that inherits the old one's installations.
    return { refusal: 'that app id is already registered in this repository' }
  }
  const payload: AppRegistrationV1 = {
    schema: 'manifest.app-registration.v1', id: draft.id,
    app_coordinate: `30910:${owner}:${buildDValue('app', snapshot.repository, draft.id)}`,
    repository: snapshot.repository, policy: observed.policy, policy_event_id: observed.policyEventId,
    ...(previous === null ? {} : { previous_event_id: previous.sourceEventId }),
    action: previous === null ? 'register' : 'update', name: draft.name.trim(),
    homepage_url: draft.homepageUrl.trim(),
    redirect_uri_patterns: draft.redirectUriPatterns.map((pattern) => pattern.trim()).filter((pattern) => pattern.length !== 0),
    contact_pubkey: draft.contactPubkey, scope_profiles: sortedUnique(draft.scopeProfiles),
    origins_event_id: origins.sourceEventId,
  }
  let canonical: AppRegistrationV1
  try {
    canonical = canonicalPublishableAppRegistration(payload)
  } catch (error) {
    return { refusal: (error as Error).message }
  }
  const unallowlisted = firstUnallowlistedOrigin(allowlist, canonical)
  if (unallowlisted !== null) {
    return { refusal: `origin ${unallowlisted} is not in the signed conversation-origins allowlist` }
  }
  return { canonical, previous }
}

/**
 * The exact words this draft would be refused with, or null when it is
 * publishable as far as signed state can tell.
 *
 * This is what a form calls. It deliberately answers only about the DRAFT: it
 * cannot know whether a signer is connected, whether that signer is the
 * repository owner, or whether the configured coordinator still matches policy,
 * because none of those are properties of what was typed. Those refusals stay
 * with the plan, where the context that decides them lives.
 */
export function appRegistrationDraftRefusal(
  snapshot: AdminSnapshot,
  draft: AppRegistrationDraft,
  app: AppRegistrationAdminRow | null,
): string | null {
  const outcome = planAppRegistrationDraft(snapshot, draft, app)
  return 'refusal' in outcome ? outcome.refusal : null
}

function entityPlan(
  snapshot: AdminSnapshot,
  cliOperation: 'workflow-publish' | 'template-publish' | 'routing-rules-set' | 'sla-policy-set' | 'conversation-origins-set',
  eventParameter: 'workflow_event' | 'template_event' | 'routing_rules_event' | 'sla_policy_event' | 'origins_event',
  entityType: 'workflow-configuration' | 'template' | 'routing-rules' | 'sla-policy' | 'conversation-origins',
  namespace: 'workflow' | 'template' | 'routing-rules' | 'sla-policy' | 'conversation-origins',
  scope: string, id: string, expectedEventId: string, data: Readonly<Record<string, unknown>>, createdAt: number,
): AdminPlan {
  descriptorFor(cliOperation)
  const content = { schema: 'manifest.collaboration-entity.v1', type: entityType, scope, id, data }
  const unsignedEvent: UnsignedEvent = {
    kind: 30910, created_at: createdAt,
    tags: [['s', 'manifest.collaboration-entity.v1'], ['d', buildDValue(namespace, scope, id)], ['t', `manifest:${entityType}`], ['a', scope]],
    content: encodeGoJson(content as never),
  }
  return {
    kind: 'mutation', cliOperation, unsignedEvent, eventParameter, expectedEventId: expectedEventId === '' ? null : expectedEventId,
    params: {
      repo_addr: snapshot.repository, [eventParameter]: null,
      ...(expectedEventId === '' ? {} : { expected_event_id: expectedEventId }),
    },
  }
}

export function withSignedAdminEvent(plan: Extract<AdminPlan, { kind: 'mutation' }>, event: NostrEvent): Readonly<Record<string, JsonValue>> {
  return { ...plan.params, [plan.eventParameter]: event as unknown as JsonValue }
}
export async function signAdminPlan(plan: Extract<AdminPlan, { kind: 'mutation' }>, signer: Signer): Promise<NostrEvent> {
  return signer.sign(plan.unsignedEvent)
}
