import type { Signer, UnsignedEvent } from '../auth/signer'
import type { AdminRole, AdminSnapshot, GrantAdminRow, TemplateAdminRow, WorkflowAdminRow } from '../entities/admin-types'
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
      readonly cliOperation: 'grant-issue' | 'grant-revoke' | 'workflow-publish' | 'template-publish' | 'routing-rules-set' | 'sla-policy-set' | 'conversation-origins-set'
      readonly unsignedEvent: UnsignedEvent
      readonly params: Readonly<Record<string, JsonValue>>
      readonly eventParameter: 'security_event' | 'workflow_event' | 'template_event' | 'routing_rules_event' | 'sla_policy_event' | 'origins_event'
      readonly expectedEventId: string | null
    }

const refuse = (reason: string): AdminPlan => ({ kind: 'refused', reason })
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
      const operation = {
        schema: 'manifest.operation.v1', domain: 'security', op, repository: snapshot.repository,
        targets: [team], policy: snapshot.viewer.policy, policy_event_id: snapshot.viewer.policyEventId,
        ...(parents.length ? { parents } : {}), ...(snapshot.viewer.grantId ? { grant: snapshot.viewer.grantId } : {}), value,
      }
      const unsignedEvent: UnsignedEvent = {
        kind: 1900, created_at: context.createdAt,
        tags: [['s', 'manifest.operation.v1'], ['t', 'manifest:security'], ['o', op], ['a', snapshot.repository], ['a', snapshot.viewer.policy!], ['a', team]],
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
