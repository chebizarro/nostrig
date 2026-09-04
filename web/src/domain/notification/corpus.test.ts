import { describe, expect, it } from 'vitest'
import { expectGoCanonicalEqual } from '../../test/canonical-match'
import { loadCorpus } from '../../test/corpus'
import { encodeGoJson } from '../wire/canonical-json'
import type { JsonValue } from '../wire/types'
import { evaluateNotification, evaluationInputDigest, type EvaluationInput, type NotificationEvaluationResult } from './index'

interface Fixture {
  readonly name: string
  readonly about: string
  readonly input: EvaluationInput
  readonly result: NotificationEvaluationResult
  readonly error?: string
}

function reify(value: JsonValue): unknown {
  return JSON.parse(encodeGoJson(value)) as unknown
}

const fixtures = loadCorpus('notification').map((file) => reify(file.value) as Fixture)

describe('notification derivation Go certification', () => {
  it('loads the complete nine-vector authority corpus in place', () => {
    expect(fixtures).toHaveLength(9)
    expect(fixtures.map((fixture) => fixture.name)).toEqual([
      'assignee-change-notifies-the-new-assignee',
      'comment-notifies-only-subscribers',
      'grant-change-notifies-the-principal',
      'incomplete-evidence-emits-nothing',
      'mute-beats-route-and-batching-defers',
      'project-health-notifies-followers',
      'removed-member-is-not-told',
      'self-notification-is-suppressed',
      'view-membership-entered-and-left',
    ])
  })

  it.each(fixtures)('$name reproduces the Go result and error byte-for-byte', (fixture) => {
    const actual = evaluateNotification(fixture.input)
    expect(actual.error).toBe(fixture.error)
    expectGoCanonicalEqual(
      actual.result as unknown as JsonValue,
      fixture.result as unknown as JsonValue,
      fixture.name,
    )
    expect(actual.result).toEqual(fixture.result)
    expect(evaluationInputDigest(fixture.input)).toBe(fixture.result.evidence.input_digest)
  })

  it('defers a matching daily route instead of treating it as immediate', () => {
    const base = fixtures.find((fixture) => fixture.name === 'assignee-change-notifies-the-new-assignee') as Fixture
    const recipient = base.input.facts.recipients?.[0]
    if (recipient === undefined) throw new Error('assignee fixture has no recipient')
    const input: EvaluationInput = {
      ...base.input,
      facts: {
        ...base.input.facts,
        recipients: [{
          ...recipient,
          preferences: {
            schema: 'manifest.notification-preferences.v1',
            repository: base.input.repository,
            owner: recipient.principal,
            action: 'set',
            policy: base.input.policy.coordinate,
            policy_event_id: base.input.policy.event_id,
            enabled: true,
            routes: [{
              channel: 'email',
              target_ref: 'digest/alice',
              enabled: true,
              schedule: { mode: 'daily', time_zone: 'America/Vancouver', minute: 540 },
            }],
          },
          preference_event_id: '1'.repeat(64),
        }],
      },
    }
    expect(evaluateNotification(input).result.omissions).toEqual([{
      recipient: recipient.principal,
      rule: 'task-assigned',
      subject: 'task-1',
      channel: 'email',
      target_ref: 'digest/alice',
      reason: 'schedule-not-supported',
    }])
  })
})
