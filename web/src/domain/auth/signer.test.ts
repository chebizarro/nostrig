import { describe, expect, it, vi } from 'vitest'
import {
  SignerError,
  connectNip07,
  connectNip46,
  parseBunkerUri,
  shortPubkey,
  type Nip07Window,
} from './signer'

const PUBKEY = 'a'.repeat(64)

describe('NIP-07', () => {
  it('connects and reports the identity it was given', async () => {
    const signer = await connectNip07({
      nostr: { getPublicKey: async () => PUBKEY, signEvent: vi.fn() },
    } as Nip07Window)
    expect(signer.kind).toBe('nip07')
    expect(signer.pubkey).toBe(PUBKEY)
  })

  it('reports the absence of an extension as an ordinary outcome', async () => {
    await expect(connectNip07({})).rejects.toMatchObject({ failure: 'no-provider' })
  })

  it('reports a refusal as a refusal, not a crash', async () => {
    // Declining to reveal a key is a decision the UI must be able to show.
    const scope: Nip07Window = {
      nostr: {
        getPublicKey: async () => {
          throw new Error('user rejected')
        },
        signEvent: vi.fn(),
      },
    }
    await expect(connectNip07(scope)).rejects.toMatchObject({ failure: 'refused' })
  })

  it('refuses to seal without NIP-44 rather than falling back to something weaker', async () => {
    const signer = await connectNip07({
      nostr: { getPublicKey: async () => PUBKEY, signEvent: vi.fn() },
    } as Nip07Window)
    await expect(signer.nip44Encrypt(PUBKEY, 'x')).rejects.toMatchObject({ failure: 'no-encryption' })
  })

  it('refuses an extension that returns something that is not a public key', async () => {
    const scope: Nip07Window = {
      nostr: { getPublicKey: async () => 'not-a-key', signEvent: vi.fn() },
    }
    await expect(connectNip07(scope)).rejects.toMatchObject({ failure: 'invalid-pubkey' })
  })
})

describe('NIP-46', () => {
  it('parses a bunker URI with its own relays', () => {
    const parsed = parseBunkerUri(`bunker://${PUBKEY}?relay=wss://signer.example&secret=s3cret`)
    expect(parsed.remotePubkey).toBe(PUBKEY)
    expect(parsed.relays).toEqual(['wss://signer.example'])
    expect(parsed.secret).toBe('s3cret')
  })

  it('refuses a URI that names no relay rather than substituting the fleet', () => {
    // A remote signer is reachable only where its operator says it is;
    // substituting relays would make a failure look like a refusal.
    expect(() => parseBunkerUri(`bunker://${PUBKEY}`)).toThrow(SignerError)
  })

  it('refuses a URI that names no signer key', () => {
    expect(() => parseBunkerUri('bunker://nope?relay=wss://signer.example')).toThrow(SignerError)
    expect(() => parseBunkerUri(`https://${PUBKEY}`)).toThrow(SignerError)
  })

  it('connects through the injected connector and carries its identity', async () => {
    const signer = await connectNip46(`bunker://${PUBKEY}?relay=wss://signer.example`, async () => ({
      pubkey: 'b'.repeat(64),
      sign: vi.fn(),
      nip44Encrypt: vi.fn(async () => 'sealed'),
      nip44Decrypt: vi.fn(async () => 'plain'),
      close: vi.fn(async () => undefined),
    }))
    expect(signer.kind).toBe('nip46')
    expect(signer.pubkey).toBe('b'.repeat(64))
    await signer.disconnect()
  })

  it('reports a signer that never answered', async () => {
    await expect(
      connectNip46(`bunker://${PUBKEY}?relay=wss://signer.example`, async () => {
        throw new Error('timeout')
      }),
    ).rejects.toMatchObject({ failure: 'connect-failed' })
  })
})

describe('account rendering', () => {
  it('shortens a key without hiding which key it is', () => {
    expect(shortPubkey(PUBKEY)).toBe('aaaaaaaa…aaaa')
  })
})
