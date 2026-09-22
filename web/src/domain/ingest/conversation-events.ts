import type { ConversationFoldEvent } from '../entities/conversation-fold'
import { KIND_OPERATION } from '../protocol/coordinates'
import { decodeOperationEnvelope } from '../protocol/operation-envelope'
import { frontierDigest } from '../protocol/validate'
import { encodeGoJson } from '../wire/canonical-json'
import { firstTagValue, type NostrEvent } from '../wire/nostr-event'
import { WireError } from '../wire/types'

function fail(message: string): never { throw new WireError('conversation', message) }

/**
 * Strictly validates a conversation link/unlink operation for projection.
 * References are references only: nothing here (or anywhere in the browser)
 * ever dereferences a conversation URL.
 */
export function validateConversationOperationEvent(event: NostrEvent): ConversationFoldEvent {
  if (event.kind !== KIND_OPERATION) fail('conversation operation must be kind 1900')
  const envelope = decodeOperationEnvelope(event.content)
  if (envelope.domain !== 'conversation' || (envelope.op !== 'conversation/link' && envelope.op !== 'conversation/unlink')) {
    fail('unknown conversation operation')
  }
  if (envelope.schema !== 'manifest.operation.v1') fail('conversation operation requires the operation schema')
  if (firstTagValue(event, 't') !== 'manifest:conversation' || firstTagValue(event, 'o') !== envelope.op) {
    fail('conversation event tags disagree with its operation')
  }
  const payload = JSON.parse(encodeGoJson(envelope.value)) as ConversationFoldEvent['payload']
  if (payload.schema !== 'manifest.conversation-mutation.v1' || !/^[0-9a-f]{64}$/.test(payload.reference_id)) {
    fail('invalid conversation mutation payload pins')
  }
  const target = payload.target_kind === 'task' ? envelope.task_id : envelope.targets?.[0]
  if (target !== payload.target) fail('conversation target disagrees with the operation envelope')
  if (payload.previous_frontier_digest !== frontierDigest(envelope.parents ?? [])) {
    fail('conversation frontier digest disagrees with its parents')
  }
  if (envelope.op === 'conversation/link' && payload.reference === undefined) fail('conversation/link requires its reference')
  return {
    event_id: event.id, created_at: event.created_at, op: envelope.op,
    ...(envelope.parents?.length ? { parents: envelope.parents } : {}), payload,
  }
}
