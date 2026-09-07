import { describe, expect, it } from 'vitest'
import { loadCorpus } from '../../test/corpus'
import { expectGoCanonicalEqual } from '../../test/canonical-match'
import { encodeGoJson } from '../wire/canonical-json'
import { decodeNostrEvent, type NostrEvent } from '../wire/nostr-event'
import type { JsonValue } from '../wire/types'
import {
  applyEvent,
  createMaterializer,
  exportReplayBasis,
  frontier,
  materializedTask,
  observeMaterializer,
  restoreTask,
  type AuthorizationDecision,
  type MaterializerConfig,
  type MaterializerObservation,
  type MaterializerState,
  type ReplayBasis,
  type TaskCoordinate,
} from './index'

interface FixtureStep {
  event: unknown
  authorization: AuthorizationDecision
  result?: unknown
}

interface FixturePermutation {
  order: number[]
}

interface FixtureRestore {
  use_basis: boolean
  authority: AuthorizationDecision
  checkpoint_event: unknown
  basis?: ReplayBasis
  steps: FixtureStep[]
  observation: Record<string, unknown>
}

interface Fixture {
  name: string
  coordinate: TaskCoordinate
  config: MaterializerConfig
  steps: FixtureStep[]
  permutations?: FixturePermutation[]
  observation: Record<string, unknown>
  restore?: FixtureRestore
}

const CORPUS = [
  'arrival-permutations',
  'missing-parent-cascade',
  'duplicate-and-collision',
  'authorization-outcomes',
  'scalar-lww-conflict',
  'observed-remove-set',
  'stable-dependency-edge',
  'checkpoint-exact-replay',
  'checkpoint-only-completeness',
  'comments-and-streams',
  'lifecycle-coordination-gates',
  'v2-compatibility',
  'lifecycle-reopen-regression',
  'lifecycle-protected-family',
  'delete-live-task',
  'delete-completed-purge',
  'reopen-then-delete',
  'delete-refusals',
] as const

function reify(value: JsonValue): unknown {
  return JSON.parse(encodeGoJson(value)) as unknown
}

const corpus = new Map(
  loadCorpus('materializer').map((file) => [file.name.replace(/\.json$/, ''), reify(file.value) as Fixture]),
)

function fixture(name: typeof CORPUS[number]): Fixture {
  const found = corpus.get(name)
  if (found === undefined) throw new Error(`missing materializer corpus ${name}`)
  return found
}

function event(step: FixtureStep): NostrEvent {
  return decodeNostrEvent(step.event)
}

function applySteps(candidate: Fixture, order?: readonly number[]): MaterializerState {
  let state = createMaterializer(candidate.coordinate, candidate.config)
  for (const index of order ?? candidate.steps.map((_, position) => position)) {
    const step = candidate.steps[index] as FixtureStep
    state = applyEvent(state, event(step), step.authorization).state
  }
  return state
}

const OBSERVATION_FIELDS: readonly (keyof MaterializerObservation)[] = [
  'state', 'snapshot', 'replay_basis', 'replay_basis_error', 'conflicts', 'streams', 'comments',
  'comment_histories', 'pending', 'frontier', 'state_info', 'v2_compatibility_revision',
]

function expectObservation(candidate: Fixture, state: MaterializerState, context: string): void {
  const actual = observeMaterializer(state)
  const fields = OBSERVATION_FIELDS.filter((field) => field in candidate.observation)
  for (const field of fields) {
    expectGoCanonicalEqual(
      actual[field] as unknown as JsonValue,
      candidate.observation[field] as JsonValue,
      `${context} ${field}`,
    )
    expect(actual[field], `${context} ${field} observable shape`).toEqual(candidate.observation[field])
  }
  expect(Object.keys(actual)).toEqual(fields)
}

