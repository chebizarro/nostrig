import { JsonNumber, RawJson, WireError, type JsonObject, type JsonValue, type ReadonlyJsonValue } from './types'

/**
 * A Go-equivalent JSON encoder.
 *
 * The corpora this package is certified against are bytes produced by Go, and
 * several values inside them -- replay-basis digests, frontier digests, the V2
 * compatibility revision, event fingerprints -- are hashes *of* those bytes. So
 * "equivalent semantics" is not enough: the browser has to be able to produce
 * the same bytes, or it cannot reproduce the identifiers the protocol is
 * addressed by.
 *
 * Two Go encodings are reproduced here, and they are not the same thing:
 *
 *  - `encodeGoJson` mirrors `encoding/json` marshalling a struct: field order is
 *    the order the caller inserted keys in, and an omitted field is absent
 *    rather than null. Callers mirror Go's struct declaration order; that is
 *    deliberate, because Go's own output has no other rule.
 *  - `canonicalizeJson` mirrors `encoding/json` marshalling a decoded
 *    `map[string]any`, which sorts keys. That is the function the materializer
 *    applies to operation values, so a payload's canonical form is
 *    key-sorted while the structures around it are not.
 */

const ESCAPE_TABLE: readonly string[] = buildEscapeTable()
const UTF8_ENCODER = new TextEncoder()

function buildEscapeTable(): readonly string[] {
  const table: string[] = new Array<string>(0x80).fill('')
  for (let code = 0; code < 0x20; code += 1) {
    table[code] = `\\u00${code.toString(16).padStart(2, '0')}`
  }
  table[0x09] = '\\t'
  table[0x0a] = '\\n'
  table[0x0d] = '\\r'
  table[0x22] = '\\"'
  table[0x5c] = '\\\\'
  // Go's encoder HTML-escapes by default, and so does the easyjson writer the
  // event codec uses. Reproducing that is not cosmetic: it changes the bytes a
  // digest is taken over.
  table[0x3c] = '\\u003c'
  table[0x3e] = '\\u003e'
  table[0x26] = '\\u0026'
  return table
}

export function encodeGoString(value: string): string {
  let out = '"'
  let plainFrom = 0
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    let replacement: string | undefined
    if (code < 0x80) {
      const escaped = ESCAPE_TABLE[code]
      if (escaped !== undefined && escaped.length !== 0) {
        replacement = escaped
      }
    } else if (code === 0x2028) {
      replacement = '\\u2028'
    } else if (code === 0x2029) {
      replacement = '\\u2029'
    } else if (code >= 0xd800 && code <= 0xdfff) {
      // A lone surrogate is not valid UTF-8. Go replaces it; so do we, rather
      // than emitting bytes no other implementation would agree with. A
      // well-formed pair is left alone.
      const paired =
        code <= 0xdbff
          ? i + 1 < value.length && isLowSurrogate(value.charCodeAt(i + 1))
          : i > 0 && isHighSurrogate(value.charCodeAt(i - 1))
      if (!paired) {
        replacement = '\\ufffd'
      }
    }
    if (replacement !== undefined) {
      out += value.slice(plainFrom, i)
      out += replacement
      plainFrom = i + 1
    }
  }
  out += value.slice(plainFrom)
  return `${out}"`
}

function isLowSurrogate(code: number): boolean {
  return code >= 0xdc00 && code <= 0xdfff
}

function isHighSurrogate(code: number): boolean {
  return code >= 0xd800 && code <= 0xdbff
}

export function encodeGoNumber(value: number): string {
  if (!Number.isFinite(value)) {
    throw new WireError('', 'a non-finite number has no JSON encoding')
  }
  if (!Number.isInteger(value)) {
    throw new WireError('', `number ${value} is not an integer; the wire contract carries no floats`)
  }
  if (!Number.isSafeInteger(value)) {
    throw new WireError('', `number ${value} is outside the safe integer range`)
  }
  return String(value)
}

interface EncodeOptions {
  readonly sortKeys: boolean
}

