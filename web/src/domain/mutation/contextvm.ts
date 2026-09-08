import { encodeGoJson } from '../wire/canonical-json'
import { computeEventId } from '../nostr/serialize'
import { isHex64, WireError, type JsonObject, type JsonValue } from '../wire/types'
import { ZERO_HEX_128, ZERO_HEX_64, type NostrEvent } from '../wire/nostr-event'
import { descriptorFor } from './registry'

/**
 * The kind-25910 ContextVM intent.
 *
 * This is built exactly as the CLI transport builds it, because it is the same
 * command: a JSON-RPC 2.0 request whose id is the caller's nanosecond clock,
 * carried in a rumor tagged with the recipient, the method, its domain and op,
 * and the intent schema. The coordinator identifies a command by these bytes,
 * so "close enough" means a command that is either refused or -- worse --
 * accepted as a different one.
 */

export const KIND_CONTEXTVM_INTENT = 25910
export const KIND_SEAL = 13
export const KIND_STORED_GIFT_WRAP = 1059
export const KIND_EPHEMERAL_GIFT_WRAP = 21059
export const INTENT_SCHEMA_TAG = 'cascadia.task.v1'
export const JSONRPC_VERSION = '2.0'

/**
 * How far before its real instant a NIP-59 wrap may claim to have been created,
 * and therefore how far back a response query must look.
 *
 * NIP-59 requires the sender to randomize the seal and wrap `created_at` into
 * the past so the envelope cannot be correlated by timing. A waiter that asked
 * for responses since its own command was told there were none, waited out its
 * whole timeout, and reported a definitive rejection as an ambiguous timeout.
 * This window is not a freshness policy and not an ordering: it only bounds how
 * much history is scanned. Correlation is proved by the decrypted rumor's tags.
 */
export const GIFT_WRAP_TIMESTAMP_WINDOW_SECONDS = 86_400

export function giftWrapSince(observed: number): number {
  return observed > GIFT_WRAP_TIMESTAMP_WINDOW_SECONDS
    ? observed - GIFT_WRAP_TIMESTAMP_WINDOW_SECONDS
    : 0
}

export interface BuiltIntent {
  /** The unsigned rumor, with its id computed but no signature. */
  readonly rumor: NostrEvent
  /** The JSON-RPC correlation id, as a decimal string. */
  readonly correlationId: string
  readonly method: string
}

export interface IntentInput {
  readonly cliOperation: string
  readonly recipient: string
  readonly params: Readonly<Record<string, JsonValue | undefined>>
  readonly callerPubkey: string
  /** Whole milliseconds; the JSON-RPC id is the nanosecond value. */
  readonly nowMs: number
}

/**
 * Builds the intent rumor.
 *
 * The rumor is unsigned by design: NIP-59 puts the caller's authorization in the
 * signed seal, and a separately signed rumor would be a publishable command in
 * its own right. The id is still computed, because the coordinator's journal and
 * this client's queue both identify the command by it.
 */
export function buildContextVMIntent(input: IntentInput): BuiltIntent {
  const descriptor = descriptorFor(input.cliOperation)
  const recipient = input.recipient.trim().toLowerCase()
  if (!isHex64(recipient)) {
    throw new WireError('recipient', 'the coordinator must be a lowercase public key')
  }
  if (!isHex64(input.callerPubkey)) {
    throw new WireError('caller', 'the caller must be a lowercase public key')
  }
  const [domain, op] = descriptor.method.split('/')
  if (domain === undefined || op === undefined || domain === '' || op === '') {
    throw new WireError('method', 'method must be <domain>/<op>')
  }

  const params: JsonObject = {}
  for (const key of Object.keys(input.params).sort()) {
    const value = input.params[key]
    if (value !== undefined) {
      params[key] = value
    }
  }
  for (const required of descriptor.required) {
    if (params[required] === undefined) {
      // A missing required parameter is refused before signing, never after:
      // a signed command the coordinator will reject has still been published.
      throw new WireError('params', `${descriptor.cliOperation} requires ${required}`)
    }
  }
  const declared = new Set([...descriptor.required, ...descriptor.optional])
  for (const key of Object.keys(params)) {
    if (!declared.has(key)) {
      throw new WireError('params', `${descriptor.cliOperation} does not declare ${JSON.stringify(key)}`)
    }
  }

  const correlationId = String(BigInt(Math.trunc(input.nowMs)) * 1_000_000n)
  const content = `{"jsonrpc":${JSON.stringify(JSONRPC_VERSION)},"id":${correlationId},"method":${JSON.stringify(
    descriptor.method,
  )},"params":${encodeGoJson(params)}}`

  const rumor: NostrEvent = {
    kind: KIND_CONTEXTVM_INTENT,
    id: ZERO_HEX_64,
    pubkey: input.callerPubkey,
    created_at: Math.floor(input.nowMs / 1000),
    tags: [
      ['p', recipient],
      ['method', descriptor.method],
      ['domain', domain],
      ['op', op],
      ['schema', INTENT_SCHEMA_TAG],
    ],
    content,
    sig: ZERO_HEX_128,
  }
  return { rumor: { ...rumor, id: computeEventId(rumor) }, correlationId, method: descriptor.method }
}

