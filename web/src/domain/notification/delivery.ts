import type { NostrEvent } from '../wire/nostr-event'
import type { Signer } from '../auth/signer'
import { isLowerHex } from '../protocol/coordinates'
import { decodeOperationEnvelope } from '../protocol/operation-envelope'
import { unwrapGiftWrap } from '../mutation/nip59'
import { JsonNumber, type JsonObject } from '../wire/types'

export const SCHEMA_NOTIFICATION_DELIVERY_V1 = 'manifest.notification-delivery.v1'

export interface NotificationDeliveryV1 {
  readonly schema: string
  readonly repository: string
  readonly recipient: string
  readonly worker_identity: string
  readonly source_type: string
  readonly source_event_id: string
  readonly source_created_at: number
  readonly rule: string
  readonly rule_revision: string
  readonly channel: string
  readonly target_ref?: string
  readonly subject_type: string
  readonly subject: string
  readonly team?: string
  readonly idempotency_key: string
}

export interface OpenedNotificationDelivery {
  readonly delivery: NotificationDeliveryV1
  readonly rumor: NostrEvent
}

function fieldString(source: JsonObject | undefined, name: string): string {
  if (source === undefined) return ''
  const raw = source[name]
  if (typeof raw === 'string') return raw
  return ''
}

function fieldNumber(source: JsonObject | undefined, name: string): number {
  if (source === undefined) return 0
  const raw = source[name]
  if (typeof raw === 'number') return raw
  if (raw instanceof JsonNumber) return raw.valueOf()
  return 0
}

/**
 * Extracts a NotificationDeliveryV1 from the rumor of an opened gift wrap.
 *
 * The rumor is already authenticated by NIP-59 unwrap (seal signature + NIP-44
 * decryption), so this validates only what identifies the delivery: schema,
 * recipient, and idempotency key.
 */
export function decodeNotificationDelivery(rumor: NostrEvent): NotificationDeliveryV1 | null {
  let envelope
  try {
    envelope = decodeOperationEnvelope(rumor.content)
  } catch {
    return null
  }
  if (envelope.domain !== 'notification' || envelope.op !== 'notification/deliver') {
    return null
  }
  if (envelope.value === undefined || envelope.value === null) return null
  const value = typeof envelope.value === 'object' && !Array.isArray(envelope.value) && !(envelope.value instanceof JsonNumber)
    ? envelope.value as JsonObject
    : undefined
  if (value === undefined) return null

  const schema = fieldString(value, 'schema')
  if (schema !== SCHEMA_NOTIFICATION_DELIVERY_V1) return null

  const idempotencyKey = fieldString(value, 'idempotency_key')
  if (!isLowerHex(idempotencyKey, 32)) return null

  const recipient = fieldString(value, 'recipient')
  if (!isLowerHex(recipient, 32)) return null

  const sourceEventId = fieldString(value, 'source_event_id')
  if (!isLowerHex(sourceEventId, 32)) return null

  const sourceCreatedAt = fieldNumber(value, 'source_created_at')
  const ruleRevision = fieldString(value, 'rule_revision')
  if (!isLowerHex(ruleRevision, 32)) return null

  const targetRef = fieldString(value, 'target_ref')
  const team = fieldString(value, 'team')

  return {
    schema,
    repository: fieldString(value, 'repository'),
    recipient,
    worker_identity: fieldString(value, 'worker_identity'),
    source_type: fieldString(value, 'source_type'),
    source_event_id: sourceEventId,
    source_created_at: sourceCreatedAt,
    rule: fieldString(value, 'rule'),
    rule_revision: ruleRevision,
    channel: fieldString(value, 'channel'),
    ...(targetRef !== '' ? { target_ref: targetRef } : {}),
    subject_type: fieldString(value, 'subject_type'),
    subject: fieldString(value, 'subject'),
    ...(team !== '' ? { team } : {}),
    idempotency_key: idempotencyKey,
  }
}

/**
 * Opens a notification delivery gift wrap.
 *
 * Operates on layer 3 (gift wrap, kind 1059) and returns the delivery. Every
 * layer is checked: the wrap must decrypt, the seal must verify, and the
 * rumor must be a well-formed notification/deliver operation.
 */
export async function openNotificationWrap(
  signer: Signer,
  wrap: NostrEvent,
): Promise<OpenedNotificationDelivery | null> {
  const rumor = await unwrapGiftWrap(signer, wrap)
  if (rumor === null) return null
  const delivery = decodeNotificationDelivery(rumor)
  if (delivery === null) return null
  return { delivery, rumor }
}

/**
 * The delivery's own idempotency key, which the worker sealed inside the
 * NIP-59 envelope. After opening, this replaces the wrap-id-based key so
 * that a re-published delivery (different ephemeral key → different wrap ID)
 * coalesces into the same inbox row.
 *
 * S9: the Go side coalesces on this key after unwrapping. The web side must
 * do the same once the delivery is opened via the signer.
 */
export function notificationDeliveryIdempotencyKey(delivery: NotificationDeliveryV1): string {
  if (!isLowerHex(delivery.idempotency_key, 32)) {
    throw new Error('delivery idempotency_key must be a lowercase 64-character hex')
  }
  return delivery.idempotency_key
}