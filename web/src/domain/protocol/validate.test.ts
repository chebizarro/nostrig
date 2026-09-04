import { describe, expect, it } from 'vitest'
import { encodeGoJson } from '../wire/canonical-json'
import { decodeNostrEvent } from '../wire/nostr-event'
import { loadCorpus } from '../../test/corpus'
import { expectGoCanonicalEqual } from '../../test/canonical-match'
import { encodeTaskState } from './task-state'
import { frontierDigest, validateCollaborationEntityEvent, validateTaskCheckpointEvent } from './validate'
import type { JsonObject, JsonValue } from '../wire/types'

function field(value: JsonValue | undefined, key: string): JsonValue | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined
  }
  return (value as JsonObject)[key]
}

function reify(value: JsonValue | undefined): unknown {
  return JSON.parse(encodeGoJson(value)) as unknown
}

/**
 * The checkpoint validator, run against checkpoints Go actually built.
 *
 * The materializer corpus carries the exact kind-30911 event the reference
 * implementation constructs from each snapshot, tags and all. Validating those
 * here is the difference between "the validator compiles" and "the validator
 * accepts what the coordinator publishes": the tag/content agreement rules, the
 * d value, and the frontier digest are all reproduced rather than assumed.
 *
 * These fixture events are deliberately unsigned -- the Go fold documents that
 * it consumes already-verified events -- so this exercises structure only.
 * Identity is proven separately in `domain/nostr/verify.test.ts`, and the
 * ingest pipeline requires both.
 */
describe('kind-30911 checkpoint validation', () => {
  const corpus = loadCorpus('materializer')

  it('accepts every checkpoint event in the Go corpus and recovers its state', () => {
    let checked = 0
    for (const file of corpus) {
      const raw = field(field(file.value, 'restore'), 'checkpoint_event')
      if (raw === undefined) {
        continue
      }
      const event = decodeNostrEvent(reify(raw))
      const checkpoint = validateTaskCheckpointEvent(event)
      const snapshot = field(field(file.value, 'observation'), 'snapshot')
      expectGoCanonicalEqual(
        encodeTaskState(checkpoint.task),
        field(snapshot, 'task'),
        `${file.name} checkpoint task`,
      )
      expect(checkpoint.frontier_digest).toBe(frontierDigest(checkpoint.frontier))
      expect(checkpoint.compatibility_revision).toBe(field(snapshot, 'compatibility_revision'))
      checked += 1
    }
    expect(checked).toBeGreaterThan(0)
  })

  function corpusCheckpointEvent() {
    for (const file of corpus) {
      const raw = field(field(file.value, 'restore'), 'checkpoint_event')
      if (raw !== undefined) {
        return decodeNostrEvent(reify(raw))
      }
    }
    throw new Error('the corpus carries no checkpoint event')
  }

  it('refuses a checkpoint whose indexed tags disagree with its content', () => {
    const event = corpusCheckpointEvent()
    const tampered = {
      ...event,
      tags: event.tags.map((tag) => (tag[0] === 'status' ? ['status', 'closed'] : tag)),
    }
    expect(() => validateTaskCheckpointEvent(tampered)).toThrow(/must occur once and agree/)
  })

  it('refuses a checkpoint whose frontier digest does not match its frontier', () => {
    const event = corpusCheckpointEvent()
    const body = JSON.parse(event.content) as Record<string, unknown>
    body['frontier_digest'] = 'f'.repeat(64)
    expect(() => validateTaskCheckpointEvent({ ...event, content: JSON.stringify(body) })).toThrow(
      /frontier_digest does not match/,
    )
  })

  it('refuses a checkpoint addressed at a d value it does not name', () => {
    const event = corpusCheckpointEvent()
    const tampered = {
      ...event,
      tags: event.tags.map((tag) => (tag[0] === 'd' ? ['d', 'task:other:task-1'] : tag)),
    }
    expect(() => validateTaskCheckpointEvent(tampered)).toThrow(/tag "d" must occur once/)
  })

  it('refuses duplicate JSON fields rather than keeping the last one', () => {
    const event = corpusCheckpointEvent()
    const duplicated = event.content.replace('"repository":', '"repository":"x","repository":')
    expect(() => validateTaskCheckpointEvent({ ...event, content: duplicated })).toThrow(
      /duplicate JSON field/,
    )
  })

  it('refuses a checkpoint carrying a field it does not understand', () => {
    const event = corpusCheckpointEvent()
    const extended = event.content.replace(/^\{/, '{"invented":1,')
    expect(() => validateTaskCheckpointEvent({ ...event, content: extended })).toThrow(
      /unknown field "invented"/,
    )
  })
})

describe('kind-30910 entity envelope validation', () => {
  const repository = `30617:${'a'.repeat(64)}:manifest/repo`
  const author = 'b'.repeat(64)

  function entityEvent(overrides: { type?: string; id?: string; data?: unknown } = {}) {
    const type = overrides.type ?? 'organization'
    const id = overrides.id ?? 'acme'
    const namespace = type === 'organization' ? 'org' : type
    const escaped = repository.replace(/:/g, '%3A').replace(/\//g, '%2F')
    const content = JSON.stringify({
      schema: 'manifest.collaboration-entity.v1',
      type,
      scope: repository,
      id,
      data: overrides.data ?? { schema: 'manifest.organization-team.v1', id },
    })
    return {
      kind: 30910,
      id: '1'.repeat(64),
      pubkey: author,
      created_at: 100,
      tags: [
        ['s', 'manifest.collaboration-entity.v1'],
        ['d', `${namespace}:${escaped}:${id}`],
        ['t', `manifest:${type}`],
        ['a', repository],
      ],
      content,
      sig: '0'.repeat(128),
    }
  }

  it('accepts a well-formed entity and carries its data verbatim', () => {
    const entity = validateCollaborationEntityEvent(entityEvent())
    expect(entity.type).toBe('organization')
    expect(entity.scope).toBe(repository)
    expect(entity.data).toBe('{"schema":"manifest.organization-team.v1","id":"acme"}')
  })

  it('refuses an entity whose d tag does not address its own scope and id', () => {
    const event = entityEvent()
    const tampered = { ...event, tags: event.tags.map((tag) => (tag[0] === 'd' ? ['d', 'org:x:y'] : tag)) }
    expect(() => validateCollaborationEntityEvent(tampered)).toThrow(/tag "d" must occur once/)
  })

  it('refuses an unknown entity family', () => {
    expect(() => validateCollaborationEntityEvent(entityEvent({ type: 'invented' }))).toThrow(
      /unknown entity type/,
    )
  })

  it('requires the singleton families to use their reserved id', () => {
    expect(() =>
      validateCollaborationEntityEvent(entityEvent({ type: 'workflow-configuration', id: 'other' })),
    ).toThrow(/workflow configuration entity id must be current/)
  })

  it('refuses entity data that is not a JSON object', () => {
    expect(() => validateCollaborationEntityEvent(entityEvent({ data: [1, 2] }))).toThrow(
      /entity data must be a JSON object/,
    )
  })
})