describe('complete materializer corpus certification', () => {
  it.each(CORPUS)('%s reproduces every declared arrival result and reachable observation', (name) => {
    const candidate = fixture(name)
    let state = createMaterializer(candidate.coordinate, candidate.config)
    candidate.steps.forEach((step, index) => {
      const applied = applyEvent(state, event(step), step.authorization)
      expectGoCanonicalEqual(
        applied.result as unknown as JsonValue,
        step.result as JsonValue,
        `${name} arrival ${index}`,
      )
      state = applied.state
    })
    expectObservation(candidate, state, name)
  })

  it('converges for all 330 frozen alternative arrival orders, including all 120 general orders', () => {
    let permutations = 0
    for (const name of CORPUS) {
      const candidate = fixture(name)
      for (const [index, permutation] of (candidate.permutations ?? []).entries()) {
        expect(permutation.order).toHaveLength(candidate.steps.length)
        expect(new Set(permutation.order).size).toBe(candidate.steps.length)
        expectObservation(candidate, applySteps(candidate, permutation.order), `${name} permutation ${index}`)
        permutations += 1
      }
    }
    expect(fixture('arrival-permutations').permutations).toHaveLength(120)
    expect(permutations).toBe(330)
  })

  it('rejects replay-basis integrity tampering and refuses checkpoint-only basis export', () => {
    const exact = fixture('checkpoint-exact-replay')
    const exactRestore = exact.restore as FixtureRestore
    expect(() => restoreTask(
      exact.config,
      decodeNostrEvent(exactRestore.checkpoint_event),
      { ...(exactRestore.basis as ReplayBasis), digest: '0'.repeat(64) },
      exactRestore.authority,
    )).toThrow('materializer invalid_value: replay basis digest mismatch')

    const bounded = fixture('checkpoint-only-completeness')
    const boundedRestore = bounded.restore as FixtureRestore
    const boundedState = restoreTask(
      bounded.config, decodeNostrEvent(boundedRestore.checkpoint_event), undefined, boundedRestore.authority,
    )
    expect(() => exportReplayBasis(boundedState)).toThrow(
      'materializer missing_seed_provenance: checkpoint-only state cannot export an exact replay basis',
    )
  })

  it.each(['checkpoint-exact-replay', 'checkpoint-only-completeness'] as const)('%s restores and continues byte-identically', (name) => {
    const candidate = fixture(name)
    const restore = candidate.restore as FixtureRestore
    let state = restoreTask(
      candidate.config,
      decodeNostrEvent(restore.checkpoint_event),
      restore.use_basis ? restore.basis : undefined,
      restore.authority,
    )
    restore.steps.forEach((step, index) => {
      const applied = applyEvent(state, event(step), step.authorization)
      expectGoCanonicalEqual(applied.result as unknown as JsonValue, step.result as JsonValue, `${name} restore arrival ${index}`)
      state = applied.state
    })
    expectObservation({ ...candidate, observation: restore.observation }, state, `${name} restore`)
  })
})

function changedOperationEvent(
  source: NostrEvent,
  id: string,
  createdAt: number,
  change: (body: Record<string, unknown>) => void,
): NostrEvent {
  const body = JSON.parse(source.content) as Record<string, unknown>
  change(body)
  const operation = String(body['op'])
  return {
    ...source,
    id,
    created_at: createdAt,
    content: JSON.stringify(body),
    tags: source.tags.map((tag) => tag[0] === 'o' ? ['o', operation] : [...tag]),
  }
}

