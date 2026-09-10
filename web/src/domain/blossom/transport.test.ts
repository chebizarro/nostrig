import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { sha256 } from '@noble/hashes/sha256'
import { bytesToHex } from '@noble/hashes/utils'
import { schnorr } from '@noble/curves/secp256k1'
import { computeEventId } from '../nostr/serialize'
import { ZERO_HEX_64, ZERO_HEX_128, type NostrEvent } from '../wire/nostr-event'
import {
  SchemaAttachmentEnvelopeV1,
  type AttachmentEnvelopeV1,
} from '../protocol/attachment-envelope'
import { type Signer, type UnsignedEvent } from '../auth/signer'
import { BlossomClient, type Reference } from './transport'

const VALID_OWNER = 'b'.repeat(64)

function makeSecret(seed: number): Uint8Array {
  const secret = new Uint8Array(32).fill(seed)
  return secret
}

class StubSigner implements Signer {
  readonly kind = 'nip07' as const
  readonly label = 'test'
  readonly pubkey: string
  private readonly secret: Uint8Array

  constructor(seed: number) {
    this.secret = makeSecret(seed)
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

  async nip44Encrypt(_peer: string, _plaintext: string): Promise<string> {
    throw new Error('not used')
  }

  async nip44Decrypt(_peer: string, _ciphertext: string): Promise<string> {
    throw new Error('not used')
  }

  async disconnect(): Promise<void> {}
}

function sha256Hex(data: Uint8Array): string {
  return bytesToHex(sha256(data))
}

function testEpochKey(): Uint8Array {
  return new Uint8Array([
    1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21,
    22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32,
  ])
}

function testAttachmentEnvelope(
  plaintext: Uint8Array,
): AttachmentEnvelopeV1 {
  const repository = `30617:${VALID_OWNER}:attachment-tests`
  const team = `30910:${VALID_OWNER}:team:30617:${VALID_OWNER}:org:fleet`
  const digest = sha256Hex(plaintext)
  return {
    schema: SchemaAttachmentEnvelopeV1,
    repository,
    id: 'b'.repeat(64),
    team,
    epoch: 7,
    plaintext_digest: digest,
    name: '',
    expires_at: null,
  }
}

let fetchMock: ReturnType<typeof vi.fn>
const originalFetch = globalThis.fetch

beforeEach(() => {
  const blobs = new Map<string, Uint8Array>()
  fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const urlStr = typeof input === 'string' ? input : (input as Request).url
    const url = new URL(urlStr)
    const serverURL = url.origin

    if (init?.method === 'PUT' && url.pathname.startsWith('/upload')) {
      const body = init.body
      let bytes: Uint8Array
      if (body instanceof Blob) {
        bytes = new Uint8Array(await body.arrayBuffer())
      } else if (body instanceof Uint8Array) {
        bytes = body
      } else if (body instanceof ArrayBuffer) {
        bytes = new Uint8Array(body)
      } else {
        bytes = new TextEncoder().encode(String(body ?? ''))
      }
      const digest = sha256Hex(bytes)
      blobs.set(digest, new Uint8Array(bytes))

      const responseBody = JSON.stringify({
        url: `${serverURL}/${digest}`,
        sha256: digest,
        size: bytes.length,
        type: (init.headers as Record<string, string>)?.['Content-Type'] ?? 'application/octet-stream',
        uploaded: 1234567890,
      })
      return new Response(responseBody, {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }

    const path = url.pathname.replace(/^\//, '')
    if (blobs.has(path) && init?.method === undefined) {
      return new Response(Buffer.from(blobs.get(path)!), { status: 200 })
    }

    if (path.endsWith('.ext')) {
      const digestPath = path.slice(0, -4)
      if (blobs.has(digestPath)) {
        return new Response(Buffer.from(blobs.get(digestPath)!), { status: 200 })
      }
    }

    return new Response('not found', { status: 404 })
  })

  globalThis.fetch = fetchMock as typeof globalThis.fetch
})

afterEach(() => {
  globalThis.fetch = originalFetch
})

describe('BlossomClient constructor', () => {
  it('rejects empty URL', () => {
    expect(() => new BlossomClient('', new StubSigner(1))).toThrow(
      'blossom server URL is required',
    )
  })

  it('rejects unparseable URL', () => {
    expect(
      () => new BlossomClient('://invalid', new StubSigner(1)),
    ).toThrow('blossom server URL is not valid')
  })

  it('rejects non-HTTP URL', () => {
    expect(
      () => new BlossomClient('ftp://blossom.example', new StubSigner(1)),
    ).toThrow('blossom server URL is not valid')
  })

  it('accepts valid HTTP URL', () => {
    expect(
      () =>
        new BlossomClient('https://blossom.example', new StubSigner(1)),
    ).not.toThrow()
  })
})

describe('kind-24242 auth event shape', () => {
  it('signs an upload auth event with correct tags', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(1),
    )
    const plaintext = new TextEncoder().encode('auth shape test')
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    await client.upload(envelope, plaintext, key)

    const calls = fetchMock.mock.calls as [
      url: string,
      init?: RequestInit,
    ][]
    const uploadCall = calls.find(
      ([, init]) => init?.method === 'PUT',
    )
    expect(uploadCall).toBeDefined()
    const authHeader = uploadCall![1]!.headers!['Authorization' as never] as
      | string
      | undefined
    expect(authHeader).toMatch(/^Nostr /)

    const b64 = authHeader!.slice(6)
    const event: NostrEvent = JSON.parse(atob(b64))
    expect(event.kind).toBe(24242)
    expect(/^[0-9a-f]{64}$/.test(event.pubkey)).toBe(true)
    expect(event.content).toBe('Upload blob')

    const tagNames = event.tags.map((t) => t[0])
    expect(tagNames).toContain('expiration')
    expect(tagNames).toContain('t')
    expect(tagNames).toContain('x')
    expect(tagNames).toContain('size')

    const tTag = event.tags.find((t) => t[0] === 't')
    expect(tTag![1]).toBe('upload')

    const expectedSigId = computeEventId({
      kind: event.kind,
      id: ZERO_HEX_64,
      pubkey: event.pubkey,
      created_at: event.created_at,
      tags: event.tags,
      content: event.content,
      sig: ZERO_HEX_128,
    })
    expect(event.id).toBe(expectedSigId)
    expect(event.sig).not.toBe(ZERO_HEX_128)
  })

  it('signs a download auth event with correct tags', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(1),
    )
    const plaintext = new TextEncoder().encode('download auth test')
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)
    await client.download(reference, key)

