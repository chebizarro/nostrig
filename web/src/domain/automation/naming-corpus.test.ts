import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { loadCorpus } from '../../test/corpus'
import { generateBranchName, parseGeneratedBranch } from './naming'

interface Corpus {
  readonly version: string
  readonly branch_vectors: readonly {
    readonly name: string
    readonly input: {
      readonly repository: string
      readonly canonical_task_id: string
      readonly title: string
      readonly certified_display_alias?: string
    }
    readonly output?: string
    readonly error?: boolean
  }[]
  readonly parse_vectors: readonly {
    readonly name: string
    readonly input: string
    readonly valid: boolean
    readonly reference_slug?: string
    readonly identity8?: string
  }[]
}

const file = loadCorpus('developmentautomation').find((candidate) => candidate.name === 'naming-magic.json')
if (file === undefined) throw new Error('Go naming/magic corpus is missing')
const corpus = JSON.parse(file.text) as Corpus

describe('Go-owned automation naming corpus', () => {
  it('produces byte-identical branch suggestions', () => {
    expect(corpus.version).toBe('v1')
    for (const vector of corpus.branch_vectors) {
      const invoke = () => generateBranchName({
        repository: vector.input.repository,
        canonicalTaskId: vector.input.canonical_task_id,
        title: vector.input.title,
        certifiedDisplayAlias: vector.input.certified_display_alias,
      })
      if (vector.error === true) {
        expect(invoke, vector.name).toThrow()
      } else {
        expect(invoke(), vector.name).toBe(vector.output)
      }
    }
  })

  it('accepts and rejects the same generated branch spellings', () => {
    for (const vector of corpus.parse_vectors) {
      const invoke = () => parseGeneratedBranch(vector.input)
      if (!vector.valid) {
        expect(invoke, vector.name).toThrow()
      } else {
        expect(invoke(), vector.name).toEqual({
          name: vector.input,
          referenceSlug: vector.reference_slug,
          identity8: vector.identity8,
        })
      }
    }
  })

  it('keeps the naming module pure', () => {
    const source = readFileSync(new URL('./naming.ts', import.meta.url), 'utf8')
    expect(source).not.toMatch(/from ['"].*(worker|ui|store|relay|mutation|api|graphql)/)
  })
})
