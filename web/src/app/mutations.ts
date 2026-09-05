import { MutationService, type MutationDisposition, type MutationTransportReceipt } from '../domain/mutation/service'
import { RelayPublisher } from '../domain/relay/publisher'
import { RelayPool } from '../domain/relay/pool'
import { webSocketFactory } from '../domain/relay/socket'
import { openManifestDatabase } from '../domain/store/schema'
import type { Signer } from '../domain/auth/signer'
import type { Settings } from '../domain/config/settings'
import type { NostrEvent } from '../domain/wire/nostr-event'
import type { PublishOutcome } from '../domain/mutation/transport'

/**
 * Where the mutation transport lives, and why it lives there.
 *
 * The signer is a window API and its material must never reach a context that
 * persists anything, so the Worker cannot hold it. But the transport needs the
 * signer twice: once to sign the seal that carries the caller's authorization,
 * and again to decrypt the wrapped response. So the transport runs in the
 * window beside the signer.
 *
 * It shares the same IndexedDB database the Worker owns -- IndexedDB is
 * transactional, and the queue is the only store this side writes -- which is
 * what lets the Worker serve the queue view and the transport prove
 * materialization from the same projections. Reads stay entirely the Worker's.
 */
export interface MutationSession {
  readonly service: MutationService
  publishDirect(event: NostrEvent): Promise<PublishOutcome>
  close(): void
}

export async function openMutationSession(
  settings: Settings,
  signer: Signer,
  now: () => number = Date.now,
  onReceipt?: (receipt: MutationTransportReceipt) => void,
): Promise<MutationSession> {
  const db = await openManifestDatabase()
  const pool = new RelayPool({
    relays: settings.relays,
    socketFactory: webSocketFactory,
    onEvent: (event) => publisher.handle(event),
  })
  const publisher = new RelayPublisher({ pool })
  pool.connect()

  const service = new MutationService({
    db,
    repository: settings.repository,
    coordinator: settings.coordinator,
    signer,
    publisher,
    online: () => navigator.onLine,
    now,
    onReceipt,
  })
  return {
    service,
    publishDirect: (event) => publisher.publish(event),
    close() {
      pool.close()
      db.close()
    },
  }
}

export function describeDisposition(disposition: MutationDisposition): string {
  switch (disposition.kind) {
    case 'acknowledged':
      return 'The coordinator acknowledged this command. It is not shown as done until this client observes the result.'
    case 'queued':
      return 'Signed and held locally. It will be submitted, unchanged, when a relay is reachable.'
    case 'conflicted':
      return `The task moved on before this command reached the coordinator: ${disposition.message}. Refresh and rebase it.`
    case 'rejected':
      return `The coordinator refused this command: ${disposition.message}`
    case 'ambiguous':
      return `The outcome is unknown: ${disposition.reason}. Some relay may already hold this command, so it is not resubmitted automatically.`
    case 'refused':
      return disposition.message
  }
}
