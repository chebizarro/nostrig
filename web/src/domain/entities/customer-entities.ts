import { encodeGoJson } from '../wire/canonical-json'
import type { JsonObject, JsonValue } from '../wire/types'
import {
  assertPolicyCoordinate, assertRepositoryCoordinate, coordinateParts, isLowerHex,
  isTeamPolicyIdentifier, KIND_COLLABORATION_ENTITY, parseDValue, teamAnchorRepository,
} from '../protocol/coordinates'

/**
 * Typed validation for the customer-requests entity families, certified
 * byte-and-error-identical against the Go-owned corpus in
 * internal/protocol/testdata/web/v1/customer-entities.json.
 *
 * The browser peer VALIDATES and PROJECTS these: customer directory rows,
 * conversation origin allowlists, SLA tables, routing tables. It deliberately
 * does not derive breach timers (worker-only) and does not derive attainment
 * reports (CLI-only); those boundaries are documented in
 * docs/designs/customer-requests-rollout.md.
 */

export const SCHEMA_CUSTOMER_V1 = 'manifest.customer.v1'
export const SCHEMA_CONVERSATION_ORIGINS_V1 = 'manifest.conversation-origins.v1'
export const SCHEMA_SLA_POLICY_V1 = 'manifest.sla-policy.v1'
export const SCHEMA_ROUTING_RULE_V1 = 'manifest.routing-rule.v1'

export const MAX_CONVERSATION_ORIGINS = 64
export const MAX_SLA_POLICY_TIERS = 32
export const MAX_SLA_TARGET_SECONDS = 315_360_000
export const MAX_ROUTING_RULES = 64
export const MAX_CUSTOMER_REQUEST_LINKS = 4096

export interface CustomerRequestLink { readonly kind: 'task' | 'intake'; readonly ref: string }
export interface CustomerExternalRef { readonly label: string; readonly value: string }
export interface CustomerContact { readonly pubkey?: string; readonly label?: string }
export interface CustomerV1 {
  readonly schema: string
  readonly id: string
  readonly customer_coordinate: string
  readonly repository: string
  readonly policy: string
  readonly policy_event_id: string
  readonly previous_event_id?: string
  readonly action: 'create' | 'update' | 'archive' | 'link-request' | 'unlink-request'
  readonly name: string
  readonly tier: string
  readonly external_refs?: readonly CustomerExternalRef[]
  readonly contacts?: readonly CustomerContact[]
  readonly request_links?: readonly CustomerRequestLink[]
  readonly archived_at?: number
}
export interface ConversationOriginsV1 {
  readonly schema: string
  readonly repository: string
  readonly policy: string
  readonly policy_event_id: string
  readonly origins?: readonly string[]
}
export interface SLATierTarget { readonly tier: string; readonly response_seconds: number; readonly resolution_seconds: number }
export interface SLAPolicyV1 {
  readonly schema: string
  readonly repository: string
  readonly policy: string
  readonly policy_event_id: string
  readonly tiers?: readonly SLATierTarget[]
}
export interface RoutingMatch { readonly customer?: string; readonly tier?: string; readonly source?: string }
export interface RoutingRoute {
  readonly queue: string
  readonly reason: string
  readonly owner_type: 'team' | 'principal'
  readonly team?: string
  readonly principal?: string
}
export interface RoutingRule { readonly id: string; readonly disabled?: boolean; readonly match: RoutingMatch; readonly route: RoutingRoute }
export interface RoutingRulesV1 {
  readonly schema: string
  readonly repository: string
  readonly policy: string
  readonly policy_event_id: string
  readonly rules?: readonly RoutingRule[]
}

const INTAKE_SOURCES = new Set(['self-service', 'agent', 'integration'])
const ROUTE_REASONS = new Set(['out-of-scope', 'capacity', 'owned-elsewhere'])
const CUSTOMER_ACTIONS = new Set(['create', 'update', 'archive', 'link-request', 'unlink-request'])

function fail(message: string): never { throw new Error(message) }

function object(value: JsonValue | undefined, message: string): JsonObject {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) fail(message)
  return value as JsonObject
}
function str(value: JsonValue | undefined): string { return typeof value === 'string' ? value : '' }
function num(value: JsonValue | undefined): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined
}
function utf8Bytes(value: string): number { return new TextEncoder().encode(value).length }
function boundedText(value: string, max: number): boolean {
  return value !== '' && utf8Bytes(value) <= max && value === value.trim() && !value.includes('\u0000')
}
function compareStrings(left: string, right: string): number { return left === right ? 0 : left < right ? -1 : 1 }

