import { INTAKE_DECISION_OPERATIONS, type IntakeDecision, type IntakeDecisionOperation, type IntakeDecisionPayload } from '../entities/intake-types'
import { KIND_OPERATION } from './coordinates'
import { decodeOperationEnvelope } from './operation-envelope'
import { frontierDigest } from './validate'
import { encodeGoJson } from '../wire/canonical-json'
import { firstTagValue, type NostrEvent } from '../wire/nostr-event'
import { WireError } from '../wire/types'

function fail(message: string): never { throw new WireError('triage', message) }
const reasonOps: Record<string, readonly string[]> = {
  actionable: ['triage/accept'], duplicate: ['triage/merge','triage/decline'], 'out-of-scope': ['triage/decline','triage/route'],
  'not-reproducible': ['triage/decline'], 'needs-more-information': ['triage/snooze','triage/decline'], deferred: ['triage/snooze'],
  capacity: ['triage/snooze','triage/route'], 'owned-elsewhere': ['triage/route'], spam: ['triage/decline','triage/admission-set'],
  abuse: ['triage/decline','triage/admission-set'], 'false-positive': ['triage/admission-set'],
}

/** Strictly validates a triage operation without widening the task materializer domain. */
export function validateTriageDecisionEvent(event: NostrEvent): IntakeDecision {
  if (event.kind !== KIND_OPERATION) fail('triage decision must be kind 1900')
  const envelope = decodeOperationEnvelope(event.content)
  if (envelope.domain !== 'triage' || !INTAKE_DECISION_OPERATIONS.includes(envelope.op as IntakeDecisionOperation)) fail('unknown triage operation')
  if (envelope.schema !== 'manifest.operation.v1' || envelope.targets?.length !== 1) fail('triage decision requires one intake target')
  if (firstTagValue(event, 't') !== 'manifest:triage' || firstTagValue(event, 'o') !== envelope.op) fail('triage event tags disagree with its operation')
  const payload = JSON.parse(encodeGoJson(envelope.value)) as IntakeDecisionPayload
  const keys = Object.keys(payload).sort()
  const expectedSchema = envelope.op === 'triage/withdraw' ? 'manifest.intake-decision.v2' : 'manifest.intake-decision.v1'
  if (payload.schema !== expectedSchema || payload.intake !== envelope.targets[0] || !/^[0-9a-f]{64}$/.test(payload.intake_event_id)) fail('invalid intake decision payload pins')
  if (payload.previous_frontier_digest !== frontierDigest(envelope.parents ?? [])) fail('decision frontier digest disagrees with its parents')
  if (envelope.op === 'triage/withdraw') {
    if (keys.join(',') !== 'intake,intake_event_id,previous_frontier_digest,reason,schema' || payload.reason !== 'requester-withdrawal') fail('withdrawal must use the exact V2 payload')
    if (event.pubkey !== payload.intake.split(':')[1]) fail('only the request submitter may author a withdrawal')
  } else {
    if (!reasonOps[payload.reason]?.includes(envelope.op)) fail('reason is not valid for this triage operation')
    const specific = ['linked_task','merge_target','snooze_until','route_target','disposition']
    for (const field of specific) {
      const required = envelope.op === 'triage/accept' ? 'linked_task' : envelope.op === 'triage/merge' ? 'merge_target' : envelope.op === 'triage/snooze' ? 'snooze_until' : envelope.op === 'triage/route' ? 'route_target' : envelope.op === 'triage/admission-set' ? 'disposition' : ''
      if ((field === required) !== Object.prototype.hasOwnProperty.call(payload, field)) fail(`${envelope.op} has invalid action fields`)
    }
  }
  return { event_id: event.id, author: event.pubkey, created_at: event.created_at, op: envelope.op as IntakeDecisionOperation, ...(envelope.parents?.length ? { parents: envelope.parents } : {}), payload }
}
