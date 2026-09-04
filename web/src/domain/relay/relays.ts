import { WireError } from '../wire/types'

/**
 * The relay set.
 *
 * The fleet default is policy, not preference: these are the relays the
 * operator has committed to, and a client that quietly added others would be
 * reading a different repository than the rest of the fleet. It is
 * user-configurable because a relay-only peer that cannot change relays is a
 * peer with a single point of failure, and deduplicated because the same relay
 * reached twice is one relay's worth of evidence, not two.
 */
export const CANONICAL_FLEET_RELAYS: readonly string[] = [
  'wss://relay.sharegap.net',
  'wss://nos.lol',
]

export interface RelayPolicy {
  /** Permit an insecure `ws://` relay. Only ever for a local development relay. */
  readonly allowInsecure?: boolean
}

/**
 * Normalizes one relay URL to its comparison form.
 *
 * Trailing-slash and case differences are the ordinary way the same relay ends
 * up counted twice, and two coverage rows for one relay would let a single
 * source look like corroboration.
 */
export function normalizeRelayUrl(input: string, policy: RelayPolicy = {}): string {
  const trimmed = input.trim()
  if (trimmed.length === 0) {
    throw new WireError('relay', 'relay URL is required')
  }
  let url: URL
  try {
    url = new URL(trimmed)
  } catch {
    throw new WireError('relay', `${JSON.stringify(trimmed)} is not a URL`)
  }
  if (url.protocol !== 'wss:' && url.protocol !== 'ws:') {
    // An HTTP origin is not a relay. Refusing it here is what keeps "no
    // backend" a property of the code rather than a deployment convention.
    throw new WireError('relay', `relay ${JSON.stringify(trimmed)} must use wss:// or ws://`)
  }
  if (url.protocol === 'ws:' && policy.allowInsecure !== true) {
    throw new WireError('relay', `relay ${JSON.stringify(trimmed)} must use wss://`)
  }
  url.hash = ''
  url.hostname = url.hostname.toLowerCase()
  if (url.pathname === '/') {
    url.pathname = ''
  }
  return url.toString().replace(/\/$/, '')
}

/** The ordered, deduplicated relay set a session will actually connect to. */
export function resolveRelaySet(
  configured: readonly string[] | undefined,
  policy: RelayPolicy = {},
): string[] {
  const source = configured === undefined || configured.length === 0 ? CANONICAL_FLEET_RELAYS : configured
  const seen = new Set<string>()
  const resolved: string[] = []
  for (const candidate of source) {
    const normalized = normalizeRelayUrl(candidate, policy)
    if (seen.has(normalized)) {
      continue
    }
    seen.add(normalized)
    resolved.push(normalized)
  }
  if (resolved.length === 0) {
    throw new WireError('relay', 'at least one relay is required')
  }
  return resolved
}
