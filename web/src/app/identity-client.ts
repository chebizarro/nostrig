/** Window-only identity facade. Preact never imports signer implementations. */
export { connectNip07, shortPubkey } from '../domain/auth/signer'
export type { Signer } from '../domain/auth/signer'
