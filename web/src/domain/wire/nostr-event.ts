import { encodeGoJson } from './canonical-json'
import { sha256HexOfString } from './digest'
import { decodeHexId, requireArray, requireInteger, requireObject, requireString } from './strict-json'
import { WireError, type JsonValue } from './types'

export const ZERO_HEX_64 = '0'.repeat(64)
export const ZERO_HEX_128 = '0'.repeat(128)

/** A NIP-01 event exactly as a relay hands it over. */
export interface NostrEvent {
  readonly kind: number
  readonly id: string
  readonly pubkey: string
  readonly created_at: number
  readonly tags: readonly (readonly string[])[]
  readonly content: string
  readonly sig: string
}

export function decodeNostrEvent(value: unknown, path = 'event'): NostrEvent {
  const source = requireObject(value, path)
  const tags = requireArray(source['tags'], `${path}.tags`).map((tag, index) =>
    requireArray(tag, `${path}.tags[${index}]`).map((entry, position) =>
      requireString(entry, `${path}.tags[${index}][${position}]`),
    ),
  )
  const id = source['id'] === undefined ? ZERO_HEX_64 : decodeHexId(source['id'], `${path}.id`)
  const pubkey =
    source['pubkey'] === undefined ? ZERO_HEX_64 : decodeHexId(source['pubkey'], `${path}.pubkey`)
  const sig = source['sig'] === undefined ? ZERO_HEX_128 : requireString(source['sig'], `${path}.sig`)
  if (sig !== ZERO_HEX_128 && !/^[0-9a-f]{128}$/.test(sig)) {
    throw new WireError(`${path}.sig`, 'expected a lowercase 128-character hex signature')
  }
  return {
    kind: requireInteger(source['kind'], `${path}.kind`),
    id,
    pubkey,
    created_at: requireInteger(source['created_at'], `${path}.created_at`),
    tags,
    content: requireString(source['content'], `${path}.content`),
    sig,
  }
}

/**
 * Re-encodes an event exactly as the Go reference does.
 *
 * The field order and the omission of zero identity fields are not cosmetic:
 * the materializer fingerprints an event by hashing these bytes, and a
 * fingerprint is how a replayed event with reused identity is caught.
 */
export function encodeNostrEvent(event: NostrEvent): string {
  const encoded: Record<string, JsonValue | undefined> = {
    kind: event.kind,
    id: event.id === ZERO_HEX_64 ? undefined : event.id,
    pubkey: event.pubkey === ZERO_HEX_64 ? undefined : event.pubkey,
    created_at: event.created_at,
    tags: event.tags.map((tag) => [...tag]),
    content: event.content,
    sig: event.sig === ZERO_HEX_128 ? undefined : event.sig,
  }
  return encodeGoJson(encoded)
}

export function eventFingerprint(event: NostrEvent): string {
  return sha256HexOfString(encodeNostrEvent(event))
}

export function tagValues(event: NostrEvent, name: string): string[] {
  const values: string[] = []
  for (const tag of event.tags) {
    if (tag.length >= 2 && tag[0] === name) {
      values.push(tag[1] as string)
    }
  }
  return values
}

export function firstTagValue(event: NostrEvent, name: string): string | undefined {
  for (const tag of event.tags) {
    if (tag.length >= 2 && tag[0] === name) {
      return tag[1] as string
    }
  }
  return undefined
}