    const calls = fetchMock.mock.calls as [url: string, init?: RequestInit][]
    const getCalls = calls.filter(
      ([, init]) => !init?.method || init.method === 'GET',
    )
    const downloadCall = getCalls.find(
      ([url]) => url !== `${client.serverURL}/upload`,
    )
    expect(downloadCall).toBeDefined()
    const authHeader = downloadCall![1]!.headers!['Authorization' as never] as
      | string
      | undefined
    expect(authHeader).toMatch(/^Nostr /)

    const b64 = authHeader!.slice(6)
    const event: NostrEvent = JSON.parse(atob(b64))
    expect(event.kind).toBe(24242)
    expect(event.content).toBe('Download blob')

    const tTag = event.tags.find((t) => t[0] === 't')
    expect(tTag![1]).toBe('get')
  })
})

describe('sealed upload round-trip', () => {
  it('uploads and downloads plaintext', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(1),
    )
    const plaintext = new TextEncoder().encode(
      'hello from manifest sealed blossom transport',
    )
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)

    expect(reference.sha256.length).toBe(64)
    expect(reference.sha256).toBe(reference.sha256.toLowerCase())
    expect(/^[0-9a-f]{64}$/.test(reference.sha256)).toBe(true)

    const u = new URL(reference.url)
    expect(u.protocol === 'http:' || u.protocol === 'https:').toBe(true)
    expect(u.host).toBeTruthy()
    expect(reference.url.endsWith(reference.sha256)).toBe(true)

    expect(reference.size_bytes).toBeGreaterThan(0)
    expect(reference.envelope.id).toBe(envelope.id)
    expect(reference.expires_at).toBeNull()
    expect(reference.name).toBe('')

    const downloaded = await client.download(reference, key)
    expect(new TextDecoder().decode(downloaded)).toBe(
      'hello from manifest sealed blossom transport',
    )
  })

  it('round-trips binary content with non-printable bytes', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(2),
    )
    const plaintext = new Uint8Array([0, 1, 2, 3, 0xff, 0x00, 0x7f, 0x80])
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)
    const downloaded = await client.download(reference, key)
    expect(downloaded).toEqual(plaintext)
  })

  it('round-trips ciphertext below kilobyte tripwire', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(3),
    )
    const plaintext = new TextEncoder().encode('smol')
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)
    const downloaded = await client.download(reference, key)
    expect(downloaded).toEqual(plaintext)
  })

  it('retains expiry through round-trip with pointer isolation', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(4),
    )
    const plaintext = new TextEncoder().encode('retained until expiry')
    const expiresAt = 1_800_000_000
    const envelope = testAttachmentEnvelope(plaintext)
    envelope.expires_at = expiresAt

    const reference = await client.upload(envelope, plaintext, testEpochKey())
    expect(reference.expires_at).toBe(expiresAt)
    expect(reference.envelope.expires_at).toBe(expiresAt)

    const downloaded = await client.download(reference, testEpochKey())
    expect(new TextDecoder().decode(downloaded)).toBe(
      'retained until expiry',
    )
  })
})

