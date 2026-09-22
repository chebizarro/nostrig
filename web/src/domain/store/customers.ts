import { foldConversationHistory, type ConversationEvidenceVerdict, type ConversationFoldEvent, type ConversationReferenceState } from '../entities/conversation-fold'
import { coordinateParts, KIND_OPERATION } from '../protocol/coordinates'
import {
  conversationUrlOrigin, slaClockStates, slaPolicyTierTarget,
  SLA_RESOLUTION_OPERATIONS, SLA_RESPONSE_OPERATIONS,
  validateConversationOriginsData, validateCustomerData, validateRoutingRulesData, validateSLAPolicyData,
  type SlaClockStates, type SLATierTarget,
} from '../entities/customer-entities'
import type { CustomerDirectoryModel, CustomerDirectoryRow, CustomerRequestClock } from '../entities/customer-directory-types'
import type { IntakeDecision, IntakeQueueItem } from '../entities/intake-types'
import { validateConversationOperationEvent } from '../ingest/conversation-events'
import type { FreshnessEvidence } from './evidence'
import type { EntityProjection, ManifestDatabase, StoredEvent } from './schema'
import type { NostrEvent } from '../wire/nostr-event'

export type { CustomerDirectoryModel, CustomerDirectoryRow, CustomerRequestClock }

function parse(data: string): Record<string, unknown> | null {
  try {
    const value = JSON.parse(data) as unknown
    return typeof value === 'object' && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : null
  } catch { return null }
}

export function validCustomers(entities: readonly EntityProjection[], repository: string): CustomerDirectoryRow[] {
  return entities
    .filter((entity) => entity.type === 'customer' && entity.scope === repository)
    .flatMap((entity) => {
      try {
        return [{ coordinate: entity.coordinate, customer: validateCustomerData(entity.data, entity.scope, entity.entityId).value, sourceEventId: entity.sourceEventId }]
      } catch { return [] }
    })
    .sort((left, right) => left.coordinate.localeCompare(right.coordinate))
}

export function repositorySlaPolicy(entities: readonly EntityProjection[], repository: string): { tiers: readonly SLATierTarget[]; sourceEventId: string } | null {
  const row = entities.find((entity) => entity.type === 'sla-policy' && entity.scope === repository && entity.entityId === 'current')
  if (row === undefined) return null
  try {
    return { tiers: validateSLAPolicyData(row.data, row.scope).value.tiers ?? [], sourceEventId: row.sourceEventId }
  } catch { return null }
}

export function repositoryConversationOrigins(entities: readonly EntityProjection[], repository: string): { origins: readonly string[]; sourceEventId: string; author: string } | null {
  const row = entities.find((entity) => entity.type === 'conversation-origins' && entity.scope === repository && entity.entityId === 'current')
  if (row === undefined) return null
  try {
    return { origins: validateConversationOriginsData(row.data, row.scope).value.origins ?? [], sourceEventId: row.sourceEventId, author: row.author }
  } catch { return null }
}

export function repositoryRoutingRules(entities: readonly EntityProjection[], repository: string): { rules: ReturnType<typeof validateRoutingRulesData>['value']; sourceEventId: string } | null {
  const row = entities.find((entity) => entity.type === 'routing-rules' && entity.scope === repository && entity.entityId === 'current')
  if (row === undefined) return null
  try {
    return { rules: validateRoutingRulesData(row.data, row.scope).value, sourceEventId: row.sourceEventId }
  } catch { return null }
}

/** The first unarchived linking customer by coordinate order — the same determinism the routing planner uses. */
export function attributedCustomer(rows: readonly CustomerDirectoryRow[], intakeCoordinate: string): CustomerDirectoryRow | null {
  for (const row of rows) {
    if (row.customer.archived_at !== undefined) continue
    if (row.customer.request_links?.some((link) => link.kind === 'intake' && link.ref === intakeCoordinate)) return row
  }
  return null
}

function earliestQualifying(decisions: readonly IntakeDecision[], applied: ReadonlySet<string>, operations: readonly string[], notBefore: number): number {
  let bestAt = 0
  let bestEvent = ''
  for (const decision of decisions) {
    if (!applied.has(decision.event_id) || !operations.includes(decision.op) || decision.created_at < notBefore) continue
    if (bestEvent === '' || decision.created_at < bestAt || (decision.created_at === bestAt && decision.event_id < bestEvent)) {
      bestAt = decision.created_at
      bestEvent = decision.event_id
    }
  }
  return bestAt
}

export interface IntakeSlaBadge {
  readonly customer: string
  readonly tier: string
  readonly clocks: SlaClockStates
}