function checkRepository(repository: string): void {
  try { assertRepositoryCoordinate(repository) } catch (error) { fail(`repository: ${(error as Error).message}`) }
}
function checkPolicy(policy: string, repository: string): void {
  try { assertPolicyCoordinate(policy, repository) } catch (error) { fail(`policy: ${(error as Error).message}`) }
}

/**
 * Syntax-only origin canonicality, mirroring the Go rule: an allowlist entry
 * is exactly the HTTPS scheme-and-host origin form with a lowercase host,
 * no default port,
 * userinfo, path, query, or fragment. No URL is ever fetched.
 */
function canonicalHttpsOrigin(raw: string): 'ok' | 'invalid' | 'not-canonical' {
  if (raw === '' || raw !== raw.trim() || utf8Bytes(raw) > 2048 || /[\u0000\r\n\\\t ]/.test(raw)) return 'invalid'
  let parsed: URL
  try { parsed = new URL(raw) } catch { return 'invalid' }
  if (parsed.protocol !== 'https:' || parsed.username !== '' || parsed.password !== '' || parsed.hash !== '') return 'invalid'
  if (parsed.hostname === '' || parsed.hostname.endsWith('.')) return 'invalid'
  const port = parsed.port === '' || parsed.port === '443' ? '' : `:${parsed.port}`
  // Built from the parsed protocol rather than a literal: this file validates
  // allowlist entries and never names an endpoint of its own.
  const origin = `${parsed.protocol}//${parsed.hostname.toLowerCase()}${port}`
  return origin === raw ? 'ok' : 'not-canonical'
}

interface IntakeCoordinate { readonly author: string; readonly repository: string; readonly id: string }
function parseIntakeCoordinate(coordinate: string): IntakeCoordinate {
  const parts = coordinateParts(coordinate)
  if (parts.kind !== KIND_COLLABORATION_ENTITY || !isLowerHex(parts.author, 32)) fail('invalid intake request coordinate')
  const d = parseDValue(parts.d)
  if (d.namespace !== 'intake' || !isLowerHex(d.id, 32)) fail('invalid intake request coordinate')
  return { author: parts.author, repository: d.scope, id: d.id }
}

function parseCustomerCoordinate(coordinate: string): { author: string; repository: string; id: string } {
  const parts = coordinateParts(coordinate)
  const d = parseDValue(parts.d)
  if (parts.kind !== KIND_COLLABORATION_ENTITY || !isLowerHex(parts.author, 32) || d.namespace !== 'customer' || !isTeamPolicyIdentifier(d.id)) {
    fail('invalid customer coordinate')
  }
  return { author: parts.author, repository: d.scope, id: d.id }
}

export interface ValidatedEntityData<T> { readonly value: T; readonly canonical: string }

