import type { UnsignedEvent } from '../auth/signer'
import { encodeGoJson, parseStrictJson } from '../wire/canonical-json'
import { isLowerHex, assertRepositoryCoordinate, KIND_PRESENCE, utf8Length } from './coordinates'
import { tagValues, type NostrEvent } from '../wire/nostr-event'

export const SCHEMA_PRESENCE_V1 = 'manifest.presence.v1'
export const MAX_PRESENCE_BYTES = 16 << 10
export const MAX_PRESENCE_RECIPIENTS = 32
export const MAX_PRESENCE_FRONTIER = 1024

export type PresenceOperation = 'viewing' | 'typing' | 'frontier'

export interface Presence {
  readonly schema: typeof SCHEMA_PRESENCE_V1
  readonly op: PresenceOperation
  readonly scope: string
  readonly target?: string
  readonly recipients?: readonly string[]
  readonly frontier?: readonly string[]
  readonly expires_at: number
}

export type PresenceDisplayReason =
  | 'display'
  | 'frontier-not-displayable'
  | 'created-at-future'
  | 'created-at-past'
  | 'expired'
  | 'expiry-not-after-created-at'
  | 'expiry-too-long'
  | 'active-root-not-recipient'
  | 'signer-not-readable'
  | 'repository-mismatch'
  | 'target-not-visible'

export interface PresenceDisplayContext {
  readonly receiptAt: number
  readonly configuredRepository: string
  readonly readableRoots: readonly string[]
  readonly visibleTaskIds: readonly string[]
  /** Resolves the event signing key using the current signed authority cut. */
  readonly rootForSigner?: (signer: string) => string | null
}

export interface PresenceDisplayDecision {
  readonly display: boolean
  readonly reason: PresenceDisplayReason
  readonly presence: Presence
  readonly rootPubkey: string | null
}

function invalid(message: string): never {
  throw new Error(`invalid manifest protocol event: ${message}`)
}

function strings(value: unknown, field: string): string[] {
  if (!Array.isArray(value) || !value.every((entry) => typeof entry === 'string')) {
    invalid(`decode presence content: ${field} must be an array of strings`)
  }
  return [...value] as string[]
}

function sameStringSet(left: readonly string[], right: readonly string[]): boolean {
  if (left.length !== right.length || new Set(left).size !== left.length || new Set(right).size !== right.length) return false
  if (left.some((value) => value === '') || right.some((value) => value === '')) return false
  const wanted = new Set(right)
  return left.every((value) => wanted.has(value))
}

function requireSingleTag(event: NostrEvent, name: string, expected: string): void {
  const values = tagValues(event, name)
  if (values.length !== 1 || values[0] !== expected) {
    invalid(`tag ${JSON.stringify(name)} must occur once and equal ${JSON.stringify(expected)}`)
  }
}

function requireTagSet(event: NostrEvent, name: string, expected: readonly string[]): void {
  if (!sameStringSet(tagValues(event, name), expected)) invalid(`tag ${JSON.stringify(name)} values do not agree with content`)
}

function requireManifestTopic(event: NostrEvent): void {
  const values = tagValues(event, 't').filter((value) => value.startsWith('manifest:'))
  if (values.length !== 1 || values[0] !== 'manifest:presence') {
    invalid('manifest t tag must occur once and equal "manifest:presence"')
  }
}

export function canonicalPresence(presence: Presence): Presence {
  return {
    schema: SCHEMA_PRESENCE_V1,
    op: presence.op,
    scope: presence.scope,
    ...(presence.target === undefined || presence.target === '' ? {} : { target: presence.target }),
    ...(presence.recipients === undefined || presence.recipients.length === 0 ? {} : { recipients: [...presence.recipients] }),
    ...(presence.frontier === undefined || presence.frontier.length === 0 ? {} : { frontier: [...presence.frontier] }),
    expires_at: presence.expires_at,
  }
}

export function presenceJson(presence: Presence): string {
  return encodeGoJson(canonicalPresence(presence) as never)
}

