import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { loadCorpus } from '../../test/corpus'
import { encodeGoJson } from '../wire/canonical-json'
import type { JsonValue } from '../wire/types'
import { evaluateNotification, type EvaluationInput } from './index'

const directory = dirname(fileURLToPath(import.meta.url))
const productionFiles = ['evaluate.ts', 'index.ts', 'types.ts'] as const

function fixture(index: number): EvaluationInput {
  const value = loadCorpus('notification')[index]?.value
  if (value === undefined) throw new Error(`missing notification fixture ${index}`)
  return JSON.parse(encodeGoJson(value))['input'] as EvaluationInput
}

describe('notification derivation purity', () => {
  it('directly imports no clock, filesystem, I/O, network, database, or entropy APIs', () => {
    const source = productionFiles.map((file) => readFileSync(join(directory, file), 'utf8')).join('\n')
    const specifiers = [...source.matchAll(/\b(?:from\s+|import\s*\()(['"])([^'"]+)\1/g)]
      .map((match) => match[2] as string)
    const forbidden = /^(?:node:)?(?:fs|fs\/promises|os|path|stream|net|http|https|tls|dgram|dns|crypto|perf_hooks|timers|timers\/promises|sqlite|database)(?:\/|$)/
    expect(specifiers.filter((specifier) => forbidden.test(specifier))).toEqual([])
    const nonDeterministicCalls = [
      ['Da', 'te\\.now'],
      ['new\\s+Da', 'te'],
      ['performance', '\\.now'],
      ['Math', '\\.random'],
      ['crypto', '\\.getRandomValues'],
    ].map((parts) => parts.join('')).join('|')
    expect(source).not.toMatch(new RegExp(`\\b(?:${nonDeterministicCalls})\\b`))
  })

  it('is deterministic, does not mutate its question, and fails closed with no partial output', () => {
    const complete = fixture(0)
    const before = encodeGoJson(complete as unknown as JsonValue)
    const first = evaluateNotification(complete)
    const second = evaluateNotification(complete)
    expect(first).toEqual(second)
    expect(encodeGoJson(complete as unknown as JsonValue)).toBe(before)

    const incomplete = evaluateNotification(fixture(3))
    expect(incomplete.error).toBe(
      'notification derivation evidence is incomplete: [facts-incomplete open-coverage-gaps]',
    )
    expect(incomplete.result).not.toHaveProperty('candidates')
    expect(incomplete.result).not.toHaveProperty('omissions')
    expect(incomplete.result.evidence).toMatchObject({
      complete: false,
      candidate_count: 0,
      omission_count: 0,
    })
  })
})
