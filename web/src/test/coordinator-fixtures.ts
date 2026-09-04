import { generateSecretKey, getPublicKey, nip44 } from 'nostr-tools'
import { bytesToHex } from '@noble/hashes/utils'
import { schnorr } from '@noble/curves/secp256k1'
import { computeEventId } from '../domain/nostr/serialize'
import { ZERO_HEX_128, ZERO_HEX_64, type NostrEvent } from '../domain/wire/nostr-event'
import { KIND_CONTEXTVM_INTENT, KIND_SEAL, KIND_STORED_GIFT_WRAP } from '../domain/mutation/contextvm'
import type { Signer, UnsignedEvent } from '../domain/auth/signer'
import type { FilterSet } from '../domain/nostr/filter'
import type { Publisher, PublishOutcome } from '../domain/mutation/transport'

/**
 * A local signer standing in for a NIP-07 extension.
 *
 * It holds a key the way an extension does -- outside the code under test -- so
 * the envelope is really produced by somebody else's signature, not by the
 * application reaching for a secret it should not have.
 */
export class LocalSigner implements Signer {
  readonly kind = 'nip07' as const
  readonly label = 'test key'
  readonly pubkey: string
  private readonly secret: Uint8Array

  constructor(seed: number) {
    this.secret = new Uint8Array(32).fill(seed)
    this.pubkey = bytesToHex(schnorr.getPublicKey(this.secret))
  }

  async sign(event: UnsignedEvent): Promise<NostrEvent> {
    const unsigned: NostrEvent = {
      kind: event.kind,
      id: ZERO_HEX_64,
      pubkey: this.pubkey,
      created_at: event.created_at,
      tags: event.tags,
      content: event.content,
      sig: ZERO_HEX_128,
    }
    const id = computeEventId(unsigned)
    return { ...unsigned, id, sig: bytesToHex(schnorr.sign(id, this.secret)) }
  }

  async nip44Encrypt(peerPubkey: string, plaintext: string): Promise<string> {
    return nip44.encrypt(plaintext, nip44.getConversationKey(this.secret, peerPubkey))
  }

  async nip44Decrypt(peerPubkey: string, ciphertext: string): Promise<string> {
    return nip44.decrypt(ciphertext, nip44.getConversationKey(this.secret, peerPubkey))
  }

  async disconnect(): Promise<void> {}
}

export type CoordinatorBehaviour =
  | { readonly kind: 'accept'; readonly result?: unknown }
  | { readonly kind: 'conflict'; readonly message?: string }
  | { readonly kind: 'reject'; readonly message: string; readonly code?: number }
  | { readonly kind: 'silent' }

/**
 * A coordinator that really opens the envelope.
 *
 * It decrypts the wrap, decrypts the seal, reads the rumor, and answers with a
 * correlated wrapped response addressed back to the caller. That matters: a
 * stub that matched on the outer event would have hidden the timestamp-window
 * bug entirely, because the bug is that a naive `since` never finds the answer.
 */
export class FakeCoordinator implements Publisher {
  readonly signer: LocalSigner
  readonly pubkey: string
  behaviour: CoordinatorBehaviour = { kind: 'accept' }
  publishOutcome: PublishOutcome | null = null
  readonly published: NostrEvent[] = []
  readonly subscriptions: { set: FilterSet; onEvent: (event: NostrEvent) => void }[] = []
  /** Wall clock the coordinator stamps its wrap with, randomized into the past. */
  responseWrapCreatedAt = 0

  constructor(seed = 77) {
    this.signer = new LocalSigner(seed)
    this.pubkey = this.signer.pubkey
  }

  subscribe(set: FilterSet, onEvent: (event: NostrEvent) => void): () => void {
    const record = { set, onEvent }
    this.subscriptions.push(record)
    return () => {
      const index = this.subscriptions.indexOf(record)
      if (index >= 0) {
        this.subscriptions.splice(index, 1)
      }
    }
  }

