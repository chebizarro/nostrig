import { compareGoStrings, encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import { utf8Length } from '../protocol/coordinates'
import type { JsonObject, JsonValue } from '../wire/types'

/**
 * The handful of Go behaviours this evaluator is required to reproduce exactly.
 *
 * None of these are stylistic. `encoding/json` decides field order and which
 * fields are absent, and every digest in the template corpus is a SHA-256 taken
 * over exactly those bytes -- so a struct encoded with the wrong emptiness rule
 * does not produce a "slightly different" answer, it produces a different
 * identity for the same facts. `sort.Strings` compares UTF-8 bytes, not UTF-16
 * code units, and `%q` is not `JSON.stringify`. Each of those lives here once,
 * so the evaluator reads like the Go it mirrors and a divergence has exactly one
 * place to be fixed.
 */

/** A field Go always encodes, including its zero value. */
export const ALWAYS = 'always'
/** `json:",omitempty"` on a value: the zero value is absent. */
export const OMIT_EMPTY = 'omitempty'
/**
 * `json:",omitempty"` on a pointer or a `*[]T`: absent only when nil.
 *
 * This is the distinction the whole override contract rests on. A caller who
 * stated priority 0, or stated an empty label set, said something; a caller who
 * said nothing is nil. Collapsing the two into one emptiness test would silently
 * turn "clear the template's default" into "take the template's default".
 */
export const OMIT_NIL = 'omitnil'

export type GoFieldMode = typeof ALWAYS | typeof OMIT_EMPTY | typeof OMIT_NIL
export type GoField = readonly [string, JsonValue | undefined, GoFieldMode]

function isGoZero(value: JsonValue | undefined): boolean {
  if (value === undefined || value === null || value === '' || value === false || value === 0) {
    return true
  }
  return Array.isArray(value) && value.length === 0
}

/**
 * Encodes one Go struct: declared field order, `omitempty` applied, and a nil
 * slice or nil pointer in a non-omitted field written as `null` exactly as
 * `encoding/json` writes it.
 */
export function goStruct(fields: readonly GoField[]): JsonObject {
  const encoded: JsonObject = {}
  for (const [key, value, mode] of fields) {
    if (mode === OMIT_NIL && value === undefined) {
      continue
    }
    if (mode === OMIT_EMPTY && isGoZero(value)) {
      continue
    }
    encoded[key] = value === undefined ? null : value
  }
  return encoded
}

/** `sort.Strings`: ascending by UTF-8 bytes. */
export function sortGoStrings(values: readonly string[]): string[] {
  return [...values].sort(compareGoStrings)
}

/** SHA-256 over the Go encoding of a value, hex, lowercase. */
export function digestGoJson(value: JsonValue | undefined): string {
  return sha256HexOfString(encodeGoJson(value))
}

const SIMPLE_ESCAPES: Readonly<Record<string, string>> = {
  '\u0007': '\\a',
  '\b': '\\b',
  '\f': '\\f',
  '\n': '\\n',
  '\r': '\\r',
  '\t': '\\t',
  '\v': '\\v',
  '"': '\\"',
  '\\': '\\\\',
}

/**
 * `strconv.Quote`, for the values that appear inside refusal messages.
 *
 * A refusal's reason code is the contract, but the message is frozen in the
 * corpus too, and `%q` is not JSON quoting: it keeps printable non-ASCII
 * unescaped and spells control characters `\x1f` rather than ``.
 */
export function goQuote(value: string): string {
  let out = '"'
  for (const character of value) {
    const simple = SIMPLE_ESCAPES[character]
    if (simple !== undefined) {
      out += simple
      continue
    }
    const code = character.codePointAt(0) as number
    if (code < 0x20 || code === 0x7f) {
      out += `\\x${code.toString(16).padStart(2, '0')}`
      continue
    }
    out += character
  }
  return `${out}"`
}

/** `len(value)` on a Go string: its length in UTF-8 bytes. */
export function goByteLength(value: string): number {
  return utf8Length(value)
}

/**
 * `strings.TrimSpace`, over the Unicode space set Go trims.
 *
 * The class is written as escapes rather than as literal spaces so a reviewer
 * can see which code points it names; a literal U+00A0 in a character class is
 * indistinguishable from a plain space on screen.
 */
const GO_SPACE = new RegExp(
  '^[\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000]+' +
    '|[\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000]+$',
  'g',
)

export function goTrimSpace(value: string): string {
  return value.replace(GO_SPACE, '')
}

/**
 * `parseCanonicalInt64`: exactly one spelling of an integer.
 *
 * It returns a bigint rather than a number because the contract's range is
 * int64 and a comparison performed in double precision would call two different
 * bounds equal.
 */
export function parseCanonicalInt64(value: string): bigint | undefined {
  if (value === '' || value.length > 20 || !/^-?\d+$/.test(value)) {
    return undefined
  }
  let parsed: bigint
  try {
    parsed = BigInt(value)
  } catch {
    return undefined
  }
  if (parsed < -(2n ** 63n) || parsed > 2n ** 63n - 1n) {
    return undefined
  }
  return parsed.toString() === value ? parsed : undefined
}

/**
 * `reflect.DeepEqual` over decoded contract values.
 *
 * Canonicality is proven by rebuilding and comparing, and the comparison has to
 * keep the distinction Go keeps: a nil slice and an empty one are different
 * values, so a payload that spells an empty collection is not already canonical.
 */
export function goDeepEqual(left: unknown, right: unknown): boolean {
  if (left === right) {
    return true
  }
  if (Array.isArray(left) || Array.isArray(right)) {
    if (!Array.isArray(left) || !Array.isArray(right) || left.length !== right.length) {
      return false
    }
    return left.every((entry, index) => goDeepEqual(entry, right[index]))
  }
  if (typeof left !== 'object' || typeof right !== 'object' || left === null || right === null) {
    return false
  }
  const leftRecord = left as Record<string, unknown>
  const rightRecord = right as Record<string, unknown>
  const keys = new Set([...Object.keys(leftRecord), ...Object.keys(rightRecord)])
  for (const key of keys) {
    if (!goDeepEqual(leftRecord[key], rightRecord[key])) {
      return false
    }
  }
  return true
}
