import { describe, expect, it } from 'vitest'
import { CANONICAL_FLEET_RELAYS, normalizeRelayUrl, resolveRelaySet } from './relays'
import { WireError } from '../wire/types'

describe('the relay set', () => {
  it('defaults to the canonical fleet', () => {
    expect(resolveRelaySet(undefined)).toEqual([...CANONICAL_FLEET_RELAYS])
    expect(resolveRelaySet([])).toEqual([...CANONICAL_FLEET_RELAYS])
  })

  it('never includes or accepts a relay that fails the fleet', () => {
    expect(CANONICAL_FLEET_RELAYS).toEqual(['wss://relay.sharegap.net'])
    for (const relay of ['wss://nos.lol', 'wss://relay.damus.io/', 'wss://Relay.Nostr.Band']) {
      expect(() => normalizeRelayUrl(relay)).toThrow(/is refused/)
      expect(() => resolveRelaySet(['wss://relay.sharegap.net', relay])).toThrow(WireError)
    }
    expect(normalizeRelayUrl('wss://notdamus.io')).toBe('wss://notdamus.io')
    // Other public relays are used.
    expect(normalizeRelayUrl('wss://relay.primal.net')).toBe('wss://relay.primal.net')
  })

  it('deduplicates relays that differ only in spelling', () => {
    // Two coverage rows for one relay would let a single source look like
    // corroboration from two.
    const resolved = resolveRelaySet([
      'wss://Relay.Example.com/',
      'wss://relay.example.com',
      ' wss://relay.example.com/#fragment ',
    ])
    expect(resolved).toEqual(['wss://relay.example.com'])
  })

  it('preserves the configured order', () => {
    expect(resolveRelaySet(['wss://b.example', 'wss://a.example'])).toEqual([
      'wss://b.example',
      'wss://a.example',
    ])
  })

  it('refuses an HTTP origin, because an HTTP origin is not a relay', () => {
    expect(() => normalizeRelayUrl('https://api.example.com')).toThrow(WireError)
    expect(() => normalizeRelayUrl('http://api.example.com')).toThrow(WireError)
  })

  it('refuses plaintext ws:// unless a caller explicitly allows it', () => {
    expect(() => normalizeRelayUrl('ws://relay.example.com')).toThrow(/must use wss/)
    expect(normalizeRelayUrl('ws://localhost:7777', { environment: 'development-test' })).toBe(
      'ws://localhost:7777',
    )
  })

  it('refuses nonsense rather than silently dropping it', () => {
    expect(() => normalizeRelayUrl('   ')).toThrow(WireError)
    expect(() => normalizeRelayUrl('relay.example.com')).toThrow(WireError)
  })
})
