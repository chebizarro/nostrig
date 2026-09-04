import { sha256 } from '@noble/hashes/sha256'
import { bytesToHex } from '@noble/hashes/utils'

/**
 * Synchronous SHA-256.
 *
 * The fold that consumes these digests is a synchronous causal reduction --
 * exactly as it is in Go -- so the digest primitive has to be synchronous too.
 * WebCrypto is async, which would force every reducer to become a promise for
 * no gain in a Worker that already owns its own thread.
 */
export function sha256Hex(bytes: Uint8Array): string {
  return bytesToHex(sha256(bytes))
}

const encoder = new TextEncoder()

export function sha256HexOfString(text: string): string {
  return sha256Hex(encoder.encode(text))
}
