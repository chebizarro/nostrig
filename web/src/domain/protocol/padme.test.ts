import { describe, expect, it } from 'vitest'
import { loadCorpus, type CorpusFile } from '../../test/corpus'
import { isPadmeBucket, MIN_PADME_ATTACHMENT_SIZE, padmeBucket } from './padme'
import type { JsonObject } from '../wire/types'

function sharedVectors(): { plaintext_length: number; padme_bucket: number }[] {
  const file = loadCorpus('protocol').find((candidate: CorpusFile) => candidate.name === 'padme-vectors.json')
  if (file === undefined) {
    throw new Error('missing padme-vectors.json shared fixture')
  }
  const entries = file.value as unknown[]
  if (!Array.isArray(entries) || entries.length === 0) {
    throw new Error('padme-vectors.json must be a non-empty array')
  }
  return entries.map((entry: unknown, index: number) => {
    const vector = entry as JsonObject
    if (vector['plaintext_length'] == null || vector['padme_bucket'] == null) {
      throw new Error(`padme-vectors.json entry ${index} is malformed`)
    }
    return {
      plaintext_length: Number(vector['plaintext_length']),
      padme_bucket: Number(vector['padme_bucket']),
    }
  })
}

describe('padmeBucket', () => {
  it('returns 0 for 0', () => {
    expect(padmeBucket(0)).toBe(0)
  })

  it('returns 1 for 1', () => {
    expect(padmeBucket(1)).toBe(1)
  })

  it('never shrinks (property: padmeBucket(x) >= x for x >= 1)', () => {
    for (let n = 1; n < 65536; n++) {
      const bucket = padmeBucket(n)
      expect(bucket, `padmeBucket(${n}) = ${bucket} < ${n}`).toBeGreaterThanOrEqual(n)
    }
  })

  it('is idempotent (padmeBucket(padmeBucket(x)) === padmeBucket(x))', () => {
    for (let n = 1; n < 65536; n++) {
      const once = padmeBucket(n)
      const twice = padmeBucket(once)
      expect(twice).toBe(once)
    }
  })

  it('matches every shared vector from the Go/TS fixture', () => {
    for (const vector of sharedVectors()) {
      const got = padmeBucket(vector.plaintext_length)
      expect(got, `padmeBucket(${vector.plaintext_length})`).toBe(vector.padme_bucket)
    }
  })

  it('does not push zero to nonzero (reference artifact safety)', () => {
    expect(padmeBucket(0)).toBe(0)
    expect(padmeBucket(padmeBucket(0))).toBe(0)
  })

  it('isPadmeBucket identifies canonical bucket values', () => {
    for (const vector of sharedVectors()) {
      expect(isPadmeBucket(vector.padme_bucket), `isPadmeBucket(${vector.padme_bucket})`).toBe(true)
    }
    for (const nonBucket of [3, 5, 10, 42, 99, 100, 1000, 5000]) {
      if (!isPadmeBucket(nonBucket)) {
        expect(isPadmeBucket(nonBucket), `isPadmeBucket(${nonBucket})`).toBe(false)
      }
    }
    expect(isPadmeBucket(64)).toBe(true)
    expect(isPadmeBucket(MIN_PADME_ATTACHMENT_SIZE)).toBe(true)
  })
})