describe('envelope binding refusal', () => {
  it('refuses mismatched plaintext digest on upload', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(5),
    )
    const plaintext = new TextEncoder().encode('the bytes the author selected')
    const envelope = testAttachmentEnvelope(plaintext)
    envelope.plaintext_digest = '0'.repeat(64)

    await expect(
      client.upload(envelope, plaintext, testEpochKey()),
    ).rejects.toThrow('plaintext digest mismatch')
  })

  it('refuses download with wrong ciphertext reference', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(6),
    )
    const plaintext = new TextEncoder().encode('hash mismatch test')
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)
    const wrong: Reference = {
      ...reference,
      sha256: '0'.repeat(64),
    }
    await expect(client.download(wrong, key)).rejects.toThrow()
  })

  it('refuses download with wrong epoch key', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(7),
    )
    const plaintext = new TextEncoder().encode('wrong key test')
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)
    const wrongKey = new Uint8Array(32).fill(99)

    await expect(client.download(reference, wrongKey)).rejects.toThrow(
      'attachment envelope could not be opened',
    )
  })

  describe('six-axis scratch-and-revert', () => {
    it('refuses and reverts on repository mismatch', async () => {
      const client = new BlossomClient(
        'https://blossom.example',
        new StubSigner(8),
      )
      const plaintext = new TextEncoder().encode('repo-bound attachment')
      const envelope = testAttachmentEnvelope(plaintext)
      const key = testEpochKey()

      const reference = await client.upload(envelope, plaintext, key)
      const scratched: Reference = {
        ...reference,
        envelope: {
          ...reference.envelope,
          repository: `30617:${'c'.repeat(64)}:other-repo`,
        },
      }

      await expect(client.download(scratched, key)).rejects.toThrow(
        'attachment envelope could not be opened',
      )
      const reverted = await client.download(reference, key)
      expect(new TextDecoder().decode(reverted)).toBe(
        'repo-bound attachment',
      )
    })

    it('refuses and reverts on id mismatch', async () => {
      const client = new BlossomClient(
        'https://blossom.example',
        new StubSigner(9),
      )
      const plaintext = new TextEncoder().encode('id-bound attachment')
      const envelope = testAttachmentEnvelope(plaintext)
      const key = testEpochKey()

      const reference = await client.upload(envelope, plaintext, key)
      const scratched: Reference = {
        ...reference,
        envelope: {
          ...reference.envelope,
          id: 'c'.repeat(64),
        },
      }

      await expect(client.download(scratched, key)).rejects.toThrow(
        'attachment envelope could not be opened',
      )
      const reverted = await client.download(reference, key)
      expect(new TextDecoder().decode(reverted)).toBe(
        'id-bound attachment',
      )
    })

    it('refuses and reverts on team mismatch', async () => {
      const client = new BlossomClient(
        'https://blossom.example',
        new StubSigner(10),
      )
      const plaintext = new TextEncoder().encode('team-bound attachment')
      const envelope = testAttachmentEnvelope(plaintext)
      const key = testEpochKey()

      const reference = await client.upload(envelope, plaintext, key)
      const otherTeam = `30910:${'d'.repeat(
        64,
      )}:team:30617:${VALID_OWNER}:other-org:other-team`
      const scratched: Reference = {
        ...reference,
        envelope: { ...reference.envelope, team: otherTeam },
      }

      await expect(client.download(scratched, key)).rejects.toThrow(
        'attachment envelope could not be opened',
      )
      const reverted = await client.download(reference, key)
      expect(new TextDecoder().decode(reverted)).toBe(
        'team-bound attachment',
      )
    })

    it('refuses and reverts on epoch mismatch', async () => {
      const client = new BlossomClient(
        'https://blossom.example',
        new StubSigner(11),
      )
      const plaintext = new TextEncoder().encode('epoch-bound attachment')
      const envelope = testAttachmentEnvelope(plaintext)
      const key = testEpochKey()

      const reference = await client.upload(envelope, plaintext, key)
      const scratched: Reference = {
        ...reference,
        envelope: { ...reference.envelope, epoch: reference.envelope.epoch + 1 },
      }

      await expect(client.download(scratched, key)).rejects.toThrow(
        'attachment envelope could not be opened',
      )
      const reverted = await client.download(reference, key)
      expect(new TextDecoder().decode(reverted)).toBe(
        'epoch-bound attachment',
      )
    })

    it('refuses and reverts on plaintext_digest mismatch', async () => {
      const client = new BlossomClient(
        'https://blossom.example',
        new StubSigner(12),
      )
      const plaintext = new TextEncoder().encode(
        'digest-bound attachment',
      )
      const envelope = testAttachmentEnvelope(plaintext)
      const key = testEpochKey()

      const reference = await client.upload(envelope, plaintext, key)
      const scratched: Reference = {
        ...reference,
        envelope: {
          ...reference.envelope,
          plaintext_digest: 'd'.repeat(64),
        },
      }

      await expect(client.download(scratched, key)).rejects.toThrow(
        'attachment envelope could not be opened',
      )
      const reverted = await client.download(reference, key)
      expect(new TextDecoder().decode(reverted)).toBe(
        'digest-bound attachment',
      )
    })

    it('refuses and reverts on expires_at mismatch (different value)', async () => {
      const client = new BlossomClient(
        'https://blossom.example',
        new StubSigner(13),
      )
      const plaintext = new TextEncoder().encode(
        'expiry-bound attachment',
      )
      const expiresAt = 1_800_000_000
      const envelope = testAttachmentEnvelope(plaintext)
      envelope.expires_at = expiresAt
      const key = testEpochKey()

      const reference = await client.upload(envelope, plaintext, key)
      const differentExpiry = 1_800_000_001
      const scratched: Reference = {
        ...reference,
        expires_at: differentExpiry,
        envelope: { ...reference.envelope, expires_at: differentExpiry },
      }

      await expect(client.download(scratched, key)).rejects.toThrow(
        'attachment envelope could not be opened',
      )
      const reverted = await client.download(reference, key)
      expect(new TextDecoder().decode(reverted)).toBe(
        'expiry-bound attachment',
      )
    })

    it('refuses and reverts on name mismatch', async () => {
      const client = new BlossomClient(
        'https://blossom.example',
        new StubSigner(14),
      )
      const plaintext = new TextEncoder().encode('name-bound attachment')
      const envelope: AttachmentEnvelopeV1 = {
        ...testAttachmentEnvelope(plaintext),
        name: 'report.pdf',
      }
      const key = testEpochKey()

      const reference = await client.upload(envelope, plaintext, key)
      const scratched: Reference = {
        ...reference,
        name: 'different.txt',
        envelope: { ...reference.envelope, name: 'different.txt' },
      }

      await expect(client.download(scratched, key)).rejects.toThrow(
        'attachment envelope could not be opened',
      )
      const reverted = await client.download(reference, key)
      expect(new TextDecoder().decode(reverted)).toBe(
        'name-bound attachment',
      )
    })
  })
})

