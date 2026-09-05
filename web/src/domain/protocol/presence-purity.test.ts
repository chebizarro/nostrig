import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { presenceDisplayDecision, presenceJson, validatePresenceEvent } from './presence'
import type { NostrEvent } from '../wire/nostr-event'

const source = readFileSync(join(dirname(fileURLToPath(import.meta.url)), 'presence.ts'), 'utf8')

describe('presence codec purity', () => {
  it('imports no relay, storage, network, clock, database, filesystem, or entropy implementation', () => {
    expect(source).not.toMatch(/from\s+['"][^'"]*\/(?:relay|store|materializer)\//)
    expect(source).not.toMatch(/\b(?:Date\.now|new\s+Date|Math\.random|fetch|WebSocket|indexedDB|crypto\.getRandomValues)\b/)
  })

  it('is deterministic and does not mutate its event or policy question', () => {
    const root = 'a'.repeat(64), repository = `30617:${root}:manifest`
    const event = {
      id: '1'.repeat(64), pubkey: root, sig: '2'.repeat(128), kind: 20900, created_at: 100,
      tags: [['s', 'manifest.presence.v1'], ['t', 'manifest:presence'], ['o', 'viewing'], ['a', repository], ['p', root]],
      content: JSON.stringify({ schema: 'manifest.presence.v1', op: 'viewing', scope: repository, target: 'task-1', recipients: [root], expires_at: 175 }),
    } as NostrEvent
    const context = { receiptAt: 100, configuredRepository: repository, readableRoots: [root], visibleTaskIds: ['task-1'] }
    const before = JSON.stringify({ event, context })
    expect(presenceJson(validatePresenceEvent(event))).toBe(presenceJson(validatePresenceEvent(event)))
    expect(presenceDisplayDecision(event, context)).toEqual(presenceDisplayDecision(event, context))
    expect(JSON.stringify({ event, context })).toBe(before)
  })
})
