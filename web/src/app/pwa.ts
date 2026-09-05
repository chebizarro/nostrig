import { registerSW } from 'virtual:pwa-register'

export type ApplicationShellLifecycle = 'installing' | 'ready' | 'update-available' | 'error'
export interface ApplicationShellState {
  readonly lifecycle: ApplicationShellLifecycle
  readonly offline: boolean
  readonly error: string | null
}

/** Static-shell lifecycle only. Relay evidence is never stored in Cache Storage. */
export function registerApplicationShell(onState: (state: ApplicationShellState) => void): {
  readonly applyUpdate: () => void
  readonly dispose: () => void
} {
  let lifecycle: ApplicationShellLifecycle = 'installing'
  let error: string | null = null
  const report = () => onState({ lifecycle, offline: !navigator.onLine, error })
  const connectivity = () => report()
  window.addEventListener('online', connectivity)
  window.addEventListener('offline', connectivity)
  report()
  const update = registerSW({
    immediate: true,
    onRegistered() { lifecycle = 'ready'; report() },
    onOfflineReady() { lifecycle = 'ready'; report() },
    onNeedRefresh() { lifecycle = 'update-available'; report() },
    onRegisterError(value) { lifecycle = 'error'; error = String(value); report() },
  })
  return {
    applyUpdate: () => void update(true),
    dispose: () => {
      window.removeEventListener('online', connectivity)
      window.removeEventListener('offline', connectivity)
    },
  }
}
