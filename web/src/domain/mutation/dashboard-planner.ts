/**
 * Plans typed dashboard registry actions — dashboard/create, dashboard/update,
 * dashboard/delete — from a signed-entity document, with CAS and the certified
 * validator refusing bad widgets client-side in the coordinator's exact words.
 */
import { validateDashboardData } from '../entities/dashboard-entities'
import { buildDValue, coordinateParts, parseDValue } from '../protocol/coordinates'
import { encodeGoJson, parseJsonPreservingNumbers } from '../wire/canonical-json'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonObject, JsonValue } from '../wire/types'
import { descriptorFor } from './registry'
import type { Signer, UnsignedEvent } from '../auth/signer'

export interface DashboardPlanContext {
  readonly repository: string
  readonly signerPubkey: string | null
  readonly createdAt: number
}

export type DashboardPlan =
  | { readonly kind: 'refused'; readonly reason: string }
  | {
      readonly kind: 'mutation'
      readonly cliOperation: 'dashboard-create' | 'dashboard-update' | 'dashboard-delete'
      readonly unsignedEvent: UnsignedEvent
      readonly coordinate: string
      readonly params: Readonly<Record<string, JsonValue | null>>
    }

const refuse = (reason: string): DashboardPlan => ({ kind: 'refused', reason })

/**
 * Plans a create or update from a dashboard document. The document is the
 * author's statement; missing identity fields are completed from the signer
 * and the workspace, exactly as `manifest dashboard create` completes them.
 */
export function planDashboardPublish(
  documentText: string,
  expectedEventId: string | null,
  context: DashboardPlanContext,
): DashboardPlan {
  if (context.signerPubkey === null) return refuse('Connect a signer before publishing a dashboard.')
  let raw: JsonObject
  try {
    const parsed = JSON.parse(documentText) as JsonValue
    if (parsed === null || typeof parsed !== 'object' || Array.isArray(parsed)) return refuse('the dashboard document must be one JSON object')
    raw = parsed as JsonObject
  } catch (error) {
    return refuse(`decode dashboard document: ${(error as Error).message}`)
  }
  const payload: JsonObject = { ...raw }
  if (payload['schema'] === undefined) payload['schema'] = 'manifest.dashboard.v1'
  if (payload['scope'] === undefined) payload['scope'] = 'personal'
  if (payload['visibility'] === undefined) payload['visibility'] = payload['scope']
  if (payload['repository'] === undefined) payload['repository'] = context.repository
  if (payload['owner'] === undefined) payload['owner'] = context.signerPubkey
  if (payload['action'] === undefined) payload['action'] = expectedEventId === null ? 'create' : 'update'
  if (expectedEventId !== null && payload['previous_event_id'] === undefined) {
    payload['previous_event_id'] = expectedEventId
  }
  const scope = String(payload['scope'] ?? '')
  const repository = String(payload['repository'] ?? '')
  const team = String(payload['team'] ?? '')
  if (payload['scope_token'] === undefined) {
    payload['scope_token'] = scope === 'team' ? team : repository
  }
  const token = String(payload['scope_token'] ?? '')
  const id = String(payload['id'] ?? '')
  if (payload['dashboard_coordinate'] === undefined) {
    payload['dashboard_coordinate'] = `30910:${context.signerPubkey}:${buildDValue('dashboard', token, `${scope}.${id}`)}`
  }
  if (repository !== context.repository) return refuse(`the dashboard names repository ${repository}, not this workspace's ${context.repository}`)

  const action = String(payload['action'] ?? '')
  let canonical: string
  try {
    // The certified validator: bad widgets are refused HERE, before anything
    // is signed, with the coordinator's exact words.
    canonical = validateDashboardData(encodeGoJson(payload as never), token, `${scope}.${id}`).canonical
  } catch (error) {
    return refuse((error as Error).message)
  }
  const cliOperation = action === 'create' ? 'dashboard-create' : action === 'update' ? 'dashboard-update' : action === 'delete' ? 'dashboard-delete' : null
  if (cliOperation === null) return refuse('action must be one of create, update, or delete')
  if (cliOperation !== 'dashboard-create' && (expectedEventId === null || expectedEventId === '')) {
    return refuse(`a dashboard ${action} replaces a projected revision; select the dashboard so its current revision is the CAS basis`)
  }
  if (cliOperation === 'dashboard-create' && expectedEventId !== null) {
    return refuse('a dashboard create opens a new identity and has no expected revision')
  }
  descriptorFor(cliOperation)
  const content = {
    schema: 'manifest.collaboration-entity.v1', type: 'dashboard', scope: token,
    id: `${scope}.${id}`, data: parseJsonPreservingNumbers(canonical),
  }
  const unsignedEvent: UnsignedEvent = {
    kind: 30910, created_at: context.createdAt,
    tags: [
      ['s', 'manifest.collaboration-entity.v1'],
      ['d', buildDValue('dashboard', token, `${scope}.${id}`)],
      ['t', 'manifest:dashboard'],
      ['a', token],
    ],
    content: encodeGoJson(content as never),
  }
  return {
    kind: 'mutation', cliOperation, unsignedEvent,
    coordinate: String(payload['dashboard_coordinate']),
    params: {
      repo_addr: context.repository, dashboard_event: null,
      ...(expectedEventId === null ? {} : { expected_event_id: expectedEventId }),
    },
  }
}

/** Plans a terminal tombstone from a projected dashboard's own identity. */
export function planDashboardDelete(
  summary: {
    readonly coordinate: string
    readonly eventId: string
    readonly name: string | null
    readonly policy: string | null
    readonly policyEventId: string | null
  },
  context: DashboardPlanContext,
): DashboardPlan {
  if (summary.policy === null || summary.policyEventId === null) {
    return refuse('the projected dashboard carries no policy pin; it cannot be tombstoned from here')
  }
  let parts: ReturnType<typeof coordinateParts>
  let d: ReturnType<typeof parseDValue>
  try {
    parts = coordinateParts(summary.coordinate)
    d = parseDValue(parts.d)
  } catch (error) {
    return refuse((error as Error).message)
  }
  const dot = d.id.indexOf('.')
  const scope = d.id.slice(0, dot)
  const id = d.id.slice(dot + 1)
  const repository = scope === 'team' ? context.repository : d.scope
  const document: JsonObject = {
    schema: 'manifest.dashboard.v1', repository,
    scope, scope_token: d.scope, id,
    dashboard_coordinate: summary.coordinate, action: 'delete', owner: parts.author,
    ...(scope === 'team' ? { team: d.scope } : {}),
    visibility: scope,
    policy: summary.policy, policy_event_id: summary.policyEventId,
    previous_event_id: summary.eventId,
    name: summary.name ?? id,
  }
  return planDashboardPublish(JSON.stringify(document), summary.eventId, context)
}

export async function signDashboardPlan(plan: Extract<DashboardPlan, { kind: 'mutation' }>, signer: Signer): Promise<NostrEvent> {
  return signer.sign(plan.unsignedEvent)
}

export function withSignedDashboardEvent(plan: Extract<DashboardPlan, { kind: 'mutation' }>, event: NostrEvent): Readonly<Record<string, JsonValue>> {
  return { ...plan.params, dashboard_event: event as unknown as JsonValue } as Readonly<Record<string, JsonValue>>
}