describe('item-2 source-parity regressions beyond the frozen vectors', () => {
  it('materializes the canonical molecule gate response after authority validation', () => {
    const candidate = fixture('lifecycle-coordination-gates')
    let state = applySteps({ ...candidate, steps: candidate.steps.slice(0, -1) })
    const gateStep = candidate.steps.at(-1) as FixtureStep
    const gateEvent = event(gateStep)
    const applied = applyEvent(state, gateEvent, gateStep.authorization)
    expect(applied.result.status).toBe('applied')
    state = applied.state

    const observation = observeMaterializer(state)
    expect(observation.state['quality_gate']).toEqual({
      required: true,
      state: 'approved',
      source: gateEvent.pubkey,
      reason: 'all gates green',
      checked_at: gateEvent.created_at,
    })
    expect(observation.streams.find((stream) => stream.kind === 'gate')?.entries?.[0]?.value).toEqual({
      schema: 'manifest.gate-response.v1',
      run_id: 'run-1',
      gate_id: 'gate-1',
      decision: 'approved',
      detail: 'all gates green',
      expected_proof_revision: '',
    })
  })

  it('keeps note-mode comments in the comment stream without inflating comment_count', () => {
    const candidate = fixture('arrival-permutations')
    let state = applySteps({ ...candidate, steps: candidate.steps.slice(0, 4) })
    const note = changedOperationEvent(event(candidate.steps[4] as FixtureStep), '1'.repeat(64), 41, (body) => {
      ;(body['value'] as Record<string, unknown>)['mode'] = 'note'
    })
    state = applyEvent(state, note, { outcome: 'allow', capabilities: ['mutation'] }).state
    const observation = observeMaterializer(state)
    expect(observation.streams.find((stream) => stream.kind === 'comment')?.entries).toHaveLength(1)
    expect(observation.streams.find((stream) => stream.kind === 'note')).not.toHaveProperty('entries')
    expect(observation.state).not.toHaveProperty('comment_count')
    expect(observation.comments[0]?.mode).toBe('note')
  })

  it('rejects duplicate imported comment identities across distinct event IDs', () => {
    const candidate = fixture('arrival-permutations')
    let state = applySteps({ ...candidate, steps: candidate.steps.slice(0, 4) })
    const base = event(candidate.steps[4] as FixtureStep)
    const imported = (id: string): NostrEvent => changedOperationEvent(base, id, 41, (body) => {
      body['import'] = { batch_id: 'batch-1', source: 'legacy', source_id: 'comment-7' }
    })
    state = applyEvent(state, imported('2'.repeat(64)), { outcome: 'allow', capabilities: ['mutation'] }).state
    const duplicate = applyEvent(state, imported('3'.repeat(64)), { outcome: 'allow', capabilities: ['mutation'] })
    expect(duplicate.result.rejection).toEqual({
      code: 'invalid_value',
      message: 'duplicate imported comment identity legacy/comment-7',
      retryable: false,
    })
  })

  it('clears the epic alias with a winning parent_id clear', () => {
    const candidate = fixture('arrival-permutations')
    let state = applySteps({ ...candidate, steps: candidate.steps.slice(0, 2) })
    const base = event(candidate.steps[0] as FixtureStep)
    const parentSet = changedOperationEvent(base, '4'.repeat(64), 30, (body) => {
      body['parents'] = [event(candidate.steps[1] as FixtureStep).id]
      body['field'] = 'parent_id'
      body['value'] = 'parent-1'
    })
    state = applyEvent(state, parentSet, { outcome: 'allow', capabilities: ['mutation'] }).state
    const parentClear = changedOperationEvent(parentSet, '5'.repeat(64), 40, (body) => {
      body['op'] = 'field/clear'
      body['parents'] = [parentSet.id]
      delete body['value']
    })
    state = applyEvent(state, parentClear, { outcome: 'allow', capabilities: ['mutation'] }).state
    expect(observeMaterializer(state).state).not.toHaveProperty('parent_id')
    expect(observeMaterializer(state).state).not.toHaveProperty('epic')
  })

  it('uses strict lifecycle decoding for authority and causal archive checks', () => {
    const candidate = fixture('arrival-permutations')
    let state = applySteps({ ...candidate, steps: candidate.steps.slice(0, 2) })
    const base = event(candidate.steps[1] as FixtureStep)
    const archive = changedOperationEvent(base, '6'.repeat(64), 30, (body) => {
      body['parents'] = [base.id]
      body['value'] = { action: 'archive' }
    })
    state = applyEvent(state, archive, {
      outcome: 'allow', capabilities: ['mutation', 'protected-transition'], protected_transition: true,
    }).state
    const repeated = changedOperationEvent(archive, '7'.repeat(64), 40, (body) => {
      body['parents'] = [archive.id]
    })
    const repeatedResult = applyEvent(state, repeated, {
      outcome: 'allow', capabilities: ['mutation', 'protected-transition'], protected_transition: true,
    }).result
    expect(repeatedResult.rejection?.message).toBe('lifecycle/transition payload: task is already archived')

    const malformed = changedOperationEvent(base, '8'.repeat(64), 31, (body) => {
      body['parents'] = [base.id]
      body['value'] = { action: 'archive', invented: true }
    })
    const malformedResult = applyEvent(
      applySteps({ ...candidate, steps: candidate.steps.slice(0, 2) }),
      malformed,
      { outcome: 'allow', capabilities: ['mutation'] },
    ).result
    expect(malformedResult.rejection?.code).toBe('invalid_value')
    expect(malformedResult.rejection?.message).toContain('json: unknown field "invented"')
  })
})

