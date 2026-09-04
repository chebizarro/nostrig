import { registerSW } from 'virtual:pwa-register'

/**
 * Service-worker registration.
 *
 * The worker caches the versioned application shell and nothing else. It is
 * emphatically not a data cache: a cached relay answer would let the UI claim
 * knowledge it never observed, and relay completeness is evidence this app
 * records rather than a side effect of an HTTP cache.
 *
 * Updates are offered, never applied silently. Reloading underneath somebody
 * mid-read would swap the code that produced what they are looking at.
 */
export function registerApplicationShell(onUpdateAvailable: () => void): () => void {
  const update = registerSW({
    immediate: true,
    onNeedRefresh: onUpdateAvailable,
  })
  return () => void update(true)
}
