import 'fake-indexeddb/auto'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { buildNotificationDeliveryWrap } from '../../test/relay-fixtures'
import { LocalSigner } from '../../test/coordinator-fixtures'
import { openManifestDatabase, type ManifestDatabase } from '../store/schema'
import { notificationDeliveryIdempotencyKey, type NotificationDeliveryV1 } from './delivery'
import { openNotificationWrap } from './delivery'
import { receiveGiftWrap } from '../store/repository'
import { ZERO_HEX_64, type NostrEvent } from '../wire/nostr-event'
import { sha256HexOfString } from '../wire/digest'

const worker = new LocalSigner(41)
const recipient = new LocalSigner(42)

const REPOSITORY = `30617:${'a'.repeat(64)}:manifest/repo`

function deliveryBase(): Omit<NotificationDeliveryV1, 'idempotency_key'> {
  return {
    schema: 'manifest.notification-delivery.v1',
    repository: REPOSITORY,
    recipient: recipient.pubkey,
    worker_identity: 'test-worker',
    source_type: 'task-operation',
    source_event_id: 'e'.repeat(64),
    source_created_at: 1_700_000_000,
    rule: 'task-assigned',
    rule_revision: 'f'.repeat(64),
    channel: 'inbox',
    subject_type: 'task',
    subject: 'task-1',
  }
}

function makeIdempotencyKey(): string {
  return sha256HexOfString(`test-key-${Math.random()}`)
}

let db: ManifestDatabase
let index = 0

beforeEach(async () => {
  index += 1
  db = await openManifestDatabase(`manifest-notification-delivery-${index}`)
})

afterEach(() => db.close())

describe('openNotificationWrap', () => {
  it('opens a real three-layer NIP-59 notification delivery wrap', async () => {
    const key = makeIdempotencyKey()
    const delivery: NotificationDeliveryV1 = { ...deliveryBase(), idempotency_key: key }
    const built = await buildNotificationDeliveryWrap(
      worker, recipient.pubkey, delivery as unknown as Record<string, unknown>,
      REPOSITORY, 'c'.repeat(64),
      { createdAt: 1_700_000_000_000, randomSeconds: () => 3_600 },
    )

    const opened = await openNotificationWrap(recipient, built.wrap)
    expect(opened).not.toBeNull()
    expect(opened!.delivery.idempotency_key).toBe(key)
    expect(opened!.delivery.recipient).toBe(recipient.pubkey)
    expect(opened!.delivery.rule).toBe('task-assigned')
    expect(opened!.delivery.channel).toBe('inbox')
    expect(opened!.rumor.kind).toBe(1900)
  })

  it('returns null for a wrap not addressed to this signer', async () => {
    const key = makeIdempotencyKey()
    const delivery: NotificationDeliveryV1 = { ...deliveryBase(), idempotency_key: key }
    const built = await buildNotificationDeliveryWrap(
      worker, recipient.pubkey, delivery as unknown as Record<string, unknown>,
      REPOSITORY, 'c'.repeat(64),
      { createdAt: 1_700_000_000_000, randomSeconds: () => 3_600 },
    )
    const outsider = new LocalSigner(99)

    const opened = await openNotificationWrap(outsider, built.wrap)
    expect(opened).toBeNull()
  })

  it('returns null for a non-1059 event', async () => {
    const nonWrap: NostrEvent = {
      kind: 1, id: ZERO_HEX_64, pubkey: worker.pubkey,
      created_at: 1_700_000_000, tags: [], content: 'hello',
      sig: ZERO_HEX_64.repeat(2),
    }
    const opened = await openNotificationWrap(recipient, nonWrap)
    expect(opened).toBeNull()
  })

  it('returns null for a ContextVM gift wrap (not a notification delivery)', async () => {
    const opened = await openNotificationWrap(recipient, {
      kind: 1059, id: 'a'.repeat(64), pubkey: worker.pubkey,
      created_at: 1_700_000_000, tags: [['p', recipient.pubkey]],
      content: 'not a real wrap', sig: ZERO_HEX_64.repeat(2),
    })
    expect(opened).toBeNull()
  })
})

describe('notificationDeliveryIdempotencyKey', () => {
  it('returns the delivery own idempotency_key', () => {
    const key = makeIdempotencyKey()
    const delivery: NotificationDeliveryV1 = { ...deliveryBase(), idempotency_key: key }
    expect(notificationDeliveryIdempotencyKey(delivery)).toBe(key)
  })

  it('throws when the key is not a lowercase 64-char hex', () => {
    const delivery: NotificationDeliveryV1 = { ...deliveryBase(), idempotency_key: 'short' }
    expect(() => notificationDeliveryIdempotencyKey(delivery)).toThrow()
  })
})

describe('receiveGiftWrap with opened delivery key', () => {
  it('coalesces two re-published wraps under the delivery idempotency key', async () => {
    const key = makeIdempotencyKey()
    const delivery: NotificationDeliveryV1 = { ...deliveryBase(), idempotency_key: key }
    const built1 = await buildNotificationDeliveryWrap(
      worker, recipient.pubkey, delivery as unknown as Record<string, unknown>,
      REPOSITORY, 'c'.repeat(64),
      { createdAt: 1_700_000_000_000, randomSeconds: () => 3_600 },
    )
    const built2 = await buildNotificationDeliveryWrap(
      worker, recipient.pubkey, delivery as unknown as Record<string, unknown>,
      REPOSITORY, 'c'.repeat(64),
      { createdAt: 1_700_000_000_100, randomSeconds: () => 4_200 },
    )
    // Different ephemeral keys → different wrap IDs.
    expect(built1.wrap.id).not.toBe(built2.wrap.id)

    const result1 = await receiveGiftWrap(db, built1.wrap, recipient.pubkey, 1_700_000_000_000, key)
    expect(result1.applied).toBe(true)

    // Same delivery, different wrap: coalesces under the delivery's idempotency key.
    const result2 = await receiveGiftWrap(db, built2.wrap, recipient.pubkey, 1_700_000_000_100, key)
    expect(result2.applied).toBe(false)
    expect(result2.reason).toBe('already received')
  })

  it('allows different deliveries through without collision', async () => {
    const key1 = makeIdempotencyKey()
    const key2 = makeIdempotencyKey()
    expect(key1).not.toBe(key2)

    const delivery1: NotificationDeliveryV1 = { ...deliveryBase(), idempotency_key: key1 }
    const delivery2: NotificationDeliveryV1 = { ...deliveryBase(), idempotency_key: key2 }

    const built1 = await buildNotificationDeliveryWrap(
      worker, recipient.pubkey, delivery1 as unknown as Record<string, unknown>,
      REPOSITORY, 'c'.repeat(64),
      { createdAt: 1_700_000_000_000, randomSeconds: () => 3_600 },
    )
    const built2 = await buildNotificationDeliveryWrap(
      worker, recipient.pubkey, delivery2 as unknown as Record<string, unknown>,
      REPOSITORY, 'c'.repeat(64),
      { createdAt: 1_700_000_000_000, randomSeconds: () => 3_600 },
    )

    const result1 = await receiveGiftWrap(db, built1.wrap, recipient.pubkey, 1_700_000_000_000, key1)
    const result2 = await receiveGiftWrap(db, built2.wrap, recipient.pubkey, 1_700_000_000_000, key2)
    expect(result1.applied).toBe(true)
    expect(result2.applied).toBe(true)
  })
})