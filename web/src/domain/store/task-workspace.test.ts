import { describe, expect, it } from 'vitest'
import type { Operation } from '../protocol/operation'
import type { TaskTimelineEntry } from '../../worker/messages'
import { orderTaskTimeline } from './task-workspace'

const operation = (parents: string[] = []): Operation => ({
  schema: 'manifest.operation.v1',
  domain: 'task',
  op: 'field/set',
  repository: 'repo',
  task_id: 'task-1',
  policy: 'policy',
  policy_event_id: 'f'.repeat(64),
  parents,
  field: 'title',
  value: 'value',
})

function entry(id: string, createdAt: number, parents: string[] = []): TaskTimelineEntry {
  return {
    eventId: id,
    createdAt,
    signer: 'a'.repeat(64),
    actorRoot: 'a'.repeat(64),
    operation: operation(parents),
    outcome: 'applied',
    parents,
    summary: id,
  }
}

function permutations<T>(values: readonly T[]): T[][] {
  if (values.length < 2) return [[...values]]
  return values.flatMap((value, index) => permutations([...values.slice(0, index), ...values.slice(index + 1)]).map((tail) => [value, ...tail]))
}

describe('task timeline semantic ordering', () => {
  it('is permutation-independent and keeps parents before children', () => {
    const parent = entry('b'.repeat(64), 20)
    const concurrent = entry('a'.repeat(64), 20)
    const child = entry('0'.repeat(64), 10, [parent.eventId])
    for (const arrival of permutations([child, parent, concurrent])) {
      expect(orderTaskTimeline(arrival).map((item) => item.eventId)).toEqual([
        concurrent.eventId,
        parent.eventId,
        child.eventId,
      ])
    }
  })

  it('orders equal-time concurrent entries by event id, never arrival order', () => {
    const entries = [entry('3'.repeat(64), 30), entry('1'.repeat(64), 30), entry('2'.repeat(64), 30)]
    for (const arrival of permutations(entries)) {
      expect(orderTaskTimeline(arrival).map((item) => item.eventId[0])).toEqual(['1', '2', '3'])
    }
  })

  it('retains an entry with an unavailable parent without inventing that history', () => {
    const item = entry('2'.repeat(64), 30, ['1'.repeat(64)])
    expect(orderTaskTimeline([item])).toEqual([item])
  })
})
