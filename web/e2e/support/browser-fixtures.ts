import type { Page } from '@playwright/test'

/**
 * Installs the always-accept fake relay shared by the plain non-realtime specs:
 * every EVENT frame is answered with a synchronous OK and the socket opens on
 * the next microtask. Specs that script REQ subscriptions, coordinator
 * responses, or connection lifecycle (admin, realtime, install) keep their own
 * richer socket -- those are genuinely different relays, not copies of this one.
 */
export async function installAcceptAllRelay(page: Page): Promise<void> {
  await page.addInitScript(() => {
    class SocketMock {
      static OPEN = 1
      readyState = 1
      listeners = new Map<string, Array<(event: Event) => void>>()
      constructor() { queueMicrotask(() => this.emit('open', new Event('open'))) }
      addEventListener(type: string, listener: (event: Event) => void) {
        this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener])
      }
      send(raw: string) {
        const message = JSON.parse(raw)
        if (message[0] === 'EVENT') {
          this.emit('message', new MessageEvent('message', { data: JSON.stringify(['OK', message[1].id, true, 'saved']) }))
        }
      }
      close() {}
      emit(type: string, event: Event) { for (const listener of this.listeners.get(type) ?? []) listener(event) }
    }
    ;(window as unknown as { WebSocket: unknown }).WebSocket = SocketMock
  })
}
