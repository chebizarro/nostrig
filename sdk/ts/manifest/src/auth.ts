/**
 * NIP-98 authorization for the Manifest API.
 *
 * The header commits to the exact method, URL, and body of one request. Every
 * element below is there because omitting it turns a signature over one request
 * into a signature over any request: an unbound method lets a signed GET
 * authorize a POST, an unbound URL lets a signature for one endpoint authorize
 * another, and an unbound body lets a signed request carry different bytes.
 */

import { createHash } from 'node:crypto'
import { type Installation, validateInstallation } from './scope.js'

/** The only scheme this API accepts. */
export const AUTHORIZATION_SCHEME = 'Nostr'
/** The NIP-98 authorization event kind. */
export const KIND_HTTP_AUTH = 27235
/**
 * Pins the exact grant a request claims. For an installation credential this is
 * the installation grant's event ID, and pinning it is what makes revoking that
 * grant revoke this credential: the coordinator requires the resolved chain to
 * contain exactly it.
 */
export const GRANT_TAG_NAME = 'grant'
/**
 * The service's freshness ceiling. This SDK signs at the moment of sending, so
 * this is documentation rather than a knob: a client that pre-signed headers
 * would be minting replayable credentials.
 */
export const MAX_AUTH_EVENT_AGE_SECONDS = 60

/** The NIP-98 authorization event before a signature. */
export interface UnsignedEvent {
  readonly kind: number
  readonly created_at: number
  readonly tags: readonly (readonly string[])[]
  readonly content: string
}

/** A complete Nostr event, as the signer returns it. */
export interface SignedEvent {
  readonly id: string
  readonly pubkey: string
  readonly kind: number
  readonly created_at: number
  readonly tags: readonly (readonly string[])[]
  readonly content: string
  readonly sig: string
}

/**
 * Produces a signed Nostr event from an unsigned one.
 *
 * It is a function type on purpose. This SDK must not choose a keystore for its
 * users: a signature may come from a local secret key, a NIP-46 bunker, a
 * hardware device, or an operator's own broker, and every one of those is a
 * different dependency with different failure modes. Plugging one in is the
 * caller's decision, and this package never sees key material either way.
 *
 * It is also why this package has no runtime dependencies at all: choosing a
 * Nostr library would be choosing a signer on the caller's behalf.
 */
export type Signer = (event: UnsignedEvent) => Promise<SignedEvent>

/**
 * What a client presents: a signer, and the installation grant the resulting
 * requests claim.
 */
export interface Credential {
  readonly signer: Signer
  /**
   * The installation grant this credential acts under. It travels in the
   * `grant` tag, so the coordinator resolves exactly this grant -- and revoking
   * it revokes this credential on the next request, with nothing cached in
   * between.
   */
  readonly installationGrantEventId: string
  /**
   * The scope the caller believes it holds, used for client-side fast-fail
   * only. It is never sent and never trusted.
   */
  readonly installation: Installation
}

/** Refuses a credential that cannot produce a usable request. */
export function validateCredential(credential: Credential): void {
  if (typeof credential.signer !== 'function') {
    throw new Error('a credential requires a signer; this SDK holds no key material and signs nothing itself')
  }
  if (!isLowerHex64(credential.installationGrantEventId)) {
    throw new Error('installationGrantEventId must be a lowercase 32-byte hex event ID')
  }
  validateInstallation(credential.installation)
}

/**
 * Builds the `Authorization: Nostr <base64 event>` header for one exact request.
 *
 * The URL is taken from the caller's endpoint rather than reconstructed from
 * anything a proxy could influence, and it must be the same absolute URL the
 * request is actually sent to -- the service rebuilds it from its own configured
 * base and compares.
 */
export async function authorizationHeader(
  credential: Credential,
  method: string,
  endpoint: string,
  body: string,
  nowSeconds: number,
): Promise<string> {
  validateCredential(credential)
  let target: URL
  try {
    target = new URL(endpoint.trim())
  } catch {
    throw new Error('endpoint must be an absolute URL')
  }
  if (target.host === '') {
    throw new Error('endpoint must be an absolute URL')
  }
  const tags: string[][] = [
    ['u', target.toString()],
    ['method', method.trim().toUpperCase()],
    [GRANT_TAG_NAME, credential.installationGrantEventId.trim().toLowerCase()],
  ]
  if (body.length !== 0) {
    tags.push(['payload', createHash('sha256').update(body, 'utf8').digest('hex')])
  }
  const unsigned: UnsignedEvent = {
    kind: KIND_HTTP_AUTH,
    created_at: nowSeconds,
    tags,
    content: '',
  }
  const signed = await credential.signer(unsigned)
  validateSignedShape(signed, unsigned)
  const encoded = Buffer.from(JSON.stringify(signed), 'utf8').toString('base64')
  return `${AUTHORIZATION_SCHEME} ${encoded}`
}

/**
 * Refuses a signer that returned something other than the event it was asked to
 * sign.
 *
 * A signer is a caller-supplied function, so it is the one part of this flow
 * this package cannot verify by construction. Checking that the returned event
 * still commits to the same request is cheap, and skipping it would let a buggy
 * signer produce a header that authorizes a request nobody made.
 */
export function validateSignedShape(signed: SignedEvent, unsigned: UnsignedEvent): void {
  if (signed.kind !== unsigned.kind) {
    throw new Error(`the signer returned kind ${signed.kind}, not the requested ${unsigned.kind}`)
  }
  if (signed.created_at !== unsigned.created_at) {
    throw new Error('the signer changed created_at, so the signature covers a different instant')
  }
  if (signed.tags.length !== unsigned.tags.length) {
    throw new Error('the signer changed the tag set, so the signature covers a different request')
  }
  for (let index = 0; index < unsigned.tags.length; index += 1) {
    const want = unsigned.tags[index] as readonly string[]
    const got = signed.tags[index]
    if (got === undefined || got.length !== want.length) {
      throw new Error(`the signer changed tag ${index}, so the signature covers a different request`)
    }
    for (let position = 0; position < want.length; position += 1) {
      if (got[position] !== want[position]) {
        throw new Error(`the signer changed tag "${want[0]}", so the signature covers a different request`)
      }
    }
  }
  if (!isLowerHex64(signed.id) || !isLowerHex64(signed.pubkey)) {
    throw new Error('the signer returned a malformed event id or public key')
  }
  if (signed.sig.length !== 128 || !isHex(signed.sig)) {
    throw new Error('the signer returned a malformed signature')
  }
}

function isLowerHex64(value: string): boolean {
  return typeof value === 'string' && value.length === 64 && value === value.toLowerCase() && isHex(value)
}

function isHex(value: string): boolean {
  return value.length > 0 && /^[0-9a-f]+$/.test(value)
}
