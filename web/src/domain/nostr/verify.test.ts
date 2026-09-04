import { schnorr } from '@noble/curves/secp256k1'
import { bytesToHex } from '@noble/hashes/utils'
import { describe, expect, it } from 'vitest'
import { computeEventId, serializeEventForId } from './serialize'
import { verifyEventIdentity } from './verify'
import { ZERO_HEX_128, type NostrEvent } from '../wire/nostr-event'
import { WireError } from '../wire/types'

const secret = new Uint8Array(32).fill(7)
const pubkey = bytesToHex(schnorr.getPublicKey(secret))

function sign(partial: Omit<NostrEvent, 'id' | 'sig' | 'pubkey'>): NostrEvent {
  const unsigned = { ...partial, pubkey, id: '0'.repeat(64), sig: ZERO_HEX_128 }
  const id = computeEventId(unsigned)
  return { ...unsigned, id, sig: bytesToHex(schnorr.sign(id, secret)) }
}

const base = { kind: 1, created_at: 1_700_000_000, tags: [['t', 'manifest:task']], content: 'hello' }

describe('NIP-01 identity verification', () => {
  it('accepts an event whose id and signature commit to its bytes', () => {
    expect(verifyEventIdentity(sign(base))).toEqual({ ok: true })
  })

  it('uses the NIP-01 escape set, not the Go struct encoder', () => {
    // encoding/json would emit < here. If the id preimage did too, this
    // client would compute an id no relay agrees with.
    const serialized = serializeEventForId({ ...base, pubkey, id: '', sig: '', content: 'a<b&c>d' })
    expect(serialized).toContain('"a<b&c>d"')
  })

  it('refuses content whose id preimage implementations disagree about', () => {
    const control = String.fromCharCode(1)
    expect(() =>
      computeEventId({ ...base, pubkey, id: '', sig: '', content: `a${control}b` }),
    ).toThrow(WireError)
  })

  it('refuses an event whose id does not commit to its content', () => {
    const forged = { ...sign(base), content: 'tampered' }
    expect(verifyEventIdentity(forged)).toMatchObject({ ok: false, failure: 'id-mismatch' })
  })

  it('refuses an event whose signature is not the signer it claims', () => {
    const other = new Uint8Array(32).fill(9)
    const event = sign(base)
    const forged = { ...event, sig: bytesToHex(schnorr.sign(event.id, other)) }
    expect(verifyEventIdentity(forged)).toMatchObject({ ok: false, failure: 'bad-signature' })
  })

  it('refuses an unsigned event and one with no identity', () => {
    expect(verifyEventIdentity({ ...sign(base), sig: ZERO_HEX_128 })).toMatchObject({
      ok: false,
      failure: 'malformed-signature',
    })
    expect(verifyEventIdentity({ ...sign(base), pubkey: '0'.repeat(64) })).toMatchObject({
      ok: false,
      failure: 'missing-identity',
    })
  })
})
