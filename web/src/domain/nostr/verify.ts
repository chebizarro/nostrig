import { schnorr } from '@noble/curves/secp256k1'
import { computeEventId } from './serialize'
import { ZERO_HEX_128, ZERO_HEX_64, type NostrEvent } from '../wire/nostr-event'

/**
 * The trust boundary.
 *
 * Everything downstream -- the state codec, the projections, the views -- reads
 * events as though a signer stood behind them. That is only true because
 * nothing reaches those layers without passing through here first. A relay is
 * an untrusted messenger: it can withhold, reorder, duplicate, and lie, and the
 * only claim it cannot forge is a signature.
 *
 * Verification happens in the Worker, before persistence, and never after. An
 * event stored unverified would be indistinguishable from a verified one the
 * moment it was read back.
 */
export type VerificationFailure =
  | 'missing-identity'
  | 'id-mismatch'
  | 'malformed-signature'
  | 'bad-signature'
  | 'unserializable'

export interface VerificationResult {
  readonly ok: boolean
  readonly failure?: VerificationFailure
  readonly detail?: string
}

const VERIFIED: VerificationResult = { ok: true }

export function verifyEventIdentity(event: NostrEvent): VerificationResult {
  if (event.id === ZERO_HEX_64 || event.pubkey === ZERO_HEX_64) {
    return { ok: false, failure: 'missing-identity', detail: 'event id and pubkey are required' }
  }
  if (event.sig === ZERO_HEX_128) {
    return { ok: false, failure: 'malformed-signature', detail: 'event is unsigned' }
  }
  let computed: string
  try {
    computed = computeEventId(event)
  } catch (error) {
    return { ok: false, failure: 'unserializable', detail: (error as Error).message }
  }
  if (computed !== event.id) {
    // The id is a commitment to the bytes. A mismatch means the event was
    // altered in flight or fabricated, and it is refused before anything asks
    // what it says.
    return { ok: false, failure: 'id-mismatch', detail: `computed ${computed}` }
  }
  let valid = false
  try {
    valid = schnorr.verify(event.sig, event.id, event.pubkey)
  } catch (error) {
    return { ok: false, failure: 'malformed-signature', detail: (error as Error).message }
  }
  if (!valid) {
    return { ok: false, failure: 'bad-signature', detail: 'schnorr verification failed' }
  }
  return VERIFIED
}
