import { describe, expect, it } from 'vitest'
import { expectGoCanonicalEqual } from '../../test/canonical-match'
import { loadCorpus } from '../../test/corpus'
import { encodeGoJson } from '../wire/canonical-json'
import type { JsonValue } from '../wire/types'
import {
  encodeEvaluationResult,
  evaluate,
  resolveViewDateBound,
  type EvaluationInput,
  type EvaluationOptions,
  type EvaluationResult,
} from './index'

interface SavedViewVector {
  name: string
  about: string
  options: EvaluationOptions
  input: EvaluationInput
  error?: string
  result?: EvaluationResult
}

function reify(value: JsonValue): unknown {
  return JSON.parse(encodeGoJson(value)) as unknown
}

const corpus = loadCorpus('savedview').map((file) => ({
  file: file.name,
  vector: reify(file.value) as SavedViewVector,
}))

function observable(result: EvaluationResult): EvaluationResult {
  return JSON.parse(encodeGoJson(encodeEvaluationResult(result))) as EvaluationResult
}

describe('complete saved-view corpus certification', () => {
  it('loads the complete eight-vector Go corpus directly', () => {
    expect(corpus).toHaveLength(8)
    expect(corpus.map(({ file }) => file)).toEqual([
      'full-text-relevance.json',
      'graph-bounded-traversal.json',
      'graph-incomplete-is-unknown.json',
      'grouping-by-project.json',
      'limit-truncates-the-ordered-page.json',
      'nested-or-not.json',
      'relative-dates-across-a-dst-boundary.json',
      'status-in-default-sort.json',
    ])
  })

  it.each(corpus)('$file replays byte-identically', ({ file, vector }) => {
    expect(vector.about, `${file} must state what it proves`).not.toBe('')
    if (vector.error !== undefined) {
      expect(() => evaluate(vector.input, vector.options)).toThrow(vector.error)
      return
    }
    expect(vector.result, `${file} must carry a result`).toBeDefined()
    const actual = evaluate(vector.input, vector.options)
    expectGoCanonicalEqual(
      encodeEvaluationResult(actual),
      vector.result as unknown as JsonValue,
      file,
    )
    expect(observable(actual), `${file} observable shape`).toEqual(vector.result)
  })
})

describe('saved-view source-parity regressions', () => {
  const incomplete = (): SavedViewVector => corpus.find(({ vector }) => vector.name === 'graph-incomplete-is-unknown')?.vector as SavedViewVector
  const dates = (): SavedViewVector => corpus.find(({ vector }) => vector.name === 'relative-dates-across-a-dst-boundary')?.vector as SavedViewVector

  it('canonicalizes store-order permutations before evaluating or hashing', () => {
    const candidate = corpus.find(({ vector }) => vector.name === 'graph-bounded-traversal')?.vector as SavedViewVector
    const permuted = structuredClone(candidate.input)
    permuted.facts.tasks.reverse()
    permuted.facts.graph.edges?.reverse()
    const expected = observable(evaluate(candidate.input, candidate.options))
    const actual = observable(evaluate(permuted, candidate.options))
    expect(actual).toEqual(expected)
    expect(actual.evidence.input_digest).toBe(expected.evidence.input_digest)
    expect(actual.evidence.result_digest).toBe(expected.evidence.result_digest)
  })

  it('refuses a qualified answer unless the caller explicitly permits it', () => {
    const candidate = incomplete()
    expect(() => evaluate(candidate.input)).toThrow(
      'saved view evaluation evidence is incomplete: graph-incomplete',
    )
  })

  it('resolves relative local days across the frozen spring-forward boundary', () => {
    const candidate = dates()
    expect(resolveViewDateBound({ relative_days: 0 }, candidate.input.evaluated_at, candidate.input.view.time_zone)).toBe(1772956800)
    expect(resolveViewDateBound({ relative_days: 1 }, candidate.input.evaluated_at, candidate.input.view.time_zone)).toBe(1773039600)
    expect(1773039600 - 1772956800).toBe(23 * 60 * 60)
  })

  it('is deterministic and does not mutate the supplied question or options', () => {
    const candidate = dates()
    const inputBefore = JSON.stringify(candidate.input)
    const optionsBefore = JSON.stringify(candidate.options)
    const left = observable(evaluate(candidate.input, candidate.options))
    const right = observable(evaluate(candidate.input, candidate.options))
    expect(left).toEqual(right)
    expect(JSON.stringify(candidate.input)).toBe(inputBefore)
    expect(JSON.stringify(candidate.options)).toBe(optionsBefore)
  })
})