/** The qualified SLA badge for one triage row at the render cut, or null when no customer or tier target applies. */
export function intakeSlaBadge(
  row: IntakeQueueItem, decisions: readonly IntakeDecision[],
  customers: readonly CustomerDirectoryRow[], tiers: readonly SLATierTarget[] | null, at: number,
): IntakeSlaBadge | null {
  const customer = attributedCustomer(customers, row.coordinate)
  if (customer === null) return null
  const fold = row.fold.fold
  const submittedAt = fold.submitted_at ?? 0
  const applied = new Set(fold.applied ?? [])
  const target = tiers === null ? null : slaPolicyTierTarget({ schema: '', repository: '', policy: '', policy_event_id: '', tiers: [...tiers] }, customer.customer.tier)
  const clocks = slaClockStates({
    submittedAt,
    respondedAt: earliestQualifying(decisions, applied, SLA_RESPONSE_OPERATIONS, submittedAt),
    resolvedAt: earliestQualifying(decisions, applied, SLA_RESOLUTION_OPERATIONS, submittedAt),
    withdrawn: fold.state === 'withdrawn',
    target,
  }, at)
  return { customer: customer.customer.id, tier: customer.customer.tier, clocks }
}

/**
 * The certified conversation fold over one intake target, with evidence
 * verdicts resolved from the signed origins allowlist: an allowlisted origin
 * is ready, a non-allowlisted one is denied, and an absent allowlist leaves
 * every link pending. References are rendered as outbound anchors only.
 */
export function intakeConversationReferences(
  events: readonly ConversationFoldEvent[], coordinate: string,
  origins: { readonly origins: readonly string[] } | null, targetFound: boolean,
): readonly ConversationReferenceState[] {
  const relevant = events.filter((event) => event.payload.target_kind === 'intake' && event.payload.target === coordinate)
  if (relevant.length === 0) return []
  const evidence: Record<string, ConversationEvidenceVerdict> = {}
  for (const event of relevant) {
    if (event.op !== 'conversation/link') continue
    if (origins === null) {
      evidence[event.event_id] = 'missing'
      continue
    }
    const origin = conversationUrlOrigin(event.payload.reference?.url ?? '')
    evidence[event.event_id] = origin !== null && origins.origins.includes(origin) ? 'ready' : 'denied'
  }
  const fold = foldConversationHistory({ target_kind: 'intake', target: coordinate, target_found: targetFound, events: relevant, evidence })
  return fold.references ?? []
}

export function conversationEventsFromRaw(raw: readonly StoredEvent[]): ConversationFoldEvent[] {
  return raw.flatMap((row) => {
    if (row.kind !== KIND_OPERATION) return []
    try {
      return [validateConversationOperationEvent({ id: row.id, pubkey: row.pubkey, created_at: row.created_at, kind: row.kind, tags: row.tags, content: row.content, sig: row.sig } as NostrEvent)]
    } catch { return [] }
  })
}

/** An active grant for this repository, any role: the directory visibility bar. */
function grantedPrincipals(entities: readonly EntityProjection[], repository: string, at: number): Set<string> {
  const principals = new Set<string>()
  for (const row of entities) {
    if (row.type !== 'role-grant-snapshot') continue
    const data = parse(row.data)
    const scopes = Array.isArray(data?.['repository_scopes']) ? data['repository_scopes'] : []
    const expiry = data?.['expires_at']
    if (data?.['schema'] !== 'manifest.role-grant-snapshot.v1' || data['state'] !== 'active' || !scopes.includes(repository)) continue
    if (typeof expiry === 'number' && expiry <= at) continue
    if (typeof data['principal'] === 'string') principals.add(data['principal'])
  }
  return principals
}

export async function assembleCustomerDirectory(
  db: ManifestDatabase, repository: string, viewer: string | null,
  evidence: FreshnessEvidence, at: number,
  triage: { rows: readonly IntakeQueueItem[] }, decisions: readonly IntakeDecision[],
): Promise<CustomerDirectoryModel> {
  const transaction = db.transaction('projection_entities', 'readonly')
  const entities = await transaction.store.getAll()
  await transaction.done
  const owner = coordinateParts(repository).author
  const hidden = (reason: string): CustomerDirectoryModel => ({
    visible: false, reason, count: 0, rows: [], slaTiers: null, slaPolicyEventId: null,
    requests: [], evaluatedAt: at,
  })
  if (viewer === null) return hidden('connect an identity')
  if (viewer !== owner && !grantedPrincipals(entities, repository, at).has(viewer)) {
    return hidden('identity holds no active grant for this repository')
  }
  const rows = validCustomers(entities, repository)
  const sla = repositorySlaPolicy(entities, repository)
  const cut = evidence.highWaterCreatedAt ?? at
  const requests: CustomerRequestClock[] = triage.rows.flatMap((row) => {
    const badge = intakeSlaBadge(row, decisions, rows, sla?.tiers ?? null, cut)
    if (badge === null) return []
    return [{
      coordinate: row.coordinate, title: row.title, state: row.fold.fold.state,
      submittedAt: row.fold.fold.submitted_at ?? 0,
      customer: badge.customer, tier: badge.tier, clocks: badge.clocks,
    }]
  })
  return {
    visible: true, reason: null, count: rows.length, rows,
    slaTiers: sla?.tiers ?? null, slaPolicyEventId: sla?.sourceEventId ?? null,
    requests, evaluatedAt: cut,
  }
}
