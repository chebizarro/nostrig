import { generateSecretKey, getPublicKey, nip44 } from 'nostr-tools'
import { bytesToHex } from '@noble/hashes/utils'
import { schnorr } from '@noble/curves/secp256k1'
import { computeEventId } from '../../src/domain/nostr/serialize'
import { ZERO_HEX_128, ZERO_HEX_64, type NostrEvent } from '../../src/domain/wire/nostr-event'
import { KIND_CONTEXTVM_INTENT, KIND_SEAL, KIND_STORED_GIFT_WRAP } from '../../src/domain/mutation/contextvm'
import { buildCheckpointEvent, TestSigner } from '../../src/test/relay-fixtures'

/**
 * A live relay harness.
 *
 * Everything here talks to a real `nostr-rs-relay` over a real socket with real
 * signatures. What it does *not* replace is `manifest serve`: the Go acceptance
 * suite owns the coordinator's handler semantics, and duplicating that ceremony
 * from a browser test would prove less while breaking more. What this proves is
 * the part only a browser can prove -- that the wire path works end to end from
 * a page: publish, discover, materialize, sign, wrap, publish, correlate,
 * unwrap.
 */
export const LIVE_RELAY_URL = process.env['MANIFEST_WEB_E2E_RELAY'] ?? 'ws://127.0.0.1:18080'

export async function relayReachable(url = LIVE_RELAY_URL, timeoutMs = 3_000): Promise<boolean> {
  return new Promise((resolve) => {
    let settled = false
    const finish = (value: boolean) => {
      if (!settled) {
        settled = true
        resolve(value)
      }
    }
    try {
      const socket = new WebSocket(url)
      const timer = setTimeout(() => {
        socket.close()
        finish(false)
      }, timeoutMs)
      socket.addEventListener('open', () => {
        clearTimeout(timer)
        socket.close()
        finish(true)
      })
      socket.addEventListener('error', () => {
        clearTimeout(timer)
        finish(false)
      })
    } catch {
      finish(false)
    }
  })
}

function sign(secret: Uint8Array, event: Omit<NostrEvent, 'id' | 'sig' | 'pubkey'>): NostrEvent {
  const unsigned: NostrEvent = {
    ...event,
    pubkey: bytesToHex(schnorr.getPublicKey(secret)),
    id: ZERO_HEX_64,
    sig: ZERO_HEX_128,
  }
  const id = computeEventId(unsigned)
  return { ...unsigned, id, sig: bytesToHex(schnorr.sign(id, secret)) }
}

/** Publishes an event and waits for the relay's own OK verdict. */
export async function publishToRelay(url: string, event: NostrEvent): Promise<void> {
  await new Promise<void>((resolve, reject) => {
    const socket = new WebSocket(url)
    const timer = setTimeout(() => {
      socket.close()
      reject(new Error('relay did not acknowledge the publication'))
    }, 8_000)
    socket.addEventListener('open', () => socket.send(JSON.stringify(['EVENT', event])))
    socket.addEventListener('message', (message) => {
      const frame = JSON.parse(String(message.data)) as unknown[]
      if (frame[0] === 'OK' && frame[1] === event.id) {
        clearTimeout(timer)
        socket.close()
        if (frame[2] === true) {
          resolve()
        } else {
          reject(new Error(`relay refused the event: ${String(frame[3])}`))
        }
      }
    })
    socket.addEventListener('error', () => {
      clearTimeout(timer)
      reject(new Error('relay socket error'))
    })
  })
}

export function seedCheckpoint(taskId: string, createdAt: number): NostrEvent {
  return buildCheckpointEvent(new TestSigner(64), { taskId, createdAt })
}

/**
 * A coordinator process, on the real relay.
 *
 * It subscribes to gift wraps addressed to itself, opens them properly, and
 * answers with a correlated wrapped response stamped into the past exactly as
 * NIP-59 requires. That last detail is the point: a client that queried for
 * responses since its own command would never see this answer.
 */
export class LiveCoordinator {
  readonly secret: Uint8Array
  readonly pubkey: string
  private socket: WebSocket | null = null
  readonly handled: string[] = []

  constructor(seed = 91) {
    this.secret = new Uint8Array(32).fill(seed)
    this.pubkey = bytesToHex(schnorr.getPublicKey(this.secret))
  }

  async start(url = LIVE_RELAY_URL): Promise<void> {
    await new Promise<void>((resolve, reject) => {
      const socket = new WebSocket(url)
      this.socket = socket
      const timer = setTimeout(() => reject(new Error('coordinator could not reach the relay')), 8_000)
      socket.addEventListener('open', () => {
        clearTimeout(timer)
        socket.send(
          JSON.stringify(['REQ', 'coordinator', { kinds: [KIND_STORED_GIFT_WRAP], '#p': [this.pubkey] }]),
        )
        resolve()
      })
      socket.addEventListener('error', () => {
        clearTimeout(timer)
        reject(new Error('coordinator socket error'))
      })
      socket.addEventListener('message', (message) => {
        const frame = JSON.parse(String(message.data)) as unknown[]
        if (frame[0] === 'EVENT' && frame[1] === 'coordinator') {
          void this.answer(frame[2] as NostrEvent)
        }
      })
    })
  }

  stop(): void {
    this.socket?.close()
    this.socket = null
  }

  private async answer(wrap: NostrEvent): Promise<void> {
    if (this.handled.includes(wrap.id)) {
      return
    }
    this.handled.push(wrap.id)
    let rumor: NostrEvent
    try {
      const sealJson = nip44.decrypt(wrap.content, nip44.getConversationKey(this.secret, wrap.pubkey))
      const seal = JSON.parse(sealJson) as NostrEvent
      const rumorJson = nip44.decrypt(seal.content, nip44.getConversationKey(this.secret, seal.pubkey))
      rumor = JSON.parse(rumorJson) as NostrEvent
    } catch {
      return
    }
    if (rumor.kind !== KIND_CONTEXTVM_INTENT) {
      return
    }
    const request = JSON.parse(rumor.content) as { id: number | string; method: string }
    const responseRumor = {
      kind: KIND_CONTEXTVM_INTENT,
      pubkey: this.pubkey,
      created_at: rumor.created_at,
      tags: [
        ['p', rumor.pubkey],
        ['e', rumor.id],
        ['correlation', String(request.id)],
      ],
      content: JSON.stringify({
        jsonrpc: '2.0',
        id: request.id,
        result: { ok: true, method: request.method },
      }),
    }
    const rumorId = computeEventId({ ...responseRumor, id: ZERO_HEX_64, sig: ZERO_HEX_128 })
    const seal = sign(this.secret, {
      kind: KIND_SEAL,
      created_at: rumor.created_at,
      tags: [],
      content: nip44.encrypt(
        JSON.stringify({ ...responseRumor, id: rumorId }),
        nip44.getConversationKey(this.secret, rumor.pubkey),
      ),
    })
    const ephemeral = generateSecretKey()
    // Stamped eleven hours into the past, as NIP-59 requires. A naive `since`
    // would never find it.
    const wrapped = sign(ephemeral, {
      kind: KIND_STORED_GIFT_WRAP,
      created_at: Math.floor(Date.now() / 1000) - 11 * 3600,
      tags: [['p', rumor.pubkey]],
      content: nip44.encrypt(
        JSON.stringify(seal),
        nip44.getConversationKey(ephemeral, rumor.pubkey),
      ),
    })
    void getPublicKey(ephemeral)
    await publishToRelay(LIVE_RELAY_URL, wrapped)
  }
}
