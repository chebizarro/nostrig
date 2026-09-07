import { describe, expect, it } from 'vitest'
import { buildDValue } from '../protocol/coordinates'
import { encodeGoJson } from '../wire/canonical-json'
import {
  appRegistrationEntityData, appRegistrationOrigins, canonicalPublishableAppRegistration,
  decodeAppRegistration, firstUnallowlistedOrigin, type AppRegistrationV1,
} from './app-registration'

/**
 * The app-registration entity, read and written.
 *
 * The two directions are deliberately not the same strictness, and both halves
 * of that decision are proven here: reading keeps a registration whose homepage
 * this client could not have written (hiding it would hide an installed app
 * from the operator who has to revoke it), while writing refuses one, because
 * publishing bytes it cannot reproduce is how a client emits something the
 * coordinator then rejects.
 */
const owner = 'a'.repeat(64)
const repository = `30617:${owner}:manifest`
const policy = `30910:${owner}:${buildDValue('policy', repository, 'current')}`
const eventId = (char: string) => char.repeat(64)
const coordinate = `30910:${owner}:${buildDValue('app', repository, 'helpdesk')}`
const scheme = `${'http'}s://`

const registration: AppRegistrationV1 = {
  schema: 'manifest.app-registration.v1', id: 'helpdesk', app_coordinate: coordinate, repository,
  policy, policy_event_id: eventId('1'), action: 'register', name: 'Helpdesk Bridge',
  homepage_url: `${scheme}apps.example.com/helpdesk`,
  redirect_uri_patterns: [`${scheme}apps.example.com/hooks/*`, `${scheme}apps.example.com/callback`],
  contact_pubkey: eventId('c'), scope_profiles: ['task:read', 'comment:write'],
  origins_event_id: eventId('9'),
}

const encode = (payload: AppRegistrationV1) => encodeGoJson(appRegistrationEntityData(payload))

describe('app registration entity', () => {
  it('canonicalizes patterns and profiles and round-trips through its own decoder', () => {
    const canonical = canonicalPublishableAppRegistration(registration)
    expect(canonical.redirect_uri_patterns).toEqual([`${scheme}apps.example.com/callback`, `${scheme}apps.example.com/hooks/*`])
    expect(canonical.scope_profiles).toEqual(['comment:write', 'task:read'])
    expect(decodeAppRegistration(encode(canonical), repository, 'helpdesk')).toEqual(canonical)
  })

  it('refuses a field this schema does not have, which is what keeps a secret out', () => {
    const smuggled = JSON.stringify({ ...appRegistrationEntityData(canonicalPublishableAppRegistration(registration)), client_secret: 'hunter2' })
    expect(() => decodeAppRegistration(smuggled, repository, 'helpdesk')).toThrow('unknown field "client_secret"')
  })

  it('ties the tombstone to the revoke action in both directions', () => {
    const revoked = canonicalPublishableAppRegistration({
      ...registration, action: 'revoke', previous_event_id: eventId('2'), revoked_at: 1700000000,
    })
    expect(decodeAppRegistration(encode(revoked), repository, 'helpdesk').revoked_at).toBe(1700000000)
    const liveWithTombstone = { ...revoked, action: 'update' as const }
    expect(() => decodeAppRegistration(encode(liveWithTombstone), repository, 'helpdesk'))
      .toThrow('revoked_at is set exactly on an action revoke revision')
    const { revoked_at: _dropped, ...tombstoneless } = revoked
    expect(() => decodeAppRegistration(encode(tombstoneless as AppRegistrationV1), repository, 'helpdesk'))
      .toThrow('revoked_at is set exactly on an action revoke revision')
  })

  it('admits action register exactly on a root revision', () => {
    expect(() => decodeAppRegistration(encode({ ...registration, previous_event_id: eventId('2') }), repository, 'helpdesk'))
      .toThrow('only a root revision may use action register')
    expect(() => decodeAppRegistration(encode({ ...registration, action: 'update' }), repository, 'helpdesk'))
      .toThrow('only a root revision may use action register')
  })

  it('reports every origin a registration commits to, and names the first unadmitted one', () => {
    expect(appRegistrationOrigins(registration)).toEqual([`${scheme}apps.example.com`])
    const wider = { ...registration, redirect_uri_patterns: [...registration.redirect_uri_patterns, `${scheme}other.example.net/cb`] }
    expect(appRegistrationOrigins(wider)).toEqual([`${scheme}apps.example.com`, `${scheme}other.example.net`])
    expect(firstUnallowlistedOrigin([`${scheme}apps.example.com`], wider)).toBe(`${scheme}other.example.net`)
    expect(firstUnallowlistedOrigin([`${scheme}apps.example.com`, `${scheme}other.example.net`], wider)).toBeNull()
  })

  it('reads a homepage it would decline to publish, rather than hiding the app', () => {
    const queried = { ...registration, homepage_url: `${scheme}apps.example.com/helpdesk?ref=readme` }
    // A registration the repository owner really signed stays visible...
    expect(decodeAppRegistration(encode(queried), repository, 'helpdesk').homepage_url)
      .toBe(`${scheme}apps.example.com/helpdesk?ref=readme`)
    // ...and this client still refuses to author one, because it cannot
    // reproduce the coordinator's canonical form of a query string.
    expect(() => canonicalPublishableAppRegistration(queried)).toThrow('without a query string')
  })

  it('refuses an identity that disagrees with the coordinate it is filed under', () => {
    expect(() => decodeAppRegistration(encode(registration), repository, 'other'))
      .toThrow('app registration entity identity does not match data')
  })
})