export function validateCustomerData(data: string, scope: string, entityId: string): ValidatedEntityData<CustomerV1> {
  const raw = object(JSON.parse(data) as JsonValue, 'decode customer: not an object')
  if (str(raw['schema']) !== SCHEMA_CUSTOMER_V1) fail(`customer schema must be ${SCHEMA_CUSTOMER_V1}`)
  const id = str(raw['id'])
  if (!isTeamPolicyIdentifier(id)) fail('id must be a canonical lowercase identifier no longer than 64 bytes')
  const repository = str(raw['repository'])
  checkRepository(repository)
  const policy = str(raw['policy'])
  checkPolicy(policy, repository)
  const policyEventId = str(raw['policy_event_id'])
  if (!isLowerHex(policyEventId, 32)) fail('policy_event_id must be a lowercase event ID')
  const previous = str(raw['previous_event_id'])
  if (previous !== '' && !isLowerHex(previous, 32)) fail('previous_event_id must be a lowercase event ID')
  const action = str(raw['action'])
  if (!CUSTOMER_ACTIONS.has(action)) fail('action must be create, update, archive, link-request, or unlink-request')
  if ((previous === '') !== (action === 'create')) fail('only a root revision may use action create')
  const coordinate = str(raw['customer_coordinate'])
  let parsed: { author: string; repository: string; id: string }
  try { parsed = parseCustomerCoordinate(coordinate) } catch (error) { fail(`customer_coordinate: ${(error as Error).message}`) }
  if (parsed.repository !== repository || parsed.id !== id) fail('customer_coordinate does not match the customer repository and id')
  const name = str(raw['name'])
  if (!boundedText(name, 256)) fail('name must be canonical non-empty UTF-8 no longer than 256 bytes')
  const tier = str(raw['tier'])
  if (!isTeamPolicyIdentifier(tier)) fail('tier must be a canonical lowercase identifier no longer than 64 bytes')
  const archivedAt = num(raw['archived_at'])
  if (raw['archived_at'] !== undefined && (archivedAt === undefined || archivedAt <= 0)) fail('archived_at must be a positive Unix timestamp')

  const externalRefs = customerExternalRefs(raw['external_refs'])
  const contacts = customerContacts(raw['contacts'])
  const links = customerRequestLinks(repository, raw['request_links'])

  const build = (refs: readonly CustomerExternalRef[], people: readonly CustomerContact[], requestLinks: readonly CustomerRequestLink[]): JsonObject => ({
    schema: SCHEMA_CUSTOMER_V1, id, customer_coordinate: coordinate, repository, policy, policy_event_id: policyEventId,
    ...(previous === '' ? {} : { previous_event_id: previous }), action, name, tier,
    ...(refs.length === 0 ? {} : { external_refs: refs.map((ref) => ({ label: ref.label, value: ref.value })) }),
    ...(people.length === 0 ? {} : { contacts: people.map((contact) => ({ ...(contact.pubkey === undefined ? {} : { pubkey: contact.pubkey }), ...(contact.label === undefined ? {} : { label: contact.label }) })) }),
    ...(requestLinks.length === 0 ? {} : { request_links: requestLinks.map((link) => ({ kind: link.kind, ref: link.ref })) }),
    ...(archivedAt === undefined ? {} : { archived_at: archivedAt }),
  } as JsonObject)
  const canonical = encodeGoJson(build(externalRefs.canonical, contacts.canonical, links.canonical))
  if (canonical !== encodeGoJson(build(externalRefs.input, contacts.input, links.input))) fail('customer is not canonically ordered')
  if (scope !== repository || entityId !== id) fail('customer entity identity does not match data')
  const value: CustomerV1 = {
    schema: SCHEMA_CUSTOMER_V1, id, customer_coordinate: coordinate, repository, policy, policy_event_id: policyEventId,
    ...(previous === '' ? {} : { previous_event_id: previous }),
    action: action as CustomerV1['action'], name, tier,
    ...(externalRefs.canonical.length === 0 ? {} : { external_refs: externalRefs.canonical }),
    ...(contacts.canonical.length === 0 ? {} : { contacts: contacts.canonical }),
    ...(links.canonical.length === 0 ? {} : { request_links: links.canonical }),
    ...(archivedAt === undefined ? {} : { archived_at: archivedAt }),
  }
  return { value, canonical }
}

function customerExternalRefs(value: JsonValue | undefined): { input: CustomerExternalRef[]; canonical: CustomerExternalRef[] } {
  if (value === undefined) return { input: [], canonical: [] }
  if (!Array.isArray(value)) fail('external_refs require bounded canonical label and value strings')
  const input = value.map((entry) => {
    const row = object(entry, 'external_refs require bounded canonical label and value strings')
    const label = str(row['label'])
    const refValue = str(row['value'])
    if (!boundedText(label, 64) || !boundedText(refValue, 512)) fail('external_refs require bounded canonical label and value strings')
    try {
      const parsed = new URL(refValue)
      if (parsed.username !== '' || parsed.password !== '') fail('external_refs must not contain URL credentials')
    } catch (error) {
      if ((error as Error).message === 'external_refs must not contain URL credentials') throw error
    }
    return { label, value: refValue }
  })
  if (input.length > 64) fail('external_refs must contain at most 64 entries')
  const canonical = [...input].sort((left, right) => compareStrings(left.label, right.label) || compareStrings(left.value, right.value))
  for (let index = 1; index < canonical.length; index += 1) {
    if (canonical[index]!.label === canonical[index - 1]!.label && canonical[index]!.value === canonical[index - 1]!.value) fail('external_refs contains a duplicate')
  }
  return { input, canonical }
}

