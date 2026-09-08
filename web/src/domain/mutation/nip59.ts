import { generateSecretKey, getPublicKey, nip44 } from 'nostr-tools'
import { bytesToHex } from '@noble/hashes/utils'
import { schnorr } from '@noble/curves/secp256k1'
import { computeEventId } from '../nostr/serialize'
import { ZERO_HEX_128, ZERO_HEX_64, type NostrEvent } from '../wire/nostr-event'
import { WireError } from '../wire/types'
import { KIND_CONTEXTVM_INTENT, KIND_SEAL, KIND_STORED_GIFT_WRAP } from './contextvm'
import type { Signer } from '../auth/signer'

/**
 * The NIP-59 envelope.
 *
 * Three layers, and each one exists for a different reason. The rumor is the
 * command and is unsigned. The seal is kind-13, signed by the caller, and
 * encrypted to the recipient -- that signature is the caller's authorization,
 * which is why this application must never be able to produce it and the signer
 * always does. The gift wrap is kind-1059 under a freshly generated ephemeral
 * key, so the relay learns only that somebody sent somebody else something.
 *
 * Both outer timestamps are randomized into the past, as NIP-59 requires. That
 * randomization is exactly why a response cannot be found by asking a relay for
 * events since the command: see the timestamp window in `contextvm.ts`.
 */

export interface SealedEnvelope {
  /** The exact bytes to publish. Retries republish these, never a rebuild. */
  readonly wrap: NostrEvent
  readonly seal: NostrEvent
  readonly rumor: NostrEvent
}

export interface EnvelopeOptions {
  readonly nowMs: number
  /** Injected so a test can produce a deterministic envelope. */
  readonly randomSeconds?: () => number
  readonly ephemeralSecret?: Uint8Array
}

/** NIP-59's suggested randomization: up to two days into the past. */
function defaultRandomSeconds(): number {
  return Math.floor(Math.random() * 2 * 24 * 60 * 60)
}

/**
 * Wraps a layer-1 rumor (kind 25910) into a full three-layer NIP-59 envelope.
 *
 * Operates on layer 1 (rumor, kind 25910), produces layer 2 (seal, kind 13)
 * and layer 3 (gift wrap, kind 1059). The unsigned rumor is sealed inside a
 * kind-13 seal (signed by the caller, encrypted to the recipient), which is
 * in turn wrapped inside a kind-1059 gift wrap under a freshly generated
 * ephemeral key.
 */
export async function wrapContextVMIntent(
  signer: Signer,
  recipient: string,
  rumor: NostrEvent,
  options: EnvelopeOptions,
): Promise<SealedEnvelope> {
  if (rumor.kind !== KIND_CONTEXTVM_INTENT) {
    throw new WireError('rumor', `ContextVM rumor has unexpected kind ${rumor.kind}`)
  }
  if (rumor.pubkey !== signer.pubkey) {
    throw new WireError('rumor', 'the rumor names a different caller than the signer')
  }
  const tagged = rumor.tags.filter((tag) => tag[0] === 'p').map((tag) => tag[1])
  if (tagged.length !== 1 || tagged[0] !== recipient) {
    // A rumor addressed to somebody other than the wrap's recipient would be
    // delivered to one party and addressed to another.
    throw new WireError('rumor', 'ContextVM rumor recipient mismatch')
  }
  const random = options.randomSeconds ?? defaultRandomSeconds
  const nowSeconds = Math.floor(options.nowMs / 1000)

  const sealedRumor = JSON.stringify({
    id: rumor.id,
    pubkey: rumor.pubkey,
    created_at: rumor.created_at,
    kind: rumor.kind,
    tags: rumor.tags,
    content: rumor.content,
  })
  const sealContent = await signer.nip44Encrypt(recipient, sealedRumor)
  const seal = await signer.sign({
    kind: KIND_SEAL,
    created_at: Math.max(0, nowSeconds - random()),
    tags: [],
    content: sealContent,
  })
  if (seal.pubkey !== signer.pubkey) {
    throw new WireError('seal', 'the signer returned a seal for a different key')
  }

  const ephemeralSecret = options.ephemeralSecret ?? generateSecretKey()
  const ephemeralPubkey = getPublicKey(ephemeralSecret)
  const conversation = nip44.getConversationKey(ephemeralSecret, recipient)
  const wrapContent = nip44.encrypt(JSON.stringify(seal), conversation)
  const unsignedWrap: NostrEvent = {
    kind: KIND_STORED_GIFT_WRAP,
    id: ZERO_HEX_64,
    pubkey: ephemeralPubkey,
    created_at: Math.max(0, nowSeconds - random()),
    tags: [['p', recipient]],
    content: wrapContent,
    sig: ZERO_HEX_128,
  }
  const wrapId = computeEventId(unsignedWrap)
  const wrap: NostrEvent = {
    ...unsignedWrap,
    id: wrapId,
    sig: bytesToHex(schnorr.sign(wrapId, ephemeralSecret)),
  }
  return { wrap, seal, rumor }
}

/**
 * Opens a wrap addressed to this caller.
 *
 * Operates on layer 3 (gift wrap, kind 1059/21059), returns layer 1
 * (rumor, kind 25910).
 *
 * Every layer is checked rather than assumed: the wrap must decrypt, the seal
 * must be a kind-13 whose author matches the rumor's pubkey, and the rumor
 * must be unsigned and carry the id it claims. A seal whose author differs
 * from the rumor's pubkey is the impersonation this structure exists to
 * prevent.
 *
 * The seal's schnorr signature is not directly verified here; sender
 * authentication comes from NIP-44 decryption and the author-to-rumor
 * alignment check.
 */
export async function unwrapGiftWrap(signer: Signer, wrap: NostrEvent): Promise<NostrEvent | null> {
  if (wrap.kind !== KIND_STORED_GIFT_WRAP && wrap.kind !== 21059) {
    return null
  }
  let sealJson: string
  try {
    sealJson = await signer.nip44Decrypt(wrap.pubkey, wrap.content)
  } catch {
    return null
  }
  let seal: NostrEvent
  try {
    seal = JSON.parse(sealJson) as NostrEvent
  } catch {
    return null
  }
  if (seal.kind !== KIND_SEAL || typeof seal.pubkey !== 'string' || typeof seal.content !== 'string') {
    return null
  }
  let rumorJson: string
  try {
    rumorJson = await signer.nip44Decrypt(seal.pubkey, seal.content)
  } catch {
    return null
  }
  let rumor: Record<string, unknown>
  try {
    rumor = JSON.parse(rumorJson) as Record<string, unknown>
  } catch {
    return null
  }
  if (rumor['pubkey'] !== seal.pubkey) {
    // The seal's signature is the only authorization in the envelope, so a
    // rumor claiming a different author is unauthorized by construction.
    return null
  }
  if (rumor['sig'] !== undefined) {
    return null
  }
  const candidate: NostrEvent = {
    kind: Number(rumor['kind']),
    id: String(rumor['id'] ?? ''),
    pubkey: String(rumor['pubkey'] ?? ''),
    created_at: Number(rumor['created_at']),
    tags: (rumor['tags'] ?? []) as string[][],
    content: String(rumor['content'] ?? ''),
    sig: ZERO_HEX_128,
  }
  if (computeEventId({ ...candidate, id: ZERO_HEX_64 }) !== candidate.id) {
    return null
  }
  return candidate
}