function encode(value: ReadonlyJsonValue | undefined, options: EncodeOptions): string {
  if (value === undefined || value === null) {
    return 'null'
  }
  if (value instanceof JsonNumber) {
    return value.literal
  }
  if (value instanceof RawJson) {
    return value.text
  }
  switch (typeof value) {
    case 'string':
      return encodeGoString(value)
    case 'number':
      return encodeGoNumber(value)
    case 'boolean':
      return value ? 'true' : 'false'
    default:
      break
  }
  if (Array.isArray(value)) {
    return `[${value.map((entry) => encode(entry, options)).join(',')}]`
  }
  const source = value as { readonly [key: string]: ReadonlyJsonValue | undefined }
  let keys = Object.keys(source).filter((key) => source[key] !== undefined)
  if (options.sortKeys) {
    keys = keys.sort(compareGoStrings)
  }
  const parts = keys.map((key) => `${encodeGoString(key)}:${encode(source[key], options)}`)
  return `{${parts.join(',')}}`
}

/** Compares strings bytewise as UTF-8, the way Go's `sort.Strings` does. */
export function compareGoStrings(left: string, right: string): number {
  if (left === right) {
    return 0
  }
  const leftBytes = UTF8_ENCODER.encode(left)
  const rightBytes = UTF8_ENCODER.encode(right)
  const common = Math.min(leftBytes.length, rightBytes.length)
  for (let index = 0; index < common; index += 1) {
    const difference = (leftBytes[index] as number) - (rightBytes[index] as number)
    if (difference !== 0) {
      return difference < 0 ? -1 : 1
    }
  }
  return leftBytes.length < rightBytes.length ? -1 : 1
}

/** Encodes in Go struct order: keys stay in insertion order. */
export function encodeGoJson(value: ReadonlyJsonValue | undefined): string {
  return encode(value, { sortKeys: false })
}

/** Encodes with sorted keys, the way Go marshals a decoded `map[string]any`. */
export function encodeGoJsonSorted(value: ReadonlyJsonValue | undefined): string {
  return encode(value, { sortKeys: true })
}

/**
 * Reproduces the materializer's `canonicalJSON`: decode exactly one JSON value
 * preserving number literals, then re-encode it with sorted object keys.
 */
export function canonicalizeJson(text: string): string {
  return encodeGoJsonSorted(parseJsonPreservingNumbers(text))
}

class JsonParser {
  private readonly text: string
  private readonly rejectDuplicateKeys: boolean
  private index = 0

  constructor(text: string, rejectDuplicateKeys = false) {
    this.text = text
    this.rejectDuplicateKeys = rejectDuplicateKeys
  }

  parseSingleValue(): JsonValue {
    this.skipWhitespace()
    const value = this.parseValue()
    this.skipWhitespace()
    if (this.index !== this.text.length) {
      throw new WireError('', 'multiple JSON values')
    }
    return value
  }

  private fail(message: string): never {
    throw new WireError('', `${message} at offset ${this.index}`)
  }

  private skipWhitespace(): void {
    while (this.index < this.text.length) {
      const ch = this.text[this.index] as string
      if (ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r') {
        this.index += 1
        continue
      }
      break
    }
  }

  private parseValue(): JsonValue {
    if (this.index >= this.text.length) {
      this.fail('unexpected end of JSON input')
    }
    const ch = this.text[this.index] as string
    switch (ch) {
      case '{':
        return this.parseObject()
      case '[':
        return this.parseArray()
      case '"':
        return this.parseString()
      case 't':
        this.expect('true')
        return true
      case 'f':
        this.expect('false')
        return false
      case 'n':
        this.expect('null')
        return null
      default:
        return this.parseNumber()
    }
  }

  private expect(literal: string): void {
    if (this.text.startsWith(literal, this.index)) {
      this.index += literal.length
      return
    }
    this.fail(`expected ${literal}`)
  }