export function validatePresenceEvent(event: NostrEvent): Presence {
  if (event.kind !== KIND_PRESENCE) invalid(`unexpected kind ${event.kind}, expected ${KIND_PRESENCE}`)
  if (utf8Length(event.content) === 0 || utf8Length(event.content) > MAX_PRESENCE_BYTES) {
    invalid(`kind 20900 content must be 1..${MAX_PRESENCE_BYTES} bytes`)
  }
  let decoded: unknown
  try {
    decoded = parseStrictJson(event.content, true)
  } catch (error) {
    invalid(`decode presence content: ${(error as Error).message}`)
  }
  if (typeof decoded !== 'object' || decoded === null || Array.isArray(decoded)) {
    invalid('decode presence content: expected an object')
  }
  const body = decoded as Record<string, unknown>
  const known = new Set(['schema', 'op', 'scope', 'target', 'recipients', 'frontier', 'expires_at'])
  for (const key of Object.keys(body)) {
    if (!known.has(key)) invalid(`decode presence content: json: unknown field ${JSON.stringify(key)}`)
  }
  const schema = body['schema']
  if (schema !== SCHEMA_PRESENCE_V1) {
    if (typeof schema !== 'string') invalid('decode presence content: schema must be a string')
    throw new Error(`unsupported manifest schema: ${JSON.stringify(schema)}`)
  }
  const op = body['op']
  if (op !== 'viewing' && op !== 'typing' && op !== 'frontier') {
    invalid(`unknown presence operation ${JSON.stringify(op)}`)
  }
  if (typeof body['scope'] !== 'string') invalid('decode presence content: scope must be a string')
  const scope = body['scope']
  try {
    assertRepositoryCoordinate(scope)
  } catch (error) {
    invalid(`scope: ${(error as Error).message}`)
  }
  const target = body['target'] === undefined ? '' : body['target']
  if (typeof target !== 'string') invalid('decode presence content: target must be a string')
  const recipients = body['recipients'] === undefined ? [] : strings(body['recipients'], 'recipients')
  const frontier = body['frontier'] === undefined ? [] : strings(body['frontier'], 'frontier')
  const expiresAt = body['expires_at']
  if (typeof expiresAt !== 'number' || !Number.isSafeInteger(expiresAt)) invalid('decode presence content: expires_at must be an integer')
  if (expiresAt <= 0) invalid('expires_at must be positive')
  if (recipients.length > MAX_PRESENCE_RECIPIENTS || new Set(recipients).size !== recipients.length) {
    invalid(`recipients must be unique and at most ${MAX_PRESENCE_RECIPIENTS}`)
  }
  for (const recipient of recipients) if (!isLowerHex(recipient, 32)) invalid('recipient must be a pubkey')
  if (frontier.length > MAX_PRESENCE_FRONTIER || frontier.some((id, index) => !isLowerHex(id, 32) || (index > 0 && frontier[index - 1]! >= id))) {
    invalid('frontier must be sorted unique event IDs')
  }
  if (op === 'frontier' && frontier.length === 0) invalid('frontier presence requires a non-empty frontier')
  if (op !== 'frontier' && target === '') invalid('viewing and typing presence require a target')

  requireSingleTag(event, 's', schema)
  requireManifestTopic(event)
  requireSingleTag(event, 'o', op)
  requireTagSet(event, 'a', [scope])
  requireTagSet(event, 'p', recipients)
  return canonicalPresence({ schema, op, scope, ...(target === '' ? {} : { target }), ...(recipients.length === 0 ? {} : { recipients }), ...(frontier.length === 0 ? {} : { frontier }), expires_at: expiresAt })
}

export function presenceDisplayDecision(event: NostrEvent, context: PresenceDisplayContext): PresenceDisplayDecision {
  const presence = validatePresenceEvent(event)
  const root = context.rootForSigner?.(event.pubkey) ?? event.pubkey ?? null
  const refuse = (reason: Exclude<PresenceDisplayReason, 'display'>): PresenceDisplayDecision => ({ display: false, reason, presence, rootPubkey: root })
  if (presence.op === 'frontier') return refuse('frontier-not-displayable')
  if (event.created_at > context.receiptAt + 30) return refuse('created-at-future')
  if (event.created_at < context.receiptAt - 120) return refuse('created-at-past')
  if (presence.expires_at <= context.receiptAt) return refuse('expired')
  if (presence.expires_at <= event.created_at) return refuse('expiry-not-after-created-at')
  if (presence.expires_at > event.created_at + 120) return refuse('expiry-too-long')
  if (root === null || presence.recipients?.filter((recipient) => recipient === root).length !== 1) return refuse('active-root-not-recipient')
  if (!context.readableRoots.includes(root)) return refuse('signer-not-readable')
  if (presence.scope !== context.configuredRepository) return refuse('repository-mismatch')
  if (presence.target === undefined || !context.visibleTaskIds.includes(presence.target)) return refuse('target-not-visible')
  return { display: true, reason: 'display', presence, rootPubkey: root }
}

export function unsignedPresence(presence: Presence, createdAt: number): UnsignedEvent {
  const body = canonicalPresence(presence)
  return {
    kind: KIND_PRESENCE,
    created_at: createdAt,
    tags: [
      ['s', SCHEMA_PRESENCE_V1],
      ['t', 'manifest:presence'],
      ['o', body.op],
      ['a', body.scope],
      ...(body.recipients ?? []).map((recipient) => ['p', recipient] as const),
    ],
    content: presenceJson(body),
  }
}