function customerContacts(value: JsonValue | undefined): { input: CustomerContact[]; canonical: CustomerContact[] } {
  if (value === undefined) return { input: [], canonical: [] }
  if (!Array.isArray(value)) fail('contacts require a pubkey, label, or both')
  const input = value.map((entry) => {
    const row = object(entry, 'contacts require a pubkey, label, or both')
    const pubkey = str(row['pubkey'])
    const label = str(row['label'])
    if (pubkey === '' && label === '') fail('contacts require a pubkey, label, or both')
    if (pubkey !== '' && !isLowerHex(pubkey, 32)) fail('contact pubkey must be a lowercase public key')
    if (label !== '' && !boundedText(label, 128)) fail('contact label is not canonical or exceeds 128 bytes')
    return { ...(pubkey === '' ? {} : { pubkey }), ...(label === '' ? {} : { label }) }
  })
  if (input.length > 64) fail('contacts must contain at most 64 entries')
  const canonical = [...input].sort((left, right) => compareStrings(left.pubkey ?? '', right.pubkey ?? '') || compareStrings(left.label ?? '', right.label ?? ''))
  for (let index = 1; index < canonical.length; index += 1) {
    if ((canonical[index]!.pubkey ?? '') === (canonical[index - 1]!.pubkey ?? '') && (canonical[index]!.label ?? '') === (canonical[index - 1]!.label ?? '')) fail('contacts contains a duplicate')
  }
  return { input, canonical }
}

function customerRequestLinks(repository: string, value: JsonValue | undefined): { input: CustomerRequestLink[]; canonical: CustomerRequestLink[] } {
  if (value === undefined) return { input: [], canonical: [] }
  if (!Array.isArray(value)) fail('request link kind must be task or intake')
  const input = value.map((entry) => {
    const row = object(entry, 'request link kind must be task or intake')
    const kind = str(row['kind'])
    const ref = str(row['ref'])
    if (kind !== 'task' && kind !== 'intake') fail('request link kind must be task or intake')
    if (ref === '' || ref !== ref.trim() || /[\u0000\r\n]/.test(ref)) fail('request link ref must be canonical non-empty UTF-8')
    if (kind === 'task' && utf8Bytes(ref) > 256) fail('task request link exceeds 256 bytes')
    if (kind === 'intake') {
      let parsed: IntakeCoordinate
      try { parsed = parseIntakeCoordinate(ref) } catch (error) { fail(`intake request link: ${(error as Error).message}`) }
      if (parsed.repository !== repository) fail(`intake request link is not anchored in repository ${repository}`)
    }
    return { kind: kind as CustomerRequestLink['kind'], ref }
  })
  if (input.length > MAX_CUSTOMER_REQUEST_LINKS) fail(`request_links must contain at most ${MAX_CUSTOMER_REQUEST_LINKS} entries`)
  const canonical = [...input].sort((left, right) => compareStrings(left.kind, right.kind) || compareStrings(left.ref, right.ref))
  for (let index = 1; index < canonical.length; index += 1) {
    if (canonical[index]!.kind === canonical[index - 1]!.kind && canonical[index]!.ref === canonical[index - 1]!.ref) fail('request_links contains a duplicate')
  }
  return { input, canonical }
}

export function validateConversationOriginsData(data: string, scope: string): ValidatedEntityData<ConversationOriginsV1> {
  const raw = object(JSON.parse(data) as JsonValue, 'decode conversation origins: not an object')
  if (str(raw['schema']) !== SCHEMA_CONVERSATION_ORIGINS_V1) fail(`conversation origins schema must be ${SCHEMA_CONVERSATION_ORIGINS_V1}`)
  const repository = str(raw['repository'])
  checkRepository(repository)
  const policy = str(raw['policy'])
  checkPolicy(policy, repository)
  const policyEventId = str(raw['policy_event_id'])
  if (!isLowerHex(policyEventId, 32)) fail('policy_event_id must be a lowercase event ID')
  const rawOrigins = raw['origins'] === undefined ? [] : raw['origins']
  if (!Array.isArray(rawOrigins)) fail('conversation origin is invalid')
  if (rawOrigins.length > MAX_CONVERSATION_ORIGINS) fail(`conversation origins must contain at most ${MAX_CONVERSATION_ORIGINS} entries`)
  const input = rawOrigins.map((entry) => {
    const origin = str(entry)
    const verdict = canonicalHttpsOrigin(origin)
    if (verdict === 'invalid') fail('conversation origin is invalid')
    if (verdict === 'not-canonical') fail('conversation origin must contain only a canonical HTTPS origin')
    return origin
  })
  const canonicalOrigins = [...input].sort(compareStrings)
  for (let index = 1; index < canonicalOrigins.length; index += 1) {
    if (canonicalOrigins[index] === canonicalOrigins[index - 1]) fail('conversation origins contain a duplicate')
  }
  const build = (origins: readonly string[]): JsonObject => ({
    schema: SCHEMA_CONVERSATION_ORIGINS_V1, repository, policy, policy_event_id: policyEventId,
    ...(origins.length === 0 ? {} : { origins: [...origins] }),
  } as JsonObject)
  const canonical = encodeGoJson(build(canonicalOrigins))
  if (canonical !== encodeGoJson(build(input))) fail('conversation origins are not canonically ordered')
  if (scope !== repository) fail('conversation origins entity identity does not match data')
  return {
    value: { schema: SCHEMA_CONVERSATION_ORIGINS_V1, repository, policy, policy_event_id: policyEventId, ...(canonicalOrigins.length === 0 ? {} : { origins: canonicalOrigins }) },
    canonical,
  }
}