  async publish(event: NostrEvent): Promise<PublishOutcome> {
    this.published.push(event)
    if (this.publishOutcome !== null) {
      return this.publishOutcome
    }
    if (this.behaviour.kind !== 'silent') {
      // Answer after the caller's waiter is already listening, exactly as a
      // real coordinator would: the waiter is opened before publication.
      void this.answer(event)
    }
    return { kind: 'accepted', relays: ['wss://relay.a'] }
  }

  private async answer(wrap: NostrEvent): Promise<void> {
    const rumor = await this.open(wrap)
    if (rumor === null) {
      return
    }
    const request = JSON.parse(rumor.content) as { id: number | string }
    const behaviour = this.behaviour
    let body: Record<string, unknown>
    if (behaviour.kind === 'accept') {
      body = { jsonrpc: '2.0', id: request.id, result: behaviour.result ?? { ok: true } }
    } else if (behaviour.kind === 'conflict') {
      body = {
        jsonrpc: '2.0',
        id: request.id,
        error: { code: 409, message: behaviour.message ?? 'stale base revision: conflict' },
      }
    } else if (behaviour.kind === 'reject') {
      body = {
        jsonrpc: '2.0',
        id: request.id,
        error: { code: behaviour.code ?? -32602, message: behaviour.message },
      }
    } else {
      return
    }

    const responseRumor: NostrEvent = {
      kind: KIND_CONTEXTVM_INTENT,
      id: ZERO_HEX_64,
      pubkey: this.pubkey,
      created_at: rumor.created_at,
      tags: [
        ['p', rumor.pubkey],
        ['e', rumor.id],
        ['correlation', String(request.id)],
      ],
      content: JSON.stringify(body),
      sig: ZERO_HEX_128,
    }
    const withId = { ...responseRumor, id: computeEventId(responseRumor) }
    const wrapped = await this.wrapFor(rumor.pubkey, withId)
    for (const subscription of [...this.subscriptions]) {
      subscription.onEvent(wrapped)
    }
  }

  private async open(wrap: NostrEvent): Promise<NostrEvent | null> {
    try {
      const sealJson = await this.signer.nip44Decrypt(wrap.pubkey, wrap.content)
      const seal = JSON.parse(sealJson) as NostrEvent
      const rumorJson = await this.signer.nip44Decrypt(seal.pubkey, seal.content)
      return JSON.parse(rumorJson) as NostrEvent
    } catch {
      return null
    }
  }

  private async wrapFor(recipient: string, rumor: NostrEvent): Promise<NostrEvent> {
    const seal = await this.signer.sign({
      kind: KIND_SEAL,
      created_at: rumor.created_at,
      tags: [],
      // A rumor carries no signature: the seal's signature is the only
      // authorization in the envelope. Serializing one would be refused, and
      // rightly so.
      content: await this.signer.nip44Encrypt(
        recipient,
        JSON.stringify({
          id: rumor.id,
          pubkey: rumor.pubkey,
          created_at: rumor.created_at,
          kind: rumor.kind,
          tags: rumor.tags,
          content: rumor.content,
        }),
      ),
    })
    const ephemeral = generateSecretKey()
    const unsigned: NostrEvent = {
      kind: KIND_STORED_GIFT_WRAP,
      id: ZERO_HEX_64,
      pubkey: getPublicKey(ephemeral),
      // Stamped into the past, as NIP-59 requires. A waiter that queried since
      // its own command would never see this.
      created_at: this.responseWrapCreatedAt,
      tags: [['p', recipient]],
      content: nip44.encrypt(JSON.stringify(seal), nip44.getConversationKey(ephemeral, recipient)),
      sig: ZERO_HEX_128,
    }
    const id = computeEventId(unsigned)
    return { ...unsigned, id, sig: bytesToHex(schnorr.sign(id, ephemeral)) }
  }
}
