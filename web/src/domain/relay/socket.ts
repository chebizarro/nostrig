/**
 * The transport seam.
 *
 * The pool talks to this interface, not to `WebSocket`, so the ingestion
 * semantics that matter -- reconnect, duplicate delivery, reordering, a relay
 * that never sends EOSE, a relay that disagrees with its peers -- can be tested
 * deterministically instead of being hoped for against a live relay.
 */
export interface RelaySocketHandlers {
  onOpen(): void
  onMessage(payload: string): void
  onClose(reason: string): void
  onError(reason: string): void
}

export interface RelaySocket {
  readonly url: string
  send(payload: string): void
  close(): void
}

export type RelaySocketFactory = (url: string, handlers: RelaySocketHandlers) => RelaySocket

export const webSocketFactory: RelaySocketFactory = (url, handlers) => {
  const socket = new WebSocket(url)
  socket.addEventListener('open', () => handlers.onOpen())
  socket.addEventListener('message', (event) => {
    if (typeof event.data === 'string') {
      handlers.onMessage(event.data)
    }
  })
  socket.addEventListener('close', (event) => handlers.onClose(event.reason || 'closed'))
  socket.addEventListener('error', () => handlers.onError('socket error'))
  return {
    url,
    send: (payload) => socket.send(payload),
    close: () => socket.close(),
  }
}