export function assertConversationOriginsSigner(repository: string, signer: string): void {
  const owner = coordinateParts(repository).author.toLowerCase()
  if (signer.trim().toLowerCase() !== owner) fail('conversation origins signer is not repository owner')
}

export function validateSLAPolicyData(data: string, scope: string): ValidatedEntityData<SLAPolicyV1> {
  const raw = object(JSON.parse(data) as JsonValue, 'decode sla policy: not an object')
  if (str(raw['schema']) !== SCHEMA_SLA_POLICY_V1) fail(`sla policy schema must be ${SCHEMA_SLA_POLICY_V1}`)
  const repository = str(raw['repository'])
  checkRepository(repository)
  const policy = str(raw['policy'])
  checkPolicy(policy, repository)
  const policyEventId = str(raw['policy_event_id'])
  if (!isLowerHex(policyEventId, 32)) fail('policy_event_id must be a lowercase event ID')
  const rawTiers = raw['tiers'] === undefined ? [] : raw['tiers']
  if (!Array.isArray(rawTiers)) fail('sla tier must be a canonical lowercase identifier')
  if (rawTiers.length > MAX_SLA_POLICY_TIERS) fail(`sla policy must contain at most ${MAX_SLA_POLICY_TIERS} tiers`)
  const input: SLATierTarget[] = rawTiers.map((entry) => {
    const row = object(entry, 'sla tier must be a canonical lowercase identifier')
    const tier = str(row['tier'])
    if (!isTeamPolicyIdentifier(tier)) fail('sla tier must be a canonical lowercase identifier')
    const response = num(row['response_seconds']) ?? 0
    const resolution = num(row['resolution_seconds']) ?? 0
    if (response < 1 || response > MAX_SLA_TARGET_SECONDS) fail(`sla tier ${tier} response_seconds must be between 1 and ${MAX_SLA_TARGET_SECONDS}`)
    if (resolution < response || resolution > MAX_SLA_TARGET_SECONDS) fail(`sla tier ${tier} resolution_seconds must be between response_seconds and ${MAX_SLA_TARGET_SECONDS}`)
    return { tier, response_seconds: response, resolution_seconds: resolution }
  })
  const canonicalTiers = [...input].sort((left, right) => compareStrings(left.tier, right.tier))
  for (let index = 1; index < canonicalTiers.length; index += 1) {
    if (canonicalTiers[index]!.tier === canonicalTiers[index - 1]!.tier) fail(`sla policy repeats tier ${canonicalTiers[index]!.tier}`)
  }
  const build = (tiers: readonly SLATierTarget[]): JsonObject => ({
    schema: SCHEMA_SLA_POLICY_V1, repository, policy, policy_event_id: policyEventId,
    ...(tiers.length === 0 ? {} : { tiers: tiers.map((tier) => ({ tier: tier.tier, response_seconds: tier.response_seconds, resolution_seconds: tier.resolution_seconds })) }),
  } as JsonObject)
  const canonical = encodeGoJson(build(canonicalTiers))
  if (canonical !== encodeGoJson(build(input))) fail('sla policy tiers are not canonically ordered')
  if (scope !== repository) fail('sla policy entity identity does not match data')
  return {
    value: { schema: SCHEMA_SLA_POLICY_V1, repository, policy, policy_event_id: policyEventId, ...(canonicalTiers.length === 0 ? {} : { tiers: canonicalTiers }) },
    canonical,
  }
}

