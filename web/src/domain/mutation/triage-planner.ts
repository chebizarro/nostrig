import type { Signer, UnsignedEvent } from '../auth/signer'
import type { IntakeDecisionPayload, IntakeQueueItem } from '../entities/intake-types'
import { frontierDigest } from '../protocol/validate'
import { buildDValue, coordinateParts, KIND_COLLABORATION_ENTITY, KIND_OPERATION } from '../protocol/coordinates'
import { encodeGoJson } from '../wire/canonical-json'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonValue } from '../wire/types'
import { descriptorFor } from './registry'

export type TriageChoice =
  | { readonly action: 'accept'; readonly taskId: string; readonly title: string; readonly note?: string }
  | { readonly action: 'decline'; readonly reason: 'duplicate' | 'out-of-scope' | 'not-reproducible' | 'needs-more-information' | 'spam' | 'abuse'; readonly note?: string }
  | { readonly action: 'merge'; readonly taskId: string; readonly note?: string }
  | { readonly action: 'snooze'; readonly until: number; readonly reason: 'needs-more-information' | 'deferred' | 'capacity'; readonly note?: string }
  | { readonly action: 'route'; readonly queue: string; readonly reason: 'out-of-scope' | 'capacity' | 'owned-elsewhere'; readonly note?: string }
  | { readonly action: 'withdraw' }

export interface TriagePlanningContext {
  readonly repository: string
  readonly observedRevision: string
  readonly evidenceComplete: boolean
  readonly online: boolean
  readonly canTriage: boolean
  readonly signerPubkey: string | null
  readonly createdAt: number
}

export type TriagePlan =
  | { readonly kind: 'refused'; readonly reason: string }
  | { readonly kind: 'coordinated'; readonly cliOperation: string; readonly params: Readonly<Record<string, JsonValue>>; readonly expectedFrontierDigest: string; readonly unsignedEvent: UnsignedEvent }
  | { readonly kind: 'direct'; readonly unsignedEvent: UnsignedEvent }

function refusal(reason: string): TriagePlan { return { kind: 'refused', reason } }
function text(value: string, name: string): string {
  const trimmed = value.trim()
  if (trimmed.length === 0) throw new Error(`${name} is required`)
  return trimmed
}

/** Purely plans a decision against the exact Worker-qualified revision and observed frontier. */
export function planTriageAction(item: IntakeQueueItem, choice: TriageChoice, context: TriagePlanningContext): TriagePlan {
  if (!context.online) return refusal('triage actions are online-only')
  if (!context.evidenceComplete || !item.fold.fold.completeness.decisions_settled || !item.fold.fold.completeness.admission_resolved) return refusal('complete intake and policy evidence is required before signing')
  if (context.observedRevision !== item.currentRevision) return refusal('the intake revision changed after this view was observed')
  if (context.signerPubkey === null) return refusal('connect a signer before acting')
  const withdraw = choice.action === 'withdraw'
  if (withdraw ? context.signerPubkey !== item.submitter : !context.canTriage) return refusal(withdraw ? 'only the exact request submitter may withdraw it' : 'this identity is not an authorized triager')

  try {
    const parents = [...(item.fold.fold.observed_frontier ?? [])].sort()
    const digest = frontierDigest(parents)
    const payload: IntakeDecisionPayload = {
      schema: withdraw ? 'manifest.intake-decision.v2' : 'manifest.intake-decision.v1',
      intake: item.coordinate,
      intake_event_id: item.currentRevision,
      reason: withdraw ? 'requester-withdrawal' : choice.action === 'accept' ? 'actionable' : choice.action === 'merge' ? 'duplicate' : choice.reason,
      ...(!withdraw && choice.note?.trim() ? { note: choice.note.trim() } : {}),
      ...(choice.action === 'accept' ? { linked_task: text(choice.taskId, 'task id') } : {}),
      ...(choice.action === 'merge' ? { merge_target: { type: 'task', task: text(choice.taskId, 'merge task') } } : {}),
      ...(choice.action === 'snooze' ? { snooze_until: choice.until } : {}),
      ...(choice.action === 'route' ? { route_target: { type: 'queue', queue: text(choice.queue, 'queue') } } : {}),
      previous_frontier_digest: digest,
    }
    if (choice.action === 'snooze' && (choice.until <= context.createdAt || choice.until - context.createdAt > 365 * 24 * 60 * 60)) return refusal('snooze must end after signing and within 365 days')
    const policy = item.fold.fold.baseline.policy_event_id
    if (!/^[0-9a-f]{64}$/.test(policy)) return refusal('the applied policy revision is unavailable')
    const owner = coordinateParts(context.repository).author
    const policyCoordinate = `${KIND_COLLABORATION_ENTITY}:${owner}:${buildDValue('policy', context.repository, 'current')}`
    const op = `triage/${choice.action}`
    const operation = {
      schema: 'manifest.operation.v1', domain: 'triage', op, repository: context.repository,
      targets: [item.coordinate], policy: policyCoordinate, policy_event_id: policy,
      ...(parents.length ? { parents } : {}), value: payload,
    }
    const unsignedEvent: UnsignedEvent = {
      kind: KIND_OPERATION, created_at: context.createdAt,
      tags: [['s', 'manifest.operation.v1'], ['t', 'manifest:triage'], ['o', op], ['a', context.repository], ['a', policyCoordinate], ['a', item.coordinate]],
      content: encodeGoJson(operation),
    }
    if (withdraw) return { kind: 'direct', unsignedEvent }
    const cliOperation = `triage-${choice.action}`
    const descriptor = descriptorFor(cliOperation)
    const eventKey = choice.action === 'accept' ? 'accept_event' : 'decision_event'
    return {
      kind: 'coordinated', cliOperation: descriptor.cliOperation, expectedFrontierDigest: digest, unsignedEvent,
      params: {
        repo_addr: context.repository,
        [eventKey]: null,
        expected_frontier_digest: digest,
        ...(choice.action === 'accept' ? { task_id: text(choice.taskId, 'task id'), title: text(choice.title, 'title') } : {}),
      },
    }
  } catch (error) {
    return refusal((error as Error).message)
  }
}

export function withSignedTriageEvent(plan: Extract<TriagePlan, { kind: 'coordinated' }>, event: NostrEvent): Readonly<Record<string, JsonValue>> {
  const key = plan.cliOperation === 'triage-accept' ? 'accept_event' : 'decision_event'
  return { ...plan.params, [key]: event as unknown as JsonValue }
}

export async function signTriagePlan(plan: Exclude<TriagePlan, { kind: 'refused' }>, signer: Signer): Promise<NostrEvent> {
  return signer.sign(plan.unsignedEvent)
}
