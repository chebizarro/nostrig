import { describe, expect, it } from 'vitest'
import type { IntakeQueueItem } from '../entities/intake-types'
import { decodeOperationEnvelope } from '../protocol/operation-envelope'
import { planTriageAction } from './triage-planner'
import { descriptorFor } from './registry'

const submitter = 'b'.repeat(64)
const triager = 'c'.repeat(64)
const repository = `30617:${'a'.repeat(64)}:manifest`
const revision = '1'.repeat(64)
const item: IntakeQueueItem = {
  coordinate: `30910:${submitter}:intake:${encodeURIComponent(repository)}:request`, title: 'Request', submitter, currentRevision: revision,
  fold: { dispositions: {}, reasons: {}, fold: {
    coordinate: '', has_request: true, current_event_id: revision, submitter, baseline: { disposition: 'admitted', mode: 'anyone', policy_event_id: '2'.repeat(64), submitter_is_writer: false }, baseline_resolved: true,
    state: 'new', applied_frontier: [], observed_frontier: ['3'.repeat(64)], history: [], sla: { applies: false, settled: true },
    completeness: { request_observed: true, admission_resolved: true, configuration_resolved: true, decisions_settled: true, template_deferred: false },
  } },
}
const context = { repository, observedRevision: revision, evidenceComplete: true, online: true, canTriage: true, signerPubkey: triager, createdAt: 1_700_000_000 }

describe('triage action planning', () => {
  it.each([
    [{ action: 'accept', taskId: 'task-1', title: 'Task' }, 'triage-accept'],
    [{ action: 'decline', reason: 'out-of-scope' }, 'triage-decline'],
    [{ action: 'merge', taskId: 'task-2' }, 'triage-merge'],
    [{ action: 'snooze', reason: 'deferred', until: 1_700_003_600 }, 'triage-snooze'],
    [{ action: 'route', reason: 'owned-elsewhere', queue: 'platform' }, 'triage-route'],
  ] as const)('maps %s only to its existing registry method', (choice, operation) => {
    const plan = planTriageAction(item, choice, context)
    expect(plan.kind).toBe('coordinated')
    if (plan.kind !== 'coordinated') return
    expect(plan.cliOperation).toBe(operation)
    expect(descriptorFor(operation).offlineQueue).toBe('never')
    expect(decodeOperationEnvelope(plan.unsignedEvent.content).domain).toBe('triage')
  })

  it('keeps admission-set fold-only and absent from the web mutation registry', () => expect(() => descriptorFor('triage-admission-set')).toThrow())
  it('refuses before signing when offline', () => expect(planTriageAction(item, { action: 'decline', reason: 'spam' }, { ...context, online: false })).toEqual({ kind: 'refused', reason: 'triage actions are online-only' }))
  it('refuses stale revision and incomplete evidence before signing', () => {
    expect(planTriageAction(item, { action: 'decline', reason: 'spam' }, { ...context, observedRevision: '4'.repeat(64) }).kind).toBe('refused')
    expect(planTriageAction(item, { action: 'decline', reason: 'spam' }, { ...context, evidenceComplete: false }).kind).toBe('refused')
  })
  it('plans withdrawal only as the exact submitter direct event using V2', () => {
    expect(planTriageAction(item, { action: 'withdraw' }, context).kind).toBe('refused')
    const plan = planTriageAction(item, { action: 'withdraw' }, { ...context, signerPubkey: submitter, canTriage: false })
    expect(plan.kind).toBe('direct')
    if (plan.kind === 'direct') expect((decodeOperationEnvelope(plan.unsignedEvent.content).value as { schema: string }).schema).toBe('manifest.intake-decision.v2')
  })
})