export function slaPolicyTierTarget(policy: SLAPolicyV1, tier: string): SLATierTarget | null {
  return policy.tiers?.find((target) => target.tier === tier) ?? null
}

export function validateRoutingRulesData(data: string, scope: string): ValidatedEntityData<RoutingRulesV1> {
  const raw = object(JSON.parse(data) as JsonValue, 'decode routing rules: not an object')
  if (str(raw['schema']) !== SCHEMA_ROUTING_RULE_V1) fail(`routing rules schema must be ${SCHEMA_ROUTING_RULE_V1}`)
  const repository = str(raw['repository'])
  checkRepository(repository)
  const policy = str(raw['policy'])
  checkPolicy(policy, repository)
  const policyEventId = str(raw['policy_event_id'])
  if (!isLowerHex(policyEventId, 32)) fail('policy_event_id must be a lowercase event ID')
  const rawRules = raw['rules'] === undefined ? [] : raw['rules']
  if (!Array.isArray(rawRules)) fail('routing rule 0 id must be a canonical lowercase identifier')
  if (rawRules.length > MAX_ROUTING_RULES) fail(`routing rules must contain at most ${MAX_ROUTING_RULES} rules`)
  const seen = new Set<string>()
  // Rule ORDER IS MEANING: the authored order is preserved exactly, because
  // first-match-wins under any reordering would be a different table.
  const rules: RoutingRule[] = rawRules.map((entry, index) => {
    const row = object(entry, `routing rule ${index} id must be a canonical lowercase identifier`)
    const id = str(row['id'])
    if (!isTeamPolicyIdentifier(id)) fail(`routing rule ${index} id must be a canonical lowercase identifier`)
    if (seen.has(id)) fail(`routing rules repeat id ${id}`)
    seen.add(id)
    const match = object(row['match'] ?? {}, `routing rule ${id} customer match must be a canonical customer id`)
    const customer = str(match['customer'])
    if (customer !== '' && !isTeamPolicyIdentifier(customer)) fail(`routing rule ${id} customer match must be a canonical customer id`)
    const tier = str(match['tier'])
    if (tier !== '' && !isTeamPolicyIdentifier(tier)) fail(`routing rule ${id} tier match must be a canonical lowercase identifier`)
    const source = str(match['source'])
    if (source !== '' && !INTAKE_SOURCES.has(source)) fail(`routing rule ${id} source match must be a known intake source`)
    const route = object(row['route'], `routing rule ${id} queue must be a canonical lowercase identifier`)
    const queue = str(route['queue'])
    if (!isTeamPolicyIdentifier(queue)) fail(`routing rule ${id} queue must be a canonical lowercase identifier`)
    const reason = str(route['reason'])
    if (!ROUTE_REASONS.has(reason)) fail(`routing rule ${id} reason must be a route-valid decision reason`)
    const ownerType = str(route['owner_type'])
    if (ownerType !== 'team' && ownerType !== 'principal') fail(`routing rule ${id} owner_type must be team or principal`)
    const team = str(route['team'])
    const principal = str(route['principal'])
    if (ownerType === 'team') {
      if (principal !== '') fail(`routing rule ${id} team route must not name a principal`)
      let anchor: string
      try { anchor = teamAnchorRepository(team) } catch (error) { fail(`routing rule ${id} team: ${(error as Error).message}`) }
      if (anchor !== repository) fail(`routing rule ${id} team is not anchored in this repository`)
    } else {
      if (team !== '') fail(`routing rule ${id} principal route must not name a team`)
      if (!isLowerHex(principal, 32)) fail(`routing rule ${id} principal must be a lowercase public key`)
    }
    return {
      id, ...(row['disabled'] === true ? { disabled: true } : {}),
      match: { ...(customer === '' ? {} : { customer }), ...(tier === '' ? {} : { tier }), ...(source === '' ? {} : { source }) },
      route: { queue, reason, owner_type: ownerType as RoutingRoute['owner_type'], ...(team === '' ? {} : { team }), ...(principal === '' ? {} : { principal }) },
    }
  })
  const build = (): JsonObject => ({
    schema: SCHEMA_ROUTING_RULE_V1, repository, policy, policy_event_id: policyEventId,
    ...(rules.length === 0 ? {} : {
      rules: rules.map((rule) => ({
        id: rule.id, ...(rule.disabled === true ? { disabled: true } : {}),
        match: { ...(rule.match.customer === undefined ? {} : { customer: rule.match.customer }), ...(rule.match.tier === undefined ? {} : { tier: rule.match.tier }), ...(rule.match.source === undefined ? {} : { source: rule.match.source }) },
        route: { queue: rule.route.queue, reason: rule.route.reason, owner_type: rule.route.owner_type, ...(rule.route.team === undefined ? {} : { team: rule.route.team }), ...(rule.route.principal === undefined ? {} : { principal: rule.route.principal }) },
      })),
    }),
  } as JsonObject)
  const canonical = encodeGoJson(build())
  if (scope !== repository) fail('routing rules entity identity does not match data')
  return {
    value: { schema: SCHEMA_ROUTING_RULE_V1, repository, policy, policy_event_id: policyEventId, ...(rules.length === 0 ? {} : { rules }) },
    canonical,
  }
}