  private parseObject(): JsonObject {
    this.index += 1
    const result: JsonObject = {}
    this.skipWhitespace()
    if (this.text[this.index] === '}') {
      this.index += 1
      return result
    }
    for (;;) {
      this.skipWhitespace()
      if (this.text[this.index] !== '"') {
        this.fail('object keys must be strings')
      }
      const key = this.parseString()
      if (this.rejectDuplicateKeys && Object.prototype.hasOwnProperty.call(result, key)) {
        // JSON.parse keeps the last of a duplicated key. A relay could then
        // hand two peers the same bytes and have them agree on different
        // content, so a duplicate is refused rather than resolved.
        throw new WireError('', `duplicate JSON field ${JSON.stringify(key)}`)
      }
      this.skipWhitespace()
      if (this.text[this.index] !== ':') {
        this.fail('expected :')
      }
      this.index += 1
      this.skipWhitespace()
      result[key] = this.parseValue()
      this.skipWhitespace()
      const ch = this.text[this.index]
      if (ch === ',') {
        this.index += 1
        continue
      }
      if (ch === '}') {
        this.index += 1
        return result
      }
      this.fail('expected , or }')
    }
  }

  private parseArray(): JsonValue[] {
    this.index += 1
    const result: JsonValue[] = []
    this.skipWhitespace()
    if (this.text[this.index] === ']') {
      this.index += 1
      return result
    }
    for (;;) {
      this.skipWhitespace()
      result.push(this.parseValue())
      this.skipWhitespace()
      const ch = this.text[this.index]
      if (ch === ',') {
        this.index += 1
        continue
      }
      if (ch === ']') {
        this.index += 1
        return result
      }
      this.fail('expected , or ]')
    }
  }

  private parseString(): string {
    const start = this.index
    this.index += 1
    for (;;) {
      if (this.index >= this.text.length) {
        this.fail('unterminated string')
      }
      const ch = this.text[this.index] as string
      if (ch === '"') {
        this.index += 1
        return JSON.parse(this.text.slice(start, this.index)) as string
      }
      if (ch === '\\') {
        this.index += 2
        continue
      }
      this.index += 1
    }
  }

  private parseNumber(): JsonNumber {
    // Match the JSON number grammar exactly. Number(...) is deliberately not
    // used as the validator: JavaScript accepts forms such as `1.`, while
    // encoding/json rejects them before protocol validation begins.
    const match = /^-?(?:0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?/.exec(
      this.text.slice(this.index),
    )
    if (match === null) {
      this.fail('invalid number')
    }
    this.index += match[0].length
    return new JsonNumber(match[0])
  }
}

/** Decodes exactly one JSON value, keeping number literals verbatim. */
export function parseJsonPreservingNumbers(text: string, rejectDuplicateKeys = false): JsonValue {
  return new JsonParser(text, rejectDuplicateKeys).parseSingleValue()
}

/**
 * Decodes exactly one JSON value with ordinary JavaScript numbers.
 *
 * The result is always plain JSON (no `JsonNumber`/`RawJson`), so it is in fact
 * a `ReadonlyJsonValue`. It is typed `unknown` on purpose: a relay is untrusted,
 * and `unknown` forces every caller to narrow each field through the strict
 * guards rather than trust the shape a relay claimed.
 */
export function parseStrictJson(text: string, rejectDuplicateKeys = false): unknown {
  return materializeNumbers(parseJsonPreservingNumbers(text, rejectDuplicateKeys))
}

function materializeNumbers(value: JsonValue): unknown {
  if (value instanceof JsonNumber) {
    return Number(value.literal)
  }
  if (value instanceof RawJson) {
    return materializeNumbers(parseJsonPreservingNumbers(value.text))
  }
  if (Array.isArray(value)) {
    return value.map((entry) => materializeNumbers(entry))
  }
  if (value !== null && typeof value === 'object') {
    const source = value as JsonObject
    const result: Record<string, unknown> = {}
    for (const key of Object.keys(source)) {
      const entry = source[key]
      if (entry !== undefined) {
        result[key] = materializeNumbers(entry)
      }
    }
    return result
  }
  return value
}
