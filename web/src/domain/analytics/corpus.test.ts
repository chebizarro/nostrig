import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { encodeGoJson, parseJsonPreservingNumbers } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import { deriveSeries, seriesFactsDigest, type SeriesFacts, type SeriesRequest } from './series'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonObject, JsonValue } from '../wire/types'

/**
 * The Go-owned analytics series corpus, consumed in place from
 * internal/analytics/testdata/web/v1 exactly as every other certified corpus
 * is: a copy would drift, and drift would be a browser and a CLI deriving two
 * different answers from one corpus without either noticing.
 *
 * What this file certifies: over the SAME signed task operations, this port
 * derives byte-identical facts digests and structurally identical series. The
 * browser in production derives from its own projections at its own qualified
 * frontier — digests agree with a CLI derivation only at equal frontiers, and
 * differing digests at differing frontiers are the evidence system working.
 */
const repositoryRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', '..', '..')
const corpusPath = join(repositoryRoot, 'internal', 'analytics', 'testdata', 'web', 'v1', 'analytics-series.json')

interface Corpus {
  schema: string
  repository: string
  events: NostrEvent[]
  vectors: Array<{
    name: string
    about: string
    request: { measure: string; dimension: string; window_from: number; window_to: number; bucket: string }
    series: SeriesFacts
  }>
}

const corpus = JSON.parse(readFileSync(corpusPath, 'utf8')) as Corpus

describe('certified analytics series derivation', () => {
  it('loads the Go fixture in place', () => {
    expect(corpus.schema).toBe('manifest.web-analytics-series.v1')
    expect(corpus.vectors.length).toBeGreaterThanOrEqual(6)
  })

  for (const vector of corpus.vectors) {
    const request: SeriesRequest = {
      repository: corpus.repository,
      measure: vector.request.measure as SeriesRequest['measure'],
      dimension: vector.request.dimension as SeriesRequest['dimension'],
      windowFrom: vector.request.window_from,
      windowTo: vector.request.window_to,
      bucket: vector.request.bucket as SeriesRequest['bucket'],
    }

    it(`derives ${vector.name} with a Go-identical facts digest`, () => {
      const derived = deriveSeries(corpus.events, request)
      expect(derived.facts_digest).toBe(vector.series.facts_digest)
      expect(derived.evidence_frontier_digest).toBe(vector.series.evidence_frontier_digest)
    })

    it(`derives ${vector.name} structurally identical to the Go series`, () => {
      const derived = deriveSeries(corpus.events, request)
      // evidence_generation is workspace-local and already absent from the
      // certified file; everything else must agree exactly.
      expect(derived).toEqual(vector.series)
    })

    it(`re-encodes ${vector.name}'s own digest payload to Go's bytes`, () => {
      // Independent of the derivation: recompute the digest from the FILE's
      // carried facts, proving the encoder agreement even where a derivation
      // bug could accidentally cancel out.
      const raw = parseJsonPreservingNumbers(readFileSync(corpusPath, 'utf8')) as JsonObject
      const vectors = raw.vectors as JsonValue[]
      const entry = vectors
        .map((value) => value as JsonObject)
        .find((value) => value.name === vector.name) as JsonObject
      const series = entry.series as JsonObject
      const payload: Record<string, JsonValue> = {
        repository: series.repository ?? null,
        measure: series.measure ?? null,
        dimension: series.dimension ?? null,
        window_from: series.window_from ?? null,
        window_to: series.window_to ?? null,
        bucket: series.bucket ?? null,
        facts: series.task_facts ?? null,
        groups: series.groups ?? null,
        totals: series.totals ?? null,
        frontier: series.evidence_frontier ?? null,
      }
      expect(sha256HexOfString(encodeGoJson(payload))).toBe(series.facts_digest)
    })
  }

  it('refuses an unknown measure in the coordinator\'s words', () => {
    const request: SeriesRequest = {
      repository: corpus.repository, measure: 'velocity' as SeriesRequest['measure'],
      dimension: 'team', windowFrom: 1, windowTo: 2, bucket: 'window',
    }
    expect(() => deriveSeries(corpus.events, request))
      .toThrowError('is not a v1 analytics measure; the vocabulary is closed and an extension is a new schema name')
  })

  /**
   * FAIL-IF-IMPROVED: customer_tier was refused here with a stated CLI-only
   * boundary ("the customer_tier dimension derives in the CLI only in v1;
   * the browser does not hold its attribution evidence"). nostrig-50k moved
   * that boundary, so these assert the dimension is LIVE and that it
   * attributes by the admission-cut rule rather than any easier one. If the
   * refusal ever returns, or the attribution silently starts reading current
   * tiers, this fails rather than accepting the regression.
   */
  const tierVector = (): Corpus['vectors'][number] =>
    corpus.vectors.find((candidate) => candidate.name === 'throughput-customer-tier-window') as Corpus['vectors'][number]
  const tierRequest = (): SeriesRequest => ({
    repository: corpus.repository, measure: 'throughput', dimension: 'customer_tier',
    windowFrom: tierVector().request.window_from, windowTo: tierVector().request.window_to,
    bucket: 'window',
  })

  it('admits the customer_tier dimension the browser used to refuse', () => {
    expect(tierVector(), 'the corpus must carry a customer_tier vector').toBeDefined()
    const derived = deriveSeries(corpus.events, tierRequest())
    expect(derived.facts_digest).toBe(tierVector().series.facts_digest)
    expect(JSON.stringify(derived)).not.toContain('derives in the CLI only in v1')
  })

  it('attributes the tier in force at the intake admission cut, not the current tier', () => {
    const derived = deriveSeries(corpus.events, tierRequest())
    const groups = (derived.groups ?? []).map((group) => group.value)
    // acme was "standard", became "strategic" before its intake was
    // submitted, and became "enterprise" long after. The attributed tier is
    // the one in force at the cut.
    expect(groups).toEqual(['standard', 'strategic'])
    // "enterprise" is BOTH acme's current tier AND the archived aardvark's
    // tier, so its absence proves two rules at once: the cut is read from
    // history, and an archived customer never wins a link.
    expect(groups).not.toContain('enterprise')
    // The attribution's evidence is cited, so the reading can be checked
    // against the events it rests on.
    expect(derived.evidence_frontier?.length).toBeGreaterThan(
      (deriveSeries(corpus.events, { ...tierRequest(), dimension: 'team' }).evidence_frontier ?? []).length,
    )
  })

  it('leaves an unattributed task out of every tier group but inside the totals', () => {
    const derived = deriveSeries(corpus.events, tierRequest())
    const grouped = (derived.groups ?? []).reduce((sum, group) => sum + group.aggregate.tasks, 0)
    // Three tasks completed; only two are attributed to a customer. The
    // third is not silently dropped from the total, and not silently given
    // an empty-string tier group either.
    expect(derived.totals.aggregate.tasks).toBe(3)
    expect(grouped).toBe(2)
  })

  it('exports a digest helper that agrees with its own derivations', () => {
    const first = corpus.vectors[0] as Corpus['vectors'][number]
    const derived = deriveSeries(corpus.events, {
      repository: corpus.repository, measure: 'throughput', dimension: 'team',
      windowFrom: first.request.window_from, windowTo: first.request.window_to,
      bucket: 'day',
    })
    const { facts_digest, ...rest } = derived
    expect(seriesFactsDigest(rest)).toBe(facts_digest)
  })
})
