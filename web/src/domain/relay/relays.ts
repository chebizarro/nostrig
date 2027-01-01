import { WireError } from '../wire/types'

/** The ordered relay defaults used by every new client configuration. */
export const CANONICAL_FLEET_RELAYS: readonly string[] = ['wss://relay.sharegap.net']

/**
 * Operators of open public relays. The fleet talks to its own relays; a relay
 * on one of these domains, or a subdomain of one, is never contacted.
 */
const PUBLIC_RELAY_DOMAINS: readonly string[] = [
  'damus.io',
  'nos.lol',
  'primal.net',
  'nostr.wine',
  'nostr.band',
  'snort.social',
  'nostr.mom',
  'offchain.pub',
  'nostr.bg',
  'purplepag.es',
  'nostr.land',
  'current.fyi',
  'wellorder.net',
  'mostr.pub',
  'nostr.oxtr.dev',
  'bitcoiner.social',
  'nostr.info',
  'nostrplebs.com',
]

function isPublicRelayHost(hostname: string): boolean {
  const host = hostname.toLowerCase().replace(/\.$/, '')
  return PUBLIC_RELAY_DOMAINS.some((domain) => host === domain || host.endsWith(`.${domain}`))
}

export type RelayEnvironment = 'production' | 'development-test'

export interface RelayPolicy {
  readonly environment?: RelayEnvironment
}

function isLoopback(hostname: string): boolean {
  const host = hostname.toLowerCase().replace(/^\[|\]$/g, '')
  if (host === 'localhost' || host === '::1') return true
  const match = /^(\d+)\.(\d+)\.(\d+)\.(\d+)$/.exec(host)
  return match !== null && Number(match[1]) === 127 && match.slice(1).every((part) => Number(part) <= 255)
}

/** Normalize a relay URL without weakening the production transport policy. */
export function normalizeRelayUrl(input: string, policy: RelayPolicy = {}): string {
  const trimmed = input.trim()
  if (trimmed.length === 0) throw new WireError('relay', 'relay URL is required')
  let url: URL
  try {
    url = new URL(trimmed)
  } catch {
    throw new WireError('relay', `${JSON.stringify(trimmed)} is not a URL`)
  }
  if (url.username !== '' || url.password !== '') {
    throw new WireError('relay', 'relay URLs must not contain credentials')
  }
  if (url.protocol !== 'wss:' && url.protocol !== 'ws:') {
    throw new WireError('relay', `relay ${JSON.stringify(trimmed)} must use wss://`)
  }
  if (
    url.protocol === 'ws:' &&
    (policy.environment !== 'development-test' || !isLoopback(url.hostname))
  ) {
    throw new WireError('relay', `relay ${JSON.stringify(trimmed)} must use wss://; ws:// is test/dev loopback only`)
  }
  if (isPublicRelayHost(url.hostname)) {
    throw new WireError('relay', `relay ${JSON.stringify(trimmed)} is a public relay; the fleet uses its own relays only`)
  }
  url.hash = ''
  url.hostname = url.hostname.toLowerCase()
  if (url.pathname === '/') url.pathname = ''
  return url.toString().replace(/\/$/, '')
}

/** Preserve operator order while deduplicating normalized relay identities. */
export function resolveRelaySet(
  configured: readonly string[] | undefined,
  policy: RelayPolicy = {},
): string[] {
  const source = configured === undefined || configured.length === 0 ? CANONICAL_FLEET_RELAYS : configured
  const seen = new Set<string>()
  const resolved: string[] = []
  for (const candidate of source) {
    const normalized = normalizeRelayUrl(candidate, policy)
    if (!seen.has(normalized)) {
      seen.add(normalized)
      resolved.push(normalized)
    }
  }
  if (resolved.length === 0) throw new WireError('relay', 'at least one relay is required')
  return resolved
}
