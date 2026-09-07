import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { encodeGoJson, parseJsonPreservingNumbers } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import {
  deriveProjectTrend, projectTrendFactsDigest, type ProjectTrend, type ProjectTrendRequest,
} from './project-trend'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonObject, JsonValue } from '../wire/types'

/**
 * The Go-owned project/initiative trend corpus, consumed in place. What this
 * certifies: over the SAME signed events — task operations, kind-30910
 * project revisions, and project-health appends — this port reduces the same
 * roadmap graph at the same sampled instants and derives byte-identical facts
 * digests.
 */
const repositoryRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', '..', '..')
const corpusPath = join(repositoryRoot, 'internal', 'analytics', 'testdata', 'web', 'v1', 'analytics-project-trend.json')

interface Corpus {
  schema: string
  repository: string
  events: NostrEvent[]
  trend_vectors: Array<{
    name: string
    about: string
    request: { root: string; bucket: string; window_from: number; window_to: number }
    trend: ProjectTrend
  }>
}

const corpus = JSON.parse(readFileSync(corpusPath, 'utf8')) as Corpus

const requestOf = (vector: Corpus['trend_vectors'][number]): ProjectTrendRequest => ({
  repository: corpus.repository,
  root: vector.request.root,
  bucket: vector.request.bucket as ProjectTrendRequest['bucket'],
  windowFrom: vector.request.window_from,
  windowTo: vector.request.window_to,
})

describe('certified analytics project-trend derivation', () => {
  it('loads the Go fixture in place', () => {
    expect(corpus.schema).toBe('manifest.web-analytics-project-trend.v1')
    expect(corpus.trend_vectors.length).toBeGreaterThanOrEqual(3)
  })

  for (const vector of corpus.trend_vectors) {
    it(`derives ${vector.name} with a Go-identical facts digest`, () => {
      const derived = deriveProjectTrend(corpus.events, requestOf(vector))
      expect(derived.facts_digest).toBe(vector.trend.facts_digest)
      expect(derived.evidence_frontier_digest).toBe(vector.trend.evidence_frontier_digest)
    })

    it(`derives ${vector.name} structurally identical to the Go trend`, () => {
      expect(deriveProjectTrend(corpus.events, requestOf(vector))).toEqual(vector.trend)
    })

    it(`re-encodes ${vector.name}'s own digest payload to Go's bytes`, () => {
      const raw = parseJsonPreservingNumbers(readFileSync(corpusPath, 'utf8')) as JsonObject
      const entry = (raw.trend_vectors as JsonValue[])
        .map((value) => value as JsonObject)
        .find((value) => value.name === vector.name) as JsonObject
      const trend = entry.trend as JsonObject
      const payload: Record<string, JsonValue> = {
        repository: trend.repository ?? null,
        root: trend.root ?? null,
        root_event_id: trend.root_event_id ?? null,
        variant: trend.variant ?? null,
        window_from: trend.window_from ?? null,
        window_to: trend.window_to ?? null,
        bucket: trend.bucket ?? null,
        samples: trend.samples ?? null,
        health: trend.health_points ?? null,
        frontier: trend.evidence_frontier ?? null,
      }
      expect(sha256HexOfString(encodeGoJson(payload))).toBe(trend.facts_digest)
    })
  }

  it('reduces the graph from the revision in force at each instant, never today\'s applied backwards', () => {
    const vector = corpus.trend_vectors.find((candidate) => candidate.name === 'project-trend-alpha-day')
    const samples = (vector as Corpus['trend_vectors'][number]).trend.samples
    // The subproject's completing revision is signed mid-window: the samples
    // before it must not see it, and the ones after it must.
    expect((samples[0] as ProjectTrend['samples'][number]).subprojects.completed_count).toBe(0)
    expect((samples[samples.length - 1] as ProjectTrend['samples'][number]).subprojects.completed_count).toBe(1)
  })

  it('counts the regression and the deletion the way the CLI does', () => {
    const vector = corpus.trend_vectors.find((candidate) => candidate.name === 'project-trend-alpha-day')
    const samples = (vector as Corpus['trend_vectors'][number]).trend.samples
    const first = samples[0] as ProjectTrend['samples'][number]
    const second = samples[1] as ProjectTrend['samples'][number]
    expect(first.tasks.completed_count).toBe(2)
    expect(first.tasks.deleted_count).toBe(0)
    // task-e reopened and task-f was soft-deleted between the two instants.
    expect(second.tasks.completed_count).toBe(1)
    expect(second.tasks.deleted_count).toBe(1)
    // A deleted task leaves the actionable denominator rather than looking
    // like outstanding work forever.
    expect(second.tasks.actionable_denominator).toBe(5)
  })

  it('carries health as discrete signed readings scoped to the root', () => {
    const alpha = corpus.trend_vectors.find((candidate) => candidate.name === 'project-trend-alpha-day')
    const north = corpus.trend_vectors.find((candidate) => candidate.name === 'initiative-trend-north-day')
    expect((alpha as Corpus['trend_vectors'][number]).trend.health_points).toHaveLength(2)
    // The appends target alpha, so the initiative above it carries none: a
    // trend never inherits its children's readings.
    expect((north as Corpus['trend_vectors'][number]).trend.health_points).toBeUndefined()
  })

  it('derives its own window from the corpus when none is given', () => {
    const vector = corpus.trend_vectors.find((candidate) => candidate.name === 'project-trend-alpha-derived-window')
    const trend = (vector as Corpus['trend_vectors'][number]).trend
    const derived = deriveProjectTrend(corpus.events, {
      repository: corpus.repository, root: trend.root, bucket: 'window',
    })
    expect(derived.window_from).toBe(trend.window_from)
    expect(derived.window_to).toBe(trend.window_to)
    expect(derived.facts_digest).toBe(trend.facts_digest)
  })

  it('resolves a root by unique project id as well as by coordinate', () => {
    const vector = corpus.trend_vectors.find((candidate) => candidate.name === 'project-trend-alpha-day')
    const trend = (vector as Corpus['trend_vectors'][number]).trend
    const byId = deriveProjectTrend(corpus.events, {
      repository: corpus.repository, root: 'alpha', bucket: 'day',
      windowFrom: trend.window_from, windowTo: trend.window_to,
    })
    expect(byId.facts_digest).toBe(trend.facts_digest)
  })

  it('refuses an unknown root and an unknown bucket in the coordinator\'s words', () => {
    expect(() => deriveProjectTrend(corpus.events, {
      repository: corpus.repository, root: 'nowhere', bucket: 'day', windowFrom: 1, windowTo: 2,
    })).toThrowError('no project or initiative with id "nowhere" is projected in this repository')
    expect(() => deriveProjectTrend(corpus.events, {
      repository: corpus.repository, root: 'alpha', bucket: 'month' as ProjectTrendRequest['bucket'],
    })).toThrowError('"month" is not a v1 bucket width')
  })

  it('exports a digest helper that agrees with its own derivations', () => {
    const vector = corpus.trend_vectors[0] as Corpus['trend_vectors'][number]
    const derived = deriveProjectTrend(corpus.events, requestOf(vector))
    const { facts_digest, ...rest } = derived
    expect(projectTrendFactsDigest(rest)).toBe(facts_digest)
  })
})
