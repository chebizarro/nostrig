import { describe, expect, it } from 'vitest'
import { createHash } from 'node:crypto'

import { Client } from './client.js'
import { Method, type ScopeProfile } from './contract.gen.js'
import { ApiError, Code, RateLimitError, ScopeError } from './errors.js'
import type { SignedEvent, Signer, UnsignedEvent } from './auth.js'

const repository = `30617:${'a'.repeat(64)}:manifest`
const grant = '3'.repeat(64)

function signer(record?: { signed: number }): Signer {
  return async (event: UnsignedEvent): Promise<SignedEvent> => {
    if (record !== undefined) record.signed += 1
    return {
      id: createHash('sha256').update(JSON.stringify(event)).digest('hex'),
      pubkey: 'b'.repeat(64),
      kind: event.kind,
      created_at: event.created_at,
      tags: event.tags,
      content: event.content,
      sig: 'c'.repeat(128),
    }
  }
}

interface Capture {
  url?: string
  init?: RequestInit
  calls: number
}

function stubFetch(capture: Capture, status: number, body: unknown): typeof globalThis.fetch {
  return (async (url: string, init: RequestInit) => {
    capture.url = String(url)
    capture.init = init
    capture.calls += 1
    return new Response(JSON.stringify(body), { status })
  }) as unknown as typeof globalThis.fetch
}

function build(
  capture: Capture,
  status: number,
  body: unknown,
  profiles: readonly ScopeProfile[] = ['task:read'],
  record?: { signed: number },
): Client {
  return new Client({
    endpoint: 'https://api.example/graphql',
    credential: {
      signer: signer(record),
      installationGrantEventId: grant,
      installation: { repository, profiles },
    },
    fetch: stubFetch(capture, status, body),
    now: () => 1_700_000_000,
  })
}

describe('the client', () => {
  it('signs and sends one request, carrying the authorization header', async () => {
    const capture: Capture = { calls: 0 }
    const api = build(capture, 200, { data: { tasks: { nextCursor: '', tasks: [] } } })
    const response = await api.tasks({ repository })
    expect(response.data).toEqual({ tasks: { nextCursor: '', tasks: [] } })
    expect(capture.url).toBe('https://api.example/graphql')
    const headers = capture.init?.headers as Record<string, string>
    expect(headers['Authorization']?.startsWith('Nostr ')).toBe(true)
    expect(headers['Content-Type']).toBe('application/json')
  })

  it('refuses a scope-exceeding call before it costs a signature or a round trip', async () => {
    // The order is the point: a call the installation cannot make should cost
    // nothing. If the check ran after signing, the refusal would still be
    // correct and would still have spent a signature.
    const capture: Capture = { calls: 0 }
    const record = { signed: 0 }
    const api = build(capture, 200, { data: {} }, ['task:read'], record)
    await expect(api.prepareMutation(repository, Method.TaskCreate, {})).rejects.toThrow(ScopeError)
    expect(record.signed).toBe(0)
    expect(capture.calls).toBe(0)
  })

  it('classifies a refusal into a typed error carrying the code', async () => {
    const capture: Capture = { calls: 0 }
    const api = build(capture, 200, {
      errors: [{ message: 'current grants do not admit this request', extensions: { code: Code.Forbidden } }],
    })
    await expect(api.tasks({ repository })).rejects.toBeInstanceOf(ApiError)
    await expect(api.tasks({ repository })).rejects.toMatchObject({ code: Code.Forbidden })
  })

  it('turns a rate limit into a typed error with the hint parsed, and does not retry', async () => {
    const capture: Capture = { calls: 0 }
    const api = build(capture, 200, {
      errors: [{ message: 'rate-limited, retry after 7s', extensions: { code: Code.RateLimited } }],
    })
    let caught: unknown
    try {
      await api.tasks({ repository })
    } catch (error) {
      caught = error
    }
    expect(caught).toBeInstanceOf(RateLimitError)
    expect((caught as RateLimitError).retryAfterSeconds).toBe(7)
    // Exactly one round trip. A silent retry would hide latency and amplify the
    // overload the limit exists to report.
    expect(capture.calls).toBe(1)
  })

  it('never signs a mutation for the caller', async () => {
    // prepareMutation returns an UNSIGNED event and submitSignedMutation
    // forwards bytes the caller signed. There is no one-call write, because a
    // one-call write would mean something other than the caller authored it.
    const capture: Capture = { calls: 0 }
    const api = build(
      capture,
      200,
      { data: { prepareMutation: { preparationToken: 'tok', unsignedEvent: { kind: 1900 } } } },
      ['task:write'],
    )
    await api.prepareMutation(repository, Method.TaskCreate, { task_id: 't' })
    const sent = JSON.parse(String(capture.init?.body)) as { query: string; variables: Record<string, unknown> }
    // What comes back is an UNSIGNED event, and nothing signature-shaped is sent.
    expect(sent.query).toContain('prepareMutation')
    expect(sent.query).toContain('unsignedEvent')
    expect(Object.keys(sent.variables).sort()).toEqual(['method', 'params', 'repository'])
    expect(JSON.stringify(sent.variables)).not.toContain('sig')
    const source = Object.getOwnPropertyNames(Client.prototype)
    expect(source).toContain('prepareMutation')
    expect(source).toContain('submitSignedMutation')
    expect(source).not.toContain('mutate')
  })

  it('refuses a configuration that cannot produce a valid request', () => {
    const capture: Capture = { calls: 0 }
    for (const broken of [
      { endpoint: '' },
      { credential: { signer: signer(), installationGrantEventId: 'short', installation: { repository, profiles: ['task:read' as ScopeProfile] } } },
      { credential: { signer: signer(), installationGrantEventId: grant, installation: { repository: '', profiles: ['task:read' as ScopeProfile] } } },
      { credential: { signer: signer(), installationGrantEventId: grant, installation: { repository, profiles: [] } } },
    ]) {
      expect(
        () =>
          new Client({
            endpoint: 'https://api.example/graphql',
            credential: {
              signer: signer(),
              installationGrantEventId: grant,
              installation: { repository, profiles: ['task:read'] },
            },
            fetch: stubFetch(capture, 200, {}),
            ...broken,
          } as never),
      ).toThrow()
    }
  })

  it('reports a bare HTTP failure rather than returning an empty answer', async () => {
    const capture: Capture = { calls: 0 }
    const api = build(capture, 500, { data: null })
    await expect(api.tasks({ repository })).rejects.toMatchObject({ code: Code.Internal })
  })
})
