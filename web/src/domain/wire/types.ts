/**
 * The wire vocabulary shared by every semantic core.
 *
 * The browser is a peer, not a client: nothing upstream normalises what a relay
 * hands it. So the types here keep "a value that arrived" and "a value this app
 * has validated" apart, and the decoders in `strict-json.ts` are the only way
 * to cross between them.
 */

/** A JSON number whose original literal text is preserved. */
export class JsonNumber {
  readonly literal: string

  constructor(literal: string) {
    this.literal = literal
  }

  valueOf(): number {
    return Number(this.literal)
  }

  toString(): string {
    return this.literal
  }
}

/**
 * JSON that is carried through verbatim.
 *
 * A signed operation's value is canonicalized once and then stored as bytes.
 * Re-decoding and re-encoding it would risk changing it -- number literals,
 * key order -- and those bytes are what a fingerprint and a conflict record
 * refer to. So the encoder splices them in unchanged.
 */
export class RawJson {
  readonly text: string

  constructor(text: string) {
    this.text = text
  }

  toString(): string {
    return this.text
  }
}

export type JsonPrimitive = string | number | boolean | null
export type JsonValue = JsonPrimitive | JsonNumber | RawJson | JsonValue[] | JsonObject
export interface JsonObject {
  [key: string]: JsonValue | undefined
}

/**
 * The deeply-readonly view of a JSON value: what a pure serializer accepts.
 *
 * `encodeGoJson` only ever reads its argument, so it has no reason to demand a
 * mutable `JsonValue` and every reason to accept a payload whose fields and
 * arrays are `readonly` -- which a `JsonValue[]` (mutable) cannot be assigned
 * from. Every `JsonValue` is assignable to this, so widening the encoder's
 * input to it removes the `as never` escape hatches at its call sites without
 * weakening `JsonValue` itself, which stays the type stored, parsed, and
 * mutated everywhere else.
 */
export type ReadonlyJsonValue =
  | JsonPrimitive
  | JsonNumber
  | RawJson
  | readonly ReadonlyJsonValue[]
  | { readonly [key: string]: ReadonlyJsonValue | undefined }

/** A lowercase 64-character hex string: an event ID, pubkey, or digest. */
export type HexId = string & { readonly __hex64: unique symbol }

export function isHex64(value: string): boolean {
  if (value.length !== 64) {
    return false
  }
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    const isDigit = code >= 0x30 && code <= 0x39
    const isLower = code >= 0x61 && code <= 0x66
    if (!isDigit && !isLower) {
      return false
    }
  }
  return true
}

/**
 * A decoding failure. It carries the field path rather than only a message so a
 * caller can report which part of a relay's answer it refused, instead of
 * discarding the whole event with an opaque complaint.
 */
export class WireError extends Error {
  readonly path: string

  constructor(path: string, message: string) {
    super(path.length === 0 ? message : `${path}: ${message}`)
    this.name = 'WireError'
    this.path = path
  }
}