export interface ContextVMResponseBody {
  readonly correlationId: string
  readonly result: string | null
  readonly error: { readonly code: number; readonly message: string; readonly data: string | null } | null
}

/**
 * Decodes a response rumor and proves it answers this command.
 *
 * Correlation is the decrypted rumor's own `e`/`correlation`/`request` tags or
 * its JSON-RPC id -- never the outer timestamp, which NIP-59 deliberately
 * randomizes.
 */
export function matchContextVMResponse(
  command: BuiltIntent,
  candidate: NostrEvent,
): ContextVMResponseBody | null {
  if (candidate.kind !== KIND_CONTEXTVM_INTENT) {
    return null
  }
  let correlated = false
  for (const tag of candidate.tags) {
    if (tag.length < 2) {
      continue
    }
    const [name, value] = tag as [string, string]
    if (name === 'e' && value === command.rumor.id) {
      correlated = true
      break
    }
    if ((name === 'correlation' || name === 'request') && value === command.correlationId) {
      correlated = true
      break
    }
  }
  let body: Record<string, unknown>
  try {
    body = JSON.parse(candidate.content) as Record<string, unknown>
  } catch {
    return null
  }
  if (!correlated && rawId(body['id']) !== command.correlationId) {
    return null
  }
  const hasResult = body['result'] !== undefined && body['result'] !== null
  const rawError = body['error']
  const hasError = rawError !== undefined && rawError !== null
  if (!hasResult && !hasError) {
    return null
  }
  return {
    correlationId: rawId(body['id']),
    result: hasResult ? encodeGoJson(body['result'] as JsonValue) : null,
    error: hasError ? decodeError(rawError) : null,
  }
}

function rawId(value: unknown): string {
  if (typeof value === 'number') {
    return String(value)
  }
  if (typeof value === 'string') {
    return value
  }
  return ''
}

function decodeError(raw: unknown): { code: number; message: string; data: string | null } {
  if (typeof raw === 'object' && raw !== null && !Array.isArray(raw)) {
    const source = raw as Record<string, unknown>
    const message = typeof source['message'] === 'string' ? source['message'] : JSON.stringify(raw)
    return {
      code: typeof source['code'] === 'number' ? source['code'] : 0,
      message,
      data: source['data'] === undefined ? null : encodeGoJson(source['data'] as JsonValue),
    }
  }
  return { code: 0, message: typeof raw === 'string' ? raw : JSON.stringify(raw), data: null }
}

/**
 * Stable refusal codes from the coordinator error data (ConflictError.Reason).
 *
 * These codes determine the TS RemoteRefusal classification. They are the
 * authoritative machine field; the message is human-readable.
 */
const CONFLICT_REASON_CODES = new Set([
  'stale_revision',
  'stale_frontier',
  'already_exists',
  'already_claimed',
  'generation_stale',
  'hierarchy_stale',
  'projection_stale',
  'rotation_required',
  'incomplete_recipient_evidence',
  'recipient_set_mismatch',
  'ambiguous_identifier',
])

const NOT_FOUND_REASON_CODES = new Set([
  'task_not_found',
  'not_found',
])

const INCOMPLETE_REASON_CODES = new Set([
  'incomplete',
  'evidence_incomplete',
])

/**
 * Classifies an authoritative refusal.
 *
 * A conflict is distinguishable from a policy rejection because they call for
 * different actions: a conflict means refresh and retry against the current
 * revision, a rejection means the authority said no.
 *
 * Priority:
 * 1. The coordinator's `data.reason` field (if present) — typed machine field.
 * 2. The JSON-RPC numeric `code` — 409 = CAS/lease conflict.
 * 3. Substring matching on the `message` — DEPRECATED: retained for
 *    compatibility with pre-migration coordinators that do not include a
 *    structured reason in the error data.
 */
export type RemoteRefusal = 'conflict' | 'not-found' | 'incomplete' | 'rejected'

export const CONFLICT_ERROR_CODE = 409

export function classifyRefusal(message: string, code: number, data?: string | null): RemoteRefusal {
  if (data) {
    try {
      const parsed = JSON.parse(data) as Record<string, unknown>
      const reason = typeof parsed['reason'] === 'string' ? (parsed['reason'] as string) : ''
      if (CONFLICT_REASON_CODES.has(reason)) {
        return 'conflict'
      }
      if (NOT_FOUND_REASON_CODES.has(reason)) {
        return 'not-found'
      }
      if (INCOMPLETE_REASON_CODES.has(reason)) {
        return 'incomplete'
      }
      if (reason) {
        return 'rejected'
      }
    } catch {
      // Structured data unparseable; fall through to substring matching.
    }
  }
  if (code === CONFLICT_ERROR_CODE) {
    return 'conflict'
  }
  // DEPRECATED: substring matching retained for compatibility with
  // pre-migration coordinators. Remove once all coordinators include a
  // structured `reason` in the error data.
  const lower = message.toLowerCase()
  if (lower.includes('conflict') || lower.includes('stale') || lower.includes('already_claimed')) {
    return 'conflict'
  }
  if (lower.includes('not found')) {
    return 'not-found'
  }
  if (lower.includes('incomplete')) {
    return 'incomplete'
  }
  return 'rejected'
}
