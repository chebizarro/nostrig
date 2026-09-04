import { sha256Hex } from '../wire/digest'
import { WireError } from '../wire/types'
import type { NostrEvent } from '../wire/nostr-event'

/**
 * NIP-01 event serialization.
 *
 * This is deliberately *not* the Go-struct encoder in `wire/canonical-json.ts`.
 * That one reproduces `encoding/json`, which HTML-escapes by default; the NIP-01
 * id preimage does not. Using the wrong one here would compute a different
 * event id for any content containing `<`, `>`, or `&` -- the client would
 * reject real signed events as forged, and would address its own publications
 * at ids no relay agrees with.
 *
 * The escape set is exactly the reference implementation's: `"`, `\`, newline,
 * carriage return, and tab. A raw control character in `content` is refused
 * rather than serialized, because implementations disagree about it (Go emits it
 * raw, `JSON.stringify` escapes it) and an event whose id depends on which
 * library you used is not addressable at all.
 */

const ESCAPES: ReadonlyMap<string, string> = new Map([
  ['"', '\\"'],
  ['\\', '\\\\'],
  ['\n', '\\n'],
  ['\r', '\\r'],
  ['\t', '\\t'],
])

export function hasAmbiguousControlCharacter(value: string): boolean {
  for (let i = 0; i < value.length; i += 1) {
    const code = value.charCodeAt(i)
    if (code < 0x20 && code !== 0x09 && code !== 0x0a && code !== 0x0d) {
      return true
    }
  }
  return false
}

function serializeString(value: string, field: string): string {
  if (hasAmbiguousControlCharacter(value)) {
    throw new WireError(
      field,
      'contains a raw control character, whose NIP-01 id preimage implementations disagree about',
    )
  }
  let out = '"'
  for (const char of value) {
    out += ESCAPES.get(char) ?? char
  }
  return `${out}"`
}

/** The NIP-01 id preimage: `[0,pubkey,created_at,kind,tags,content]`. */
export function serializeEventForId(event: NostrEvent): string {
  const tags = event.tags
    .map((tag) => `[${tag.map((entry, index) => serializeString(entry, `tags[${index}]`)).join(',')}]`)
    .join(',')
  return `[0,"${event.pubkey}",${event.created_at},${event.kind},[${tags}],${serializeString(
    event.content,
    'content',
  )}]`
}

export function computeEventId(event: NostrEvent): string {
  return sha256Hex(new TextEncoder().encode(serializeEventForId(event)))
}