describe('padme + strip-extension integration', () => {
  it('associates padme-bucketed size with the reference', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(15),
    )
    const plaintext = new TextEncoder().encode('size-rounding test')
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)
    expect(reference.size_bytes).toBeGreaterThan(0)
    expect(Number.isInteger(reference.size_bytes)).toBe(true)
  })

  it('strips extension from the URL in the reference', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(16),
    )
    const plaintext = new TextEncoder().encode('strip-extension test')
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)
    expect(reference.url.split('/').pop()).not.toContain('.')
    expect(reference.url.endsWith(reference.sha256)).toBe(true)
  })

  it('produces URL validated against requireBlossom checks', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(17),
    )
    const plaintext = new TextEncoder().encode(
      'requireBlossom-compatible URL',
    )
    const envelope = testAttachmentEnvelope(plaintext)
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)
    expect(reference.sha256.length).toBe(64)
    expect(reference.sha256).toBe(reference.sha256.toLowerCase())
    const u = new URL(reference.url)
    expect(['http:', 'https:']).toContain(u.protocol)
    expect(u.host).toBeTruthy()
    const pathBase = reference.url.split('/').pop()
    expect(pathBase).toBe(reference.sha256)
  })
})

describe('expiry binding round-trip', () => {
  it('preserves expiry and allows download', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(18),
    )
    const plaintext = new TextEncoder().encode(
      'retained until its author-selected expiry',
    )
    const expiresAt = 1_800_000_000
    const envelope = testAttachmentEnvelope(plaintext)
    envelope.expires_at = expiresAt

    const reference = await client.upload(
      envelope,
      plaintext,
      testEpochKey(),
    )
    expect(reference.expires_at).toBe(expiresAt)
    expect(reference.envelope.expires_at).toBe(expiresAt)

    const downloaded = await client.download(reference, testEpochKey())
    expect(new TextDecoder().decode(downloaded)).toBe(
      'retained until its author-selected expiry',
    )
  })

  it('refuses expiry binding violations', async () => {
    const client = new BlossomClient(
      'https://blossom.example',
      new StubSigner(19),
    )
    const plaintext = new TextEncoder().encode('expiry-bound')
    const expiresAt = 1_800_000_000
    const envelope = testAttachmentEnvelope(plaintext)
    envelope.expires_at = expiresAt
    const key = testEpochKey()

    const reference = await client.upload(envelope, plaintext, key)

    const cases: { name: string; scratch: (r: Reference) => void }[] = [
      {
        name: 'different expires_at',
        scratch: (r) => {
          r.expires_at = 1_800_000_001
        },
      },
      {
        name: 'reference only',
        scratch: (r) => {
          r.envelope.expires_at = null
        },
      },
      {
        name: 'envelope only',
        scratch: (r) => {
          r.expires_at = null
        },
      },
    ]
    for (const tc of cases) {
      const scratched = JSON.parse(JSON.stringify(reference)) as Reference
      tc.scratch(scratched)
      await expect(client.download(scratched, key)).rejects.toThrow(
        'attachment envelope could not be opened',
      )

      const reverted = await client.download(reference, key)
      expect(new TextDecoder().decode(reverted)).toBe('expiry-bound')
    }
  })
})