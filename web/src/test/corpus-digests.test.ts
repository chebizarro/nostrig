import { describe, expect, it } from 'vitest'
import { encodeGoJson } from '../domain/wire/canonical-json'
import { sha256HexOfString } from '../domain/wire/digest'
import { loadCorpus, type CorpusPackage } from './corpus'
import type { JsonObject, JsonValue } from '../domain/wire/types'

/**
 * All four Go-owned corpora, consumed directly and checked byte-for-byte.
 *
 * Every one of these corpora records a digest Go computed over its own
 * canonical encoding of the question it answered. Recomputing those digests in
 * TypeScript, from the files themselves, is the strongest cross-language
 * statement available without re-implementing each evaluator: it proves that
 * this package encodes a saved view, a notification derivation, a template
 * instantiation, and a task fold to exactly the bytes the reference
 * implementation does -- field order, `omitempty`, escaping, and number form
 * included.
 *
 * Those bytes are not incidental. A view's `input_digest` is how a cached
 * answer is checked rather than trusted, and a checkpoint's frontier digest is
 * how a relay peer addresses a task at all. An encoder that agreed only
 * "semantically" would produce different identifiers for the same facts, and
 * every one of those checks would silently stop meaning anything.
 */

function get(value: JsonValue | undefined, path: readonly string[]): JsonValue | undefined {
  let current = value
  for (const key of path) {
    if (current === null || current === undefined || typeof current !== 'object' || Array.isArray(current)) {
      return undefined
    }
    current = (current as JsonObject)[key]
  }
  return current
}

interface DigestRule {
  readonly pkg: CorpusPackage
  readonly about: string
  readonly source: readonly string[]
  readonly digest: readonly string[]
}

const rules: readonly DigestRule[] = [
  {
    pkg: 'savedview',
    about: 'the canonical evaluation question a saved view answered',
    source: ['input'],
    digest: ['result', 'evidence', 'input_digest'],
  },
  {
    pkg: 'notification',
    about: 'the canonical derivation question an inbox candidate answered',
    source: ['input'],
    digest: ['result', 'evidence', 'input_digest'],
  },
  {
    pkg: 'tasktemplate',
    about: 'a template issue instantiation',
    source: ['issue'],
    digest: ['issue_result', 'evidence', 'input_digest'],
  },
  {
    pkg: 'tasktemplate',
    about: 'a template project prefill',
    source: ['project'],
    digest: ['project_result', 'evidence', 'input_digest'],
  },
  {
    pkg: 'tasktemplate',
    about: 'a recurrence evaluation',
    source: ['recurrence'],
    digest: ['recurrence_result', 'evidence', 'input_digest'],
  },
  {
    pkg: 'tasktemplate',
    about: 'the effective answers an intake form resolved to',
    source: ['form_result', 'effective_answers'],
    digest: ['form_result', 'answers_digest'],
  },
]

describe('every Go corpus digest is reproducible from TypeScript', () => {
  const covered = new Set<CorpusPackage>()

  for (const rule of rules) {
    it(`${rule.pkg}: ${rule.about}`, () => {
      let checked = 0
      for (const file of loadCorpus(rule.pkg)) {
        const source = get(file.value, rule.source)
        const expected = get(file.value, rule.digest)
        if (source === undefined || expected === undefined) {
          // A corpus mixes vector kinds; a rule that does not apply to this
          // file is not a failure, but at least one file must exercise it.
          continue
        }
        expect(sha256HexOfString(encodeGoJson(source)), `${file.name} ${rule.digest.join('.')}`).toBe(
          expected,
        )
        checked += 1
      }
      expect(checked, `no ${rule.pkg} vector exercised ${rule.digest.join('.')}`).toBeGreaterThan(0)
      covered.add(rule.pkg)
    })
  }

  it('materializer: the checkpoint frontier digest', () => {
    // FrontierDigest is not a JSON digest: it is SHA-256 over each lowercase
    // event ID followed by one LF byte. It is checked here because a browser
    // that cannot reproduce it cannot verify a checkpoint it was handed.
    let checked = 0
    for (const file of loadCorpus('materializer')) {
      const snapshot = get(file.value, ['observation', 'snapshot'])
      const frontier = get(snapshot, ['frontier'])
      const expected = get(snapshot, ['frontier_digest'])
      if (!Array.isArray(frontier) || expected === undefined) {
        continue
      }
      const joined = frontier.map((id) => `${String(id).toLowerCase()}\n`).join('')
      expect(sha256HexOfString(joined), `${file.name} frontier_digest`).toBe(expected)
      checked += 1
    }
    expect(checked).toBeGreaterThan(0)
    covered.add('materializer')
  })

  it('consumes all four corpus families', () => {
    expect([...covered].sort()).toEqual(['materializer', 'notification', 'savedview', 'tasktemplate'])
  })
})
