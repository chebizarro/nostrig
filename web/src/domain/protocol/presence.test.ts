import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import type { NostrEvent } from '../wire/nostr-event'
import { presenceDisplayDecision, presenceJson, validatePresenceEvent } from './presence'

interface Vector {
  name: string
  event: NostrEvent
  accepted: boolean
  canonical?: string
  error?: string
  receipt_at: number
  configured_repository: string
  readable_roots: string[]
  visible_tasks: string[]
  display: boolean
  display_reason: string
}
interface Corpus { schema: string; vectors: Vector[] }

const path = resolve(dirname(fileURLToPath(import.meta.url)), '../../../../internal/protocol/testdata/web/v1/presence.json')
const corpus = JSON.parse(readFileSync(path, 'utf8')) as Corpus

describe('certified kind-20900 presence codec', () => {
  it('uses the frozen corpus', () => {
    expect(corpus.schema).toBe('manifest.web-presence-corpus.v1')
    expect(corpus.vectors.map((vector) => vector.name)).toEqual(expect.arrayContaining([
      'viewing-displays', 'typing-displays', 'frontier-valid-not-displayed',
      'recipient-duplicate', 'tag-equivalence', 'tag-recipient-mismatch',
      'future-valid-not-displayed', 'unreadable-root-valid-not-displayed',
    ]))
  })

  it.each(corpus.vectors)('$name is byte/error identical to Go', (vector) => {
    if (!vector.accepted) {
      expect(() => validatePresenceEvent(vector.event)).toThrow(vector.error)
      return
    }
    const presence = validatePresenceEvent(vector.event)
    expect(presenceJson(presence)).toBe(vector.canonical)
    const decision = presenceDisplayDecision(vector.event, {
      receiptAt: vector.receipt_at,
      configuredRepository: vector.configured_repository,
      readableRoots: vector.readable_roots,
      visibleTaskIds: vector.visible_tasks,
    })
    expect(decision.display).toBe(vector.display)
    expect(decision.reason).toBe(vector.display_reason)
  })

  it('keeps display policy out of canonical validity', () => {
    const future = corpus.vectors.find((vector) => vector.name === 'future-valid-not-displayed')!
    expect(validatePresenceEvent(future.event).op).toBe('viewing')
    expect(presenceDisplayDecision(future.event, {
      receiptAt: future.receipt_at,
      configuredRepository: future.configured_repository,
      readableRoots: future.readable_roots,
      visibleTaskIds: future.visible_tasks,
    })).toMatchObject({ display: false, reason: 'created-at-future' })
  })
})
