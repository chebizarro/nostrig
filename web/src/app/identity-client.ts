/** Window-only identity facade. Preact never imports signer implementations. */
import { connectNip46, type BunkerConnection, type ParsedBunkerUri } from '../domain/auth/signer'
export { connectNip07, shortPubkey } from '../domain/auth/signer'
export type { Signer } from '../domain/auth/signer'

export interface Nip46Window {
  nostrBunker?: { connect(uri: ParsedBunkerUri): Promise<BunkerConnection> }
}

export function connectNip46FromWindow(scope: Nip46Window, uri: string) {
  if (scope.nostrBunker === undefined) throw new Error('no NIP-46 connector is available in this browser')
  return connectNip46(uri, (parsed) => scope.nostrBunker!.connect(parsed))
}
