import { describe, expect, it } from 'vitest'
import type { Conflict } from '../materializer'
import type { TaskWorkspace } from '../../worker/messages'
import { planConflictResolution } from './conflict-planner'

const ref = (eventId: string) => ({
  event_id: eventId.repeat(64).slice(0, 64),
  signer: 'a'.repeat(64),
  created_at: 10,
  operation: 'field/set' as const,
})

function conflict(overrides: Partial<Conflict> = {}): Conflict {
  return {
    kind: 'scalar',
    field: 'title',
    winner: ref('1'),
    loser: ref('2'),
    winner_value: 'certified winner',
    loser_value: 'retained loser',
    ...overrides,
  }
}

function workspace(overrides: Partial<TaskWorkspace> = {}): TaskWorkspace {
  return {
    checkpointEventId: 'c'.repeat(64),
    // Deliberately unequal to the checkpoint event id: the plan must cite the
    // revision, and a fixture where the two matched could not tell them apart.
    baseRevision: 'd'.repeat(64),
    evidence: {
      coverage: 'complete', reasons: [], relays: [], relaysAnswering: [], filterDigests: [],
      lastSuccessAt: 1, highWaterCreatedAt: 1,
    },
    task: { taskId: 'task-1' },
    ...overrides,
  } as TaskWorkspace
}

const choice = { side: 'loser' as const, observedCheckpointEventId: 'c'.repeat(64), online: true }

describe('planConflictResolution', () => {
  it('plans a registry-typed task update whose CAS base is the revision, not the checkpoint', () => {
    const plan = planConflictResolution(workspace(), conflict(), choice)
    expect(plan).toMatchObject({
      kind: 'task-update',
      cliOperation: 'task-update',
      params: { task_id: 'task-1', base_event_id: 'd'.repeat(64), title: 'retained loser' },
      chosenEventId: '2'.repeat(64),
    })
  })

  it('keeps protected fields manual-only', () => {
    expect(planConflictResolution(workspace(), conflict({ field: 'status' }), choice)).toMatchObject({
      kind: 'manual-only', reason: expect.stringContaining('protected'),
    })
  })

  it('keeps unknown fields manual-only', () => {
    expect(planConflictResolution(workspace(), conflict({ field: 'mystery' }), choice)).toMatchObject({
      kind: 'manual-only', reason: expect.stringContaining('no typed'),
    })
  })

  it('refuses a stale checkpoint CAS', () => {
    expect(planConflictResolution(workspace(), conflict(), { ...choice, observedCheckpointEventId: 'd'.repeat(64) })).toMatchObject({
      kind: 'manual-only', reason: expect.stringContaining('stale'),
    })
  })

  it('refuses automatic resolution offline', () => {
    expect(planConflictResolution(workspace({ evidence: { ...workspace().evidence, offline: true } }), conflict(), choice)).toMatchObject({
      kind: 'manual-only', reason: expect.stringContaining('online-only'),
    })
  })

  it.each(['set-element', 'dependency-edge'] as const)('keeps %s conflicts inspectable but manual-only', (kind) => {
    expect(planConflictResolution(workspace(), conflict({ kind }), choice)).toMatchObject({
      kind: 'manual-only', reason: expect.stringContaining('no registry-typed'),
    })
  })
})
