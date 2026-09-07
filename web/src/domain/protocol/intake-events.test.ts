import { describe, expect, it } from 'vitest'
import type { IntakeQueueItem } from '../entities/intake-types'
import { planTriageAction } from '../mutation/triage-planner'
import type { NostrEvent } from '../wire/nostr-event'
import { validateTriageDecisionEvent } from './triage-events'

const submitter = 'b'.repeat(64), owner = 'a'.repeat(64), repository = `30617:${owner}:manifest`
const item = { coordinate: `30910:${submitter}:intake:${encodeURIComponent(repository)}:request`, title: 'Request', submitter, currentRevision: '1'.repeat(64), fold: { dispositions: {}, reasons: {}, fold: { baseline: { disposition: 'admitted', mode: 'anyone', policy_event_id: '2'.repeat(64), submitter_is_writer: false }, completeness: { admission_resolved: true, decisions_settled: true }, observed_frontier: [] } } } as unknown as IntakeQueueItem

describe('strict triage event validation', () => {
  it('accepts an exact submitter-authored V2 withdrawal and rejects another author', () => {
    const plan = planTriageAction(item, { action: 'withdraw' }, { repository, observedRevision: item.currentRevision, evidenceComplete: true, online: true, canTriage: false, signerPubkey: submitter, createdAt: 10 })
    expect(plan.kind).toBe('direct')
    if (plan.kind !== 'direct') return
    const event: NostrEvent = { ...plan.unsignedEvent, id: '3'.repeat(64), pubkey: submitter, sig: '4'.repeat(128), tags: plan.unsignedEvent.tags.map((tag) => [...tag]) }
    expect(validateTriageDecisionEvent(event).op).toBe('triage/withdraw')
    expect(() => validateTriageDecisionEvent({ ...event, pubkey: owner })).toThrow(/submitter/)
  })
})
