/**
 * Window-only facade for the install hand-off.
 *
 * The two impure operations the delegated install needs -- drawing a consent
 * nonce and handing the browser to another origin -- live here and nowhere
 * else, so the planner that decides what is signed stays a pure function of its
 * inputs and the semantic-purity rule covers it.
 *
 * The navigation is deliberately a navigation. It is not a fetch: the app makes
 * no request, receives no response, and parses no reply. It ends its own
 * session and a different site begins one, which is why the relay-only
 * directive holds through this flow (docs/designs/web-semantic-certification.md).
 * The destination is a runtime value resolved from a signed app registration,
 * never a literal in this bundle.
 */

export interface NonceSource {
  crypto: { getRandomValues<T extends Uint8Array>(array: T): T }
}

export interface NavigationTarget {
  location: { assign(url: string): void }
}

/** 32 bytes of lowercase hex. The nonce is what makes one challenge one use. */
export function consentNonce(scope: NonceSource = window as unknown as NonceSource): string {
  const bytes = scope.crypto.getRandomValues(new Uint8Array(32))
  let out = ''
  for (const byte of bytes) out += byte.toString(16).padStart(2, '0')
  return out
}

/** Hands the installer's browser to the return URL the state token is bound to. */
export function handOffToInstallTarget(
  url: string,
  scope: NavigationTarget = window as unknown as NavigationTarget,
): void {
  scope.location.assign(url)
}
