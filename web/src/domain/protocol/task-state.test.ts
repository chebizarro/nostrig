import { describe, expect, it } from 'vitest'
import { encodeGoJson } from '../wire/canonical-json'
import { expectGoCanonicalEqual } from '../../test/canonical-match'
import { loadCorpus } from '../../test/corpus'
import { decodeTaskState } from './decode-task-state'
import { encodeTaskState } from './task-state'
import type { JsonObject, JsonValue } from '../wire/types'

function field(value: JsonValue | undefined, key: string): JsonValue | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined
  }
  return (value as JsonObject)[key]
}

function* everyTaskState(value: JsonValue | undefined): Generator<{ path: string; state: JsonValue }> {
  const observation = field(value, 'observation')
  const state = field(observation, 'state')
  if (state !== undefined) {
    yield { path: 'observation.state', state }
  }
  const task = field(field(observation, 'snapshot'), 'task')
  if (task !== undefined) {
    yield { path: 'observation.snapshot.task', state: task }
  }
  const restore = field(value, 'restore')
  const restored = field(field(restore, 'observation'), 'state')
  if (restored !== undefined) {
    yield { path: 'restore.observation.state', state: restored }
  }
  const restoredTask = field(field(field(restore, 'observation'), 'snapshot'), 'task')
  if (restoredTask !== undefined) {
    yield { path: 'restore.observation.snapshot.task', state: restoredTask }
  }
}

/**
 * The task-state codec, certified against Go's own output.
 *
 * Every materialized state in the corpus is decoded closed and re-encoded. A
 * field emitted in the wrong position, an `omitempty` rule applied to the wrong
 * field, or a number rendered differently would all change these bytes -- and
 * the checkpoint's compatibility revision and frontier digest are taken over
 * them, so "close enough" would produce a task the coordinator cannot address.
 */
describe('TaskStateV3 codec', () => {
  const corpus = loadCorpus('materializer')

  it('re-encodes every materialized state in the corpus byte-for-byte', () => {
    let checked = 0
    for (const file of corpus) {
      for (const { path, state } of everyTaskState(file.value)) {
        const decoded = decodeTaskState(JSON.parse(encodeGoJson(state)) as unknown)
        expectGoCanonicalEqual(encodeTaskState(decoded), state, `${file.name} ${path}`)
        checked += 1
      }
    }
    expect(checked).toBeGreaterThanOrEqual(corpus.length * 2)
  })

  it('round-trips artifact expires_at without changing the absent form', () => {
    const sha256 = 'a'.repeat(64)
    const withoutExpiry = decodeTaskState({
      id: 'task-1', title: 't', status: 'open', status_category: 'unstarted',
      evidence: [{ url: `https://blossom.test/${sha256}`, sha256 }],
    })
    expect(encodeGoJson(encodeTaskState(withoutExpiry))).not.toContain('expires_at')

    const withExpiry = decodeTaskState({
      id: 'task-1', title: 't', status: 'open', status_category: 'unstarted',
      evidence: [{ url: `https://blossom.test/${sha256}`, sha256, expires_at: 1_800_000_000 }],
    })
    expect(withExpiry.evidence?.[0]?.expires_at).toBe(1_800_000_000)
    expect(encodeGoJson(encodeTaskState(withExpiry))).toContain(`"sha256":"${sha256}","expires_at":1800000000`)
    expect(() => decodeTaskState({
      id: 'task-1', title: 't', status: 'open', status_category: 'unstarted',
      evidence: [{ url: `https://blossom.test/${sha256}`, sha256, expires_at: 1.5 }],
    })).toThrow(/evidence\[0\]\.expires_at/)
  })

  it('refuses a task state carrying a field it does not understand', () => {
    expect(() => decodeTaskState({ id: 'task-1', title: 't', status: 'open', invented: 1 })).toThrow(
      /unknown field "invented"/,
    )
  })

  it('refuses a status category outside the closed vocabulary', () => {
    expect(() =>
      decodeTaskState({ id: 'task-1', title: 't', status: 'open', status_category: 'nearly' }),
    ).toThrow(/unknown status category/)
  })
})