/**
 * The frozen SLA satisfaction operation sets, mirrored from the Go contract:
 * every decision answers; accept, decline, merge, and withdrawal settle.
 */
export const SLA_RESPONSE_OPERATIONS: readonly string[] = ['triage/accept', 'triage/decline', 'triage/merge', 'triage/route', 'triage/snooze', 'triage/withdraw']
export const SLA_RESOLUTION_OPERATIONS: readonly string[] = ['triage/accept', 'triage/decline', 'triage/merge', 'triage/withdraw']

export type SlaClockOutcome = 'attained' | 'breached' | 'open' | 'withdrawn' | 'no-target'

export interface SlaClockQuestion {
  readonly submittedAt: number
  readonly respondedAt: number
  readonly resolvedAt: number
  readonly withdrawn: boolean
  readonly target: SLATierTarget | null
}

export interface SlaClockStates {
  readonly respondBy: number
  readonly resolveBy: number
  readonly response: SlaClockOutcome
  readonly resolution: SlaClockOutcome
}

/**
 * One clock's standing at an explicit render cut, mirroring the frozen rules
 * the worker and the CLI report share: nothing is missed until the deadline
 * passes, a late answer is a breach answering does not erase, an unexpired
 * unanswered clock is open, and withdrawal is its own bucket. This is a
 * DISPLAY reading qualified by its cut — the browser never derives breach
 * alerts (worker-only) or attainment reports (CLI-only).
 */
export function slaClockStates(question: SlaClockQuestion, at: number): SlaClockStates {
  const respondBy = question.target === null ? 0 : question.submittedAt + question.target.response_seconds
  const resolveBy = question.target === null ? 0 : question.submittedAt + question.target.resolution_seconds
  const outcome = (deadline: number, satisfiedAt: number): SlaClockOutcome => {
    if (deadline <= 0) return 'no-target'
    if (question.withdrawn) return 'withdrawn'
    if (satisfiedAt > 0) return satisfiedAt > deadline ? 'breached' : 'attained'
    return at > deadline ? 'breached' : 'open'
  }
  return { respondBy, resolveBy, response: outcome(respondBy, question.respondedAt), resolution: outcome(resolveBy, question.resolvedAt) }
}

/** The canonical origin of a stored normalized conversation URL, or null. */
export function conversationUrlOrigin(url: string): string | null {
  try {
    const parsed = new URL(url)
    if (parsed.protocol !== 'https:') return null
    const port = parsed.port === '' || parsed.port === '443' ? '' : `:${parsed.port}`
    return `${parsed.protocol}//${parsed.hostname.toLowerCase()}${port}`
  } catch {
    return null
  }
}

export interface RoutingRequestFacts { readonly customer: string; readonly tier: string; readonly source: string }

/** First enabled match wins in authored order; a disabled rule is skipped entirely. */
export function matchRoutingRule(rules: RoutingRulesV1, facts: RoutingRequestFacts): RoutingRule | null {
  for (const rule of rules.rules ?? []) {
    if (rule.disabled === true) continue
    if (rule.match.customer !== undefined && rule.match.customer !== facts.customer) continue
    if (rule.match.tier !== undefined && rule.match.tier !== facts.tier) continue
    if (rule.match.source !== undefined && rule.match.source !== facts.source) continue
    return rule
  }
  return null
}
