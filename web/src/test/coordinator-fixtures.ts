import { generateSecretKey, getPublicKey, nip44 } from 'nostr-tools'
import { bytesToHex } from '@noble/hashes/utils'
import { schnorr } from '@noble/curves/secp256k1'
import { computeEventId } from '../domain/nostr/serialize'
import { ZERO_HEX_128, ZERO_HEX_64, type NostrEvent } from '../domain/wire/nostr-event'
import { KIND_CONTEXTVM_INTENT, KIND_SEAL, KIND_STORED_GIFT_WRAP } from '../domain/mutation/contextvm'
import { MUTATIONS } from '../domain/mutation/registry'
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

/** The JSON-RPC command this coordinator opened out of the envelope. */
interface CommandRequest {
  readonly id: number | string
  readonly method: string
  readonly params?: Readonly<Record<string, unknown>>
}

/**
 * The methods whose `base_event_id` names a task revision.
 *
 * Derived from the registry rather than restated, so a mutation that gains a
 * task revision is covered by this fixture's compare-and-swap the moment it is
 * declared. A hand-maintained list here would silently stop covering the newest
 * mutation, which is the same shape of gap that let nostrig-mdop ship.
 */
const TASK_REVISION_METHODS = new Set(
  MUTATIONS.filter((descriptor) => descriptor.revision === 'task').map((descriptor) => descriptor.method),
)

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
  /**
   * The revision this coordinator holds per task, when the compare-and-swap is armed.
   *
   * This fixture had no compare-and-swap at all until nostrig-mdop, and that
   * absence is exactly how the defect shipped: the browser sent the kind 30911
   * checkpoint event id as `base_event_id` where the real coordinator accepts
   * only the kind 30900 V2 event id or the task's compatibility revision, and
   * every task mutation the product could send was refused `stale_revision` by
   * a real coordinator. Nothing on this surface could see it, because a fixture
   * that accepts every base agrees with a client that sends the wrong one.
   *
   * Armed with `holdsTaskRevision`, so tests that are not about the CAS keep
   * their current behaviour and the ones that are get the real rule.
   */
  private readonly taskRevisions = new Map<string, string>()
  private casArmed = false
  /**
   * The causal frontier digest this coordinator holds per task.
   *
   * The compatibility revision above is blind to V3-only state by design, so it
   * cannot refuse two concurrent writers of a V3-only field such as `design`.
   * The frontier digest is the token that does move on every operation, and
   * `relay.go` checks it in `prepareTaskMutationLocked` when the caller sends
   * it and ignores it when they do not. Without this half the fixture would
   * agree with a browser that never sends the token, which is precisely the
   * shape of the defect (nostrig-wlp5).
   */
  private readonly taskFrontiers = new Map<string, string>()

  constructor(seed = 77) {
    this.signer = new LocalSigner(seed)
    this.pubkey = this.signer.pubkey
  }

  /**
   * Declares the revision this coordinator holds for one task, and arms the CAS.
   *
   * `revision` is whatever the authority would compare against -- in the
   * product that is the compatibility revision the browser reads from its own
   * projection. A command naming anything else is refused exactly as
   * taskfabric.checkTaskBase refuses it, with the same code and message.
   */
  holdsTaskRevision(taskId: string, revision: string): void {
    this.casArmed = true
    this.taskRevisions.set(taskId, revision)
  }

  /**
   * Declares the causal frontier digest this coordinator holds for one task.
   *
   * Checked only when the command carries `expected_frontier_digest`, exactly
   * as the coordinator does: a caller that does not send it is admitted
   * unchanged, which is what keeps the parameter optional in the strong sense.
   */
  holdsTaskFrontier(taskId: string, digest: string): void {
    this.casArmed = true
    this.taskFrontiers.set(taskId, digest)
  }

  /**
   * The refusal body for a command whose base does not name the held revision,
   * or null when the command is admissible.
   */
  private staleRevision(request: CommandRequest): Record<string, unknown> | null {
    if (!this.casArmed || !TASK_REVISION_METHODS.has(request.method)) {
      return null
    }
    const params = request.params ?? {}
    const taskId = typeof params['task_id'] === 'string' ? params['task_id'] : ''
    const held = this.taskRevisions.get(taskId)
    if (held === undefined) {
      return null
    }
    const base = typeof params['base_event_id'] === 'string' ? params['base_event_id'] : ''
    if (base === held) {
      return null
    }
    return {
      jsonrpc: '2.0',
      id: request.id,
      // Byte-for-byte the shape internal/taskfabric returns: conflictErrorCode
      // is -32009 and ConflictError.Error() renders "<resource> conflict: <reason>".
      error: {
        code: -32009,
        message: 'task conflict: stale_revision',
        data: { resource: 'task', reason: 'stale_revision', expected_event_id: base, actual_event_id: held },
      },
    }
  }

  /**
   * The refusal body for a command citing a strict-V3 base that is no longer
   * current, or null when the command is admissible.
   *
   * Mirrors `RelayLedger.prepareTaskMutationLocked`: checked when present,
   * ignored when absent, and the resource is `task:<id>` rather than `task`.
   */
  private staleFrontier(request: CommandRequest): Record<string, unknown> | null {
    if (!this.casArmed || !TASK_REVISION_METHODS.has(request.method)) {
      return null
    }
    const params = request.params ?? {}
    const taskId = typeof params['task_id'] === 'string' ? params['task_id'] : ''
    const held = this.taskFrontiers.get(taskId)
    if (held === undefined) {
      return null
    }
    const cited = typeof params['expected_frontier_digest'] === 'string'
      ? params['expected_frontier_digest'].trim()
      : ''
    // Absent is not stale. A caller that never heard of the token behaves
    // exactly as it did before, which is the whole point of it being optional.
    if (cited === '' || cited === held) {
      return null
    }
    return {
      jsonrpc: '2.0',
      id: request.id,
      error: {
        code: -32009,
        message: `task:${taskId} conflict: stale_frontier`,
        data: { resource: `task:${taskId}`, reason: 'stale_frontier', expected_event_id: cited, actual_event_id: held },
      },
    }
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
    const request = JSON.parse(rumor.content) as CommandRequest
    const behaviour = this.behaviour
    let body: Record<string, unknown>
    const stale = this.staleRevision(request) ?? this.staleFrontier(request)
    if (stale !== null) {
      // The compare-and-swap is checked before the scripted behaviour, because
      // a real coordinator refuses a stale base whatever else it was going to do.
      // Revision first, then frontier, matching the coordinator's own order:
      // checkTaskBase runs before prepareTaskMutationLocked reaches the
      // strict-V3 base.
      body = stale
    } else if (behaviour.kind === 'accept') {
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
