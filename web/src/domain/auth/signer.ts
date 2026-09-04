import { isHex64, WireError } from '../wire/types'
import type { NostrEvent } from '../wire/nostr-event'

/**
 * The signing identity.
 *
 * The signer lives in the window and nowhere else. NIP-07 is a window API, and a
 * NIP-46 bunker connection carries a secret that must never reach a context that
 * persists anything -- so the Worker is told the caller's public key and never
 * anything that could produce a signature.
 *
 * Reading needs an identity for exactly one reason: the private notification
 * stream is addressed by recipient. Everything else in the foundation is public
 * signed state, so an unauthenticated session is a first-class mode rather than
 * a degraded one.
 */

export type SignerKind = 'nip07' | 'nip46'

export interface UnsignedEvent {
  readonly kind: number
  readonly created_at: number
  readonly tags: readonly (readonly string[])[]
  readonly content: string
}

export interface Signer {
  readonly kind: SignerKind
  readonly pubkey: string
  /** A human-readable account label, when the provider offers one. */
  readonly label: string
  sign(event: UnsignedEvent): Promise<NostrEvent>
  /**
   * NIP-44 encryption toward a peer, performed *by the signer*.
   *
   * The caller's secret never enters this application, so the seal in a NIP-59
   * envelope -- which is encrypted with the caller's own key -- has to be
   * produced by whoever holds it. Only the outer gift wrap uses a key this app
   * generates, because that key is ephemeral and deliberately disposable.
   */
  nip44Encrypt(peerPubkey: string, plaintext: string): Promise<string>
  nip44Decrypt(peerPubkey: string, ciphertext: string): Promise<string>
  disconnect(): Promise<void>
}

/** The NIP-07 provider surface, as a page extension exposes it. */
export interface Nip07Provider {
  getPublicKey(): Promise<string>
  signEvent(event: UnsignedEvent & { pubkey?: string }): Promise<NostrEvent>
  nip44?: {
    encrypt(pubkey: string, plaintext: string): Promise<string>
    decrypt(pubkey: string, ciphertext: string): Promise<string>
  }
}

export interface Nip07Window {
  nostr?: Nip07Provider
}

export type SignerFailure =
  | 'no-provider'
  | 'refused'
  | 'invalid-pubkey'
  | 'invalid-bunker-uri'
  | 'connect-failed'
  | 'no-encryption'

export class SignerError extends Error {
  readonly failure: SignerFailure

  constructor(failure: SignerFailure, message: string) {
    super(message)
    this.name = 'SignerError'
    this.failure = failure
  }
}

/**
 * Connects the NIP-07 browser extension.
 *
 * A refusal is an ordinary outcome, not an exception to be swallowed: the user
 * declining to reveal their key is a decision the UI has to be able to show, and
 * retrying automatically would be badgering somebody who already said no.
 */
export async function connectNip07(scope: Nip07Window): Promise<Signer> {
  const provider = scope.nostr
  if (provider === undefined) {
    throw new SignerError('no-provider', 'no NIP-07 signer is available in this browser')
  }
  let pubkey: string
  try {
    pubkey = await provider.getPublicKey()
  } catch (error) {
    throw new SignerError('refused', `the signer refused to identify itself: ${(error as Error).message}`)
  }
  if (typeof pubkey !== 'string' || !isHex64(pubkey)) {
    throw new SignerError('invalid-pubkey', 'the signer returned something that is not a public key')
  }
  return {
    kind: 'nip07',
    pubkey,
    label: 'browser extension',
    async sign(event) {
      return provider.signEvent({ ...event, pubkey })
    },
    async nip44Encrypt(peerPubkey, plaintext) {
      if (provider.nip44 === undefined) {
        // Without NIP-44 the extension cannot seal a NIP-59 envelope, and this
        // app must not fall back to a weaker scheme on the user's behalf.
        throw new SignerError('no-encryption', 'this signer does not support NIP-44 encryption')
      }
      return provider.nip44.encrypt(peerPubkey, plaintext)
    },
    async nip44Decrypt(peerPubkey, ciphertext) {
      if (provider.nip44 === undefined) {
        throw new SignerError('no-encryption', 'this signer does not support NIP-44 encryption')
      }
      return provider.nip44.decrypt(peerPubkey, ciphertext)
    },
    async disconnect() {
      // A NIP-07 extension holds the session, not this app. There is nothing
      // to tear down beyond forgetting the public key.
    },
  }
}

export interface BunkerConnection {
  readonly pubkey: string
  sign(event: UnsignedEvent): Promise<NostrEvent>
  nip44Encrypt(peerPubkey: string, plaintext: string): Promise<string>
  nip44Decrypt(peerPubkey: string, ciphertext: string): Promise<string>
  close(): Promise<void>
}

/** Opens a NIP-46 remote signer. Injected so the option is testable offline. */
export type BunkerConnector = (uri: ParsedBunkerUri) => Promise<BunkerConnection>

export interface ParsedBunkerUri {
  readonly remotePubkey: string
  readonly relays: readonly string[]
  readonly secret: string | null
}

/**
 * Parses a `bunker://` URI.
 *
 * The relay list is required and is *not* defaulted to the fleet's: a remote
 * signer is reachable only where its operator says it is, and quietly
 * substituting relays would make the connection fail in a way that looks like
 * the signer refused.
 */
export function parseBunkerUri(uri: string): ParsedBunkerUri {
  const trimmed = uri.trim()
  if (!trimmed.startsWith('bunker://')) {
    throw new SignerError('invalid-bunker-uri', 'a NIP-46 URI must start with bunker://')
  }
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    throw new SignerError('invalid-bunker-uri', 'the NIP-46 URI is not a URI')
  }
  const remotePubkey = parsed.hostname || parsed.pathname.replace(/^\/+/, '')
  if (!isHex64(remotePubkey)) {
    throw new SignerError('invalid-bunker-uri', 'the NIP-46 URI does not name a signer public key')
  }
  const relays = parsed.searchParams.getAll('relay').map((relay) => relay.trim()).filter((relay) => relay.length !== 0)
  if (relays.length === 0) {
    throw new SignerError('invalid-bunker-uri', 'the NIP-46 URI names no relay to reach the signer on')
  }
  const secret = parsed.searchParams.get('secret')
  return { remotePubkey, relays, secret: secret === null || secret.length === 0 ? null : secret }
}

export async function connectNip46(uri: string, connect: BunkerConnector): Promise<Signer> {
  const parsed = parseBunkerUri(uri)
  let connection: BunkerConnection
  try {
    connection = await connect(parsed)
  } catch (error) {
    throw new SignerError('connect-failed', `the remote signer did not answer: ${(error as Error).message}`)
  }
  if (!isHex64(connection.pubkey)) {
    throw new SignerError('invalid-pubkey', 'the remote signer returned something that is not a public key')
  }
  return {
    kind: 'nip46',
    pubkey: connection.pubkey,
    label: `remote signer ${parsed.remotePubkey.slice(0, 8)}`,
    sign: (event) => connection.sign(event),
    nip44Encrypt: (peerPubkey, plaintext) => connection.nip44Encrypt(peerPubkey, plaintext),
    nip44Decrypt: (peerPubkey, ciphertext) => connection.nip44Decrypt(peerPubkey, ciphertext),
    disconnect: () => connection.close(),
  }
}

/** A short, unambiguous rendering of a public key for the account bar. */
export function shortPubkey(pubkey: string): string {
  if (!isHex64(pubkey)) {
    throw new WireError('pubkey', 'expected a lowercase 64-character public key')
  }
  return `${pubkey.slice(0, 8)}…${pubkey.slice(-4)}`
}
