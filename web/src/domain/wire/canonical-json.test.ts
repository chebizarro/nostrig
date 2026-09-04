import { describe, expect, it } from 'vitest'
import {
  canonicalizeJson,
  encodeGoJson,
  encodeGoJsonSorted,
  encodeGoString,
  parseJsonPreservingNumbers,
  parseStrictJson,
} from './canonical-json'
import { sha256HexOfString } from './digest'
import { decodeNostrEvent, encodeNostrEvent, eventFingerprint } from './nostr-event'
import { loadCorpus } from '../../test/corpus'
import { JsonNumber, WireError, type JsonObject, type JsonValue } from './types'

function field(value: JsonValue | undefined, key: string): JsonValue | undefined {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) {
    return undefined
  }
  return (value as JsonObject)[key]
}

describe('Go-equivalent JSON encoding', () => {
  it('escapes the way Go escapes, not the way JavaScript does', () => {
    // Go HTML-escapes by default and spells the control characters JavaScript
    // gives short forms to in full. Both differences change a digest.
    expect(encodeGoString('a<b>c&d')).toBe('"a\\u003cb\\u003ec\\u0026d"')
    expect(encodeGoString('\b\f')).toBe('"\\u0008\\u000c"')
    expect(encodeGoString('\t\n\r"\\')).toBe('"\\t\\n\\r\\"\\\\"')
    expect(encodeGoString('  ')).toBe('"\\u2028\\u2029"')
    expect(encodeGoString('😀')).toBe('"😀"')
    expect(encodeGoString('\ud800')).toBe('"\\ufffd"')
  })

  it('keeps struct order but sorts decoded maps, exactly as Go does', () => {
    const struct: JsonObject = { zeta: 1, alpha: 2 }
    expect(encodeGoJson(struct)).toBe('{"zeta":1,"alpha":2}')
    expect(encodeGoJsonSorted(struct)).toBe('{"alpha":2,"zeta":1}')
    expect(canonicalizeJson('{"b":1,"a":{"d":2,"c":3}}')).toBe('{"a":{"c":3,"d":2},"b":1}')
  })

  it('preserves valid number literals and rejects non-JSON spellings', () => {
    expect(canonicalizeJson('{"a":1.50,"b":1e3,"c":-0,"d":1E+3}')).toBe(
      '{"a":1.50,"b":1e3,"c":-0,"d":1E+3}',
    )
    expect(parseJsonPreservingNumbers('7')).toBeInstanceOf(JsonNumber)
    expect(parseStrictJson('7')).toBe(7)

    for (const malformed of ['.5', '+1', '01', '1.', '1e', '1e+']) {
      expect(() => parseJsonPreservingNumbers(malformed)).toThrow(WireError)
    }
  })

  it('omits undefined fields rather than writing null', () => {
    expect(encodeGoJson({ present: 'yes', absent: undefined })).toBe('{"present":"yes"}')
    expect(encodeGoJson({ explicit: null })).toBe('{"explicit":null}')
  })

  it('refuses values the wire contract cannot carry', () => {
    expect(() => encodeGoJson(1.5)).toThrow(WireError)
    expect(() => encodeGoJson(Number.MAX_SAFE_INTEGER + 2)).toThrow(WireError)
    expect(() => parseStrictJson('{"a":1} {"b":2}')).toThrow(WireError)
    expect(() => parseStrictJson('{"a":1')).toThrow(WireError)
  })
})

describe('event codec certified against the Go materializer corpus', () => {
  const corpus = loadCorpus('materializer')

  it('round-trips every corpus event through the Go encoding', () => {
    let events = 0
    for (const file of corpus) {
      const steps = field(file.value, 'steps')
      if (!Array.isArray(steps)) {
        throw new Error(`${file.name} has no steps`)
      }
      for (const step of steps) {
        const raw = field(step, 'event')
        const decoded = decodeNostrEvent(JSON.parse(encodeGoJson(raw)) as unknown)
        // Re-encoding must reproduce the stored value exactly: field order,
        // the omission of a zero signature, and every escape inside `content`.
        expect(encodeNostrEvent(decoded)).toBe(encodeGoJson(raw))
        events += 1
      }
    }
    expect(events).toBeGreaterThan(50)
  })

  it('reproduces the fingerprints Go took over those same bytes', () => {
    // A replay basis stores each quarantined event together with the
    // fingerprint Go hashed from its encoded bytes. Recomputing it here proves
    // the encoder and the digest agree with Go byte-for-byte, which is what
    // makes an event-ID collision detectable in the browser at all.
    let checked = 0
    for (const file of corpus) {
      const observation = field(file.value, 'observation')
      const basis = field(observation, 'replay_basis')
      const pending = field(basis, 'pending')
      if (!Array.isArray(pending)) {
        continue
      }
      for (const record of pending) {
        const raw = field(record, 'event')
        const expected = field(record, 'fingerprint')
        const decoded = decodeNostrEvent(JSON.parse(encodeGoJson(raw)) as unknown)
        expect(eventFingerprint(decoded)).toBe(expected)
        checked += 1
      }
    }
    expect(checked).toBeGreaterThan(0)
  })

  it('reproduces the replay-basis digest Go computed over its own encoding', () => {
    let checked = 0
    for (const file of corpus) {
      const observation = field(file.value, 'observation')
      const basis = field(observation, 'replay_basis')
      if (basis === undefined || basis === null || typeof basis !== 'object') {
        continue
      }
      const stored = { ...(basis as JsonObject) }
      const expected = stored['digest']
      stored['digest'] = ''
      expect(sha256HexOfString(encodeGoJson(stored))).toBe(expected)
      checked += 1
    }
    expect(checked).toBeGreaterThan(0)
  })
})
