import { describe, expect, it } from 'vitest'
import { createHash } from 'node:crypto'

import {
  AUTHORIZATION_SCHEME,
  GRANT_TAG_NAME,
  KIND_HTTP_AUTH,
  authorizationHeader,
  type Credential,
  type SignedEvent,
  type UnsignedEvent,
} from './auth.js'

const repository = `30617:${'a'.repeat(64)}:manifest`
const grant = '3'.repeat(64)

function placeholderSigner(mutate?: (event: SignedEvent) => SignedEvent) {
  return async (event: UnsignedEvent): Promise<SignedEvent> => {
    const signed: SignedEvent = {
      id: createHash('sha256').update(JSON.stringify(event)).digest('hex'),
      pubkey: 'b'.repeat(64),
      kind: event.kind,
      created_at: event.created_at,
      tags: event.tags,
      content: event.content,
      sig: 'c'.repeat(128),
    }
    return mutate === undefined ? signed : mutate(signed)
  }
}

function credential(signer: Credential['signer']): Credential {
  return {
    signer,
    installationGrantEventId: grant,
    installation: { repository, profiles: ['task:read'] },
  }
}

function decode(header: string): SignedEvent {
  expect(header.startsWith(`${AUTHORIZATION_SCHEME} `)).toBe(true)
  const encoded = header.slice(AUTHORIZATION_SCHEME.length + 1)
  return JSON.parse(Buffer.from(encoded, 'base64').toString('utf8')) as SignedEvent
}

describe('NIP-98 authorization', () => {
  it('binds the exact method, URL, and body of one request', async () => {
    const body = JSON.stringify({ query: '{ __typename }' })
    const header = await authorizationHeader(
      credential(placeholderSigner()),
      'post',
      'https://api.example/graphql',
      body,
      1_700_000_000,
    )
    const event = decode(header)
    expect(event.kind).toBe(KIND_HTTP_AUTH)
    expect(event.created_at).toBe(1_700_000_000)
    const tags = Object.fromEntries(event.tags.map((tag) => [tag[0], tag[1]]))
    expect(tags['u']).toBe('https://api.example/graphql')
    // Uppercased, because the service compares against the method it served.
    expect(tags['method']).toBe('POST')
    expect(tags[GRANT_TAG_NAME]).toBe(grant)
    expect(tags['payload']).toBe(createHash('sha256').update(body, 'utf8').digest('hex'))
  })

  it('omits the payload tag when there is no body to commit to', async () => {
    const header = await authorizationHeader(
      credential(placeholderSigner()),
      'GET',
      'https://api.example/graphql',
      '',
      1,
    )
    expect(decode(header).tags.some((tag) => tag[0] === 'payload')).toBe(false)
  })

  it('refuses a signer that changed what it was asked to sign', async () => {
    // A signer is caller-supplied and is the one part of this flow the package
    // cannot verify by construction. A returned event that no longer commits to
    // this request would authorize a request nobody made.
    const mutations: Array<(event: SignedEvent) => SignedEvent> = [
      (event) => ({ ...event, kind: event.kind + 1 }),
      (event) => ({ ...event, created_at: event.created_at + 1 }),
      (event) => ({ ...event, tags: [...event.tags, ['extra', 'tag']] }),
      (event) => ({ ...event, tags: event.tags.map((tag) => (tag[0] === 'method' ? ['method', 'GET'] : tag)) }),
      (event) => ({ ...event, id: 'not-hex' }),
      (event) => ({ ...event, pubkey: 'B'.repeat(64) }),
      (event) => ({ ...event, sig: 'c'.repeat(127) }),
    ]
    for (const mutate of mutations) {
      await expect(
        authorizationHeader(credential(placeholderSigner(mutate)), 'POST', 'https://api.example/graphql', 'x', 1),
      ).rejects.toThrow()
    }
  })

  it('refuses a credential that cannot produce a usable request', async () => {
    await expect(
      authorizationHeader(
        { ...credential(placeholderSigner()), installationGrantEventId: 'short' },
        'POST',
        'https://api.example/graphql',
        '',
        1,
      ),
    ).rejects.toThrow(/lowercase 32-byte hex/)
    await expect(
      authorizationHeader(credential(placeholderSigner()), 'POST', 'not-a-url', '', 1),
    ).rejects.toThrow(/absolute URL/)
  })
})