describe('item-2 kernel purity', () => {
  it('branches without mutating its input and is deterministic from the same input', () => {
    const candidate = fixture('arrival-permutations')
    const initial = createMaterializer(candidate.coordinate, candidate.config)
    const firstStep = candidate.steps[0] as FixtureStep
    const secondStep = candidate.steps[1] as FixtureStep
    const left = applyEvent(initial, event(firstStep), firstStep.authorization)
    const right = applyEvent(initial, event(firstStep), firstStep.authorization)
    const leftReady = applyEvent(left.state, event(secondStep), secondStep.authorization)
    const rightReady = applyEvent(right.state, event(secondStep), secondStep.authorization)

    expect(materializedTask(initial)).toEqual(materializedTask(createMaterializer(candidate.coordinate, candidate.config)))
    expect(observeMaterializer(initial)).toMatchObject({ state: { id: candidate.coordinate.task_id }, replay_basis_error: expect.any(String) })
    expect(left.result).toEqual(right.result)
    expect(leftReady.result).toEqual(rightReady.result)
    expect(observeMaterializer(leftReady.state)).toEqual(observeMaterializer(rightReady.state))
  })

  it('does not retain retryable authorization outcomes', () => {
    const candidate = fixture('authorization-outcomes')
    let state = createMaterializer(candidate.coordinate, candidate.config)
    for (const step of candidate.steps.slice(0, 2)) state = applyEvent(state, event(step), step.authorization).state
    const before = observeMaterializer(state)
    const unresolved = candidate.steps[2] as FixtureStep
    const attempted = applyEvent(state, event(unresolved), unresolved.authorization)
    expect(attempted.result.rejection?.retryable).toBe(true)
    expect(observeMaterializer(attempted.state)).toEqual(before)
  })

  it('keeps reducer rejection atomic and returns defensive arrays', () => {
    const candidate = fixture('missing-parent-cascade')
    let state = createMaterializer(candidate.coordinate, candidate.config)
    for (const step of candidate.steps.slice(0, 4)) state = applyEvent(state, event(step), step.authorization).state
    const before = observeMaterializer(state)
    const invalid = candidate.steps[4] as FixtureStep
    const attempted = applyEvent(state, event(invalid), invalid.authorization)
    const after = observeMaterializer(attempted.state)

    expect(after.state).toEqual(before.state)
    expect(after.conflicts).toEqual(before.conflicts)
    expect(after.streams).toEqual(before.streams)
    expect(after.comments).toEqual(before.comments)
    expect(after.frontier).toEqual(before.frontier)

    const leaked = frontier(attempted.state)
    leaked.push('not-a-real-event')
    expect(frontier(attempted.state)).not.toContain('not-a-real-event')
  })
})
