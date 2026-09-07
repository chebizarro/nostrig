import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { encodeGoJson, parseJsonPreservingNumbers } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import { burnupFactsDigest, deriveBurnup, type BurnupFacts, type BurnupRequest } from './burnup'
import { cycleBoundaryInstant } from './timeline'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonObject, JsonValue } from '../wire/types'

/**
 * The Go-owned burnup corpus, consumed in place from
 * internal/analytics/testdata/web/v1 exactly as every other certified corpus
 * is. What this file certifies: over the SAME signed events — task
 * operations AND the kind-30910 cycle revision — this port derives
 * byte-identical facts digests and a structurally identical burnup.
 */
const repositoryRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', '..', '..')
const corpusPath = join(repositoryRoot, 'internal', 'analytics', 'testdata', 'web', 'v1', 'analytics-burnup.json')

interface Corpus {
  schema: string
  repository: string
  events: NostrEvent[]
  burnup_vectors: Array<{
    name: string
    about: string
    request: { cycle: string; bucket: string }
    burnup: BurnupFacts
  }>
}

const corpus = JSON.parse(readFileSync(corpusPath, 'utf8')) as Corpus

describe('certified analytics burnup derivation', () => {
  it('loads the Go fixture in place', () => {
    expect(corpus.schema).toBe('manifest.web-analytics-burnup.v1')
    expect(corpus.burnup_vectors.length).toBeGreaterThanOrEqual(2)
  })

  for (const vector of corpus.burnup_vectors) {
    const request: BurnupRequest = {
      repository: corpus.repository,
      cycle: vector.request.cycle,
      bucket: vector.request.bucket as BurnupRequest['bucket'],
    }

    it(`derives ${vector.name} with a Go-identical facts digest`, () => {
      const derived = deriveBurnup(corpus.events, request)
      expect(derived.facts_digest).toBe(vector.burnup.facts_digest)
      expect(derived.evidence_frontier_digest).toBe(vector.burnup.evidence_frontier_digest)
    })

    it(`derives ${vector.name} structurally identical to the Go burnup`, () => {
      expect(deriveBurnup(corpus.events, request)).toEqual(vector.burnup)
    })

    it(`re-encodes ${vector.name}'s own digest payload to Go's bytes`, () => {
      const raw = parseJsonPreservingNumbers(readFileSync(corpusPath, 'utf8')) as JsonObject
      const entry = (raw.burnup_vectors as JsonValue[])
        .map((value) => value as JsonObject)
        .find((value) => value.name === vector.name) as JsonObject
      const burnup = entry.burnup as JsonObject
      const payload: Record<string, JsonValue> = {
        repository: burnup.repository ?? null,
        cycle: burnup.cycle ?? null,
        cycle_event_id: burnup.cycle_event_id ?? null,
        window_from: burnup.window_from ?? null,
        window_to: burnup.window_to ?? null,
        bucket: burnup.bucket ?? null,
        facts: burnup.task_facts ?? null,
        buckets: burnup.buckets ?? null,
        frontier: burnup.evidence_frontier ?? null,
      }
      expect(sha256HexOfString(encodeGoJson(payload))).toBe(burnup.facts_digest)
    })
  }

  it('resolves the cycle window in the cycle\'s own signed zone, not UTC', () => {
    const vector = corpus.burnup_vectors[0] as Corpus['burnup_vectors'][number]
    const facts = vector.burnup
    expect(facts.time_zone).toBe('America/Los_Angeles')
    expect(cycleBoundaryInstant(facts.time_zone, facts.start_date)).toBe(facts.window_from)
    expect(cycleBoundaryInstant(facts.time_zone, facts.end_date)).toBe(facts.window_to)
    // The zone is load-bearing: read as UTC the same dates give a different
    // instant, so a port that ignored time_zone would fail the digest.
    expect(Date.parse(`${facts.start_date}T00:00:00Z`) / 1000).not.toBe(facts.window_from)
  })

  it('counts the regression and the deletion the way the CLI does', () => {
    // The property nostrig-93l's materializer port bought: before it, neither
    // the reopen nor the soft delete folded in the browser, so these two
    // buckets would have disagreed with the CLI.
    const day = corpus.burnup_vectors.find((vector) => vector.name === 'burnup-cycle-day')
    const buckets = (day as Corpus['burnup_vectors'][number]).burnup.buckets
    const first = buckets[0] as BurnupFacts['buckets'][number]
    const second = buckets[1] as BurnupFacts['buckets'][number]
    expect(first.scope_tasks).toBe(6)
    expect(first.completed_tasks).toBe(2)
    // task-d left the cycle and task-f was soft-deleted: scope shrinks.
    expect(second.scope_tasks).toBe(4)
    expect(second.member_task_ids).not.toContain('task-f')
    // task-e reopened: it is outstanding again rather than permanently done.
    expect(second.completed_tasks).toBe(1)
    expect(second.completed_task_ids).not.toContain('task-e')
    expect(deriveBurnup(corpus.events, {
      repository: corpus.repository, cycle: (day as Corpus['burnup_vectors'][number]).request.cycle, bucket: 'day',
    }).buckets).toEqual(buckets)
  })

  it('refuses an unknown bucket and an unprojected cycle in the coordinator\'s words', () => {
    const cycle = (corpus.burnup_vectors[0] as Corpus['burnup_vectors'][number]).request.cycle
    expect(() => deriveBurnup(corpus.events, {
      repository: corpus.repository, cycle, bucket: 'month' as BurnupRequest['bucket'],
    })).toThrowError('"month" is not a v1 bucket width')
    expect(() => deriveBurnup(corpus.events, {
      repository: corpus.repository, cycle: '30910:x:cycle:absent', bucket: 'day',
    })).toThrowError('is not projected in repository')
  })

  it('exports a digest helper that agrees with its own derivations', () => {
    const vector = corpus.burnup_vectors[0] as Corpus['burnup_vectors'][number]
    const derived = deriveBurnup(corpus.events, {
      repository: corpus.repository, cycle: vector.request.cycle,
      bucket: vector.request.bucket as BurnupRequest['bucket'],
    })
    const { facts_digest, ...rest } = derived
    expect(burnupFactsDigest(rest)).toBe(facts_digest)
  })
})
