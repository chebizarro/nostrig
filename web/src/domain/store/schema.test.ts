import 'fake-indexeddb/auto'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { openManifestDatabase, PROJECTION_VERSION, type ManifestDatabase } from './schema'
import {
  projectCheckpoint,
  projectionsAreStale,
  putRawEvent,
  rebuildProjections,
  writeMeta,
} from './repository'
import { supersedes } from '../protocol/validate'
import { REPOSITORY, TestSigner, buildCheckpointEvent } from '../../test/relay-fixtures'

const signer = new TestSigner(5)
let db: ManifestDatabase
let index = 0

beforeEach(async () => {
  index += 1
  db = await openManifestDatabase(`manifest-schema-${index}`)
})

afterEach(() => db.close())

describe('the replaceable-event rule', () => {
  it('prefers the later revision, then the lexically smaller id', () => {
    expect(supersedes({ created_at: 2, id: 'b' }, { created_at: 1, id: 'a' })).toBe(true)
    expect(supersedes({ created_at: 1, id: 'b' }, { created_at: 2, id: 'a' })).toBe(false)
    // The tie-break is what stops two relays leaving two clients permanently
    // disagreeing about which same-second revision is current.
    expect(supersedes({ created_at: 1, id: 'a' }, { created_at: 1, id: 'b' })).toBe(true)
    expect(supersedes({ created_at: 1, id: 'b' }, { created_at: 1, id: 'a' })).toBe(false)
    expect(supersedes({ created_at: 1, id: 'a' }, undefined)).toBe(true)
  })
})

describe('durable events versus disposable projections', () => {
  it('rebuilds projections when they were written under different rules', async () => {
    const checkpoint = buildCheckpointEvent(signer, { taskId: 'task-1', createdAt: 100 })
    await putRawEvent(db, checkpoint, 'wss://relay.a', 1)
    await projectCheckpoint(db, checkpoint)
    await writeMeta(db, 'projectionVersion', PROJECTION_VERSION - 1)

    expect(await projectionsAreStale(db)).toBe(true)
    await rebuildProjections(db, null)
    expect(await projectionsAreStale(db)).toBe(false)
    expect(await db.count('projection_tasks')).toBe(1)
  })

  it('recovers a wiped projection store from the verified events alone', async () => {
    const checkpoint = buildCheckpointEvent(signer, { taskId: 'task-1', createdAt: 100 })
    await putRawEvent(db, checkpoint, 'wss://relay.a', 1)
    await projectCheckpoint(db, checkpoint)

    // Quota eviction, corruption, or a schema bump: the projections are gone,
    // the proven events are not.
    await db.clear('projection_tasks')
    expect(await db.count('projection_tasks')).toBe(0)

    await rebuildProjections(db, null)
    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    expect(projection?.state.title).toBe('task task-1')
  })

  it('never stores an event that failed verification', async () => {
    const checkpoint = buildCheckpointEvent(signer, { taskId: 'task-1', createdAt: 100 })
    const forged = { ...checkpoint, created_at: checkpoint.created_at + 1 }
    const outcome = await putRawEvent(db, forged, 'wss://relay.a', 1)
    expect(outcome.stored).toBe(false)
    expect(outcome.reason).toBe('id-mismatch')
    expect(await db.count('raw_events')).toBe(0)
  })

  it('reopens an existing database without losing what was proven', async () => {
    const checkpoint = buildCheckpointEvent(signer, { taskId: 'task-1', createdAt: 100 })
    await putRawEvent(db, checkpoint, 'wss://relay.a', 1)
    const name = `manifest-schema-${index}`
    db.close()

    db = await openManifestDatabase(name)
    expect(await db.count('raw_events')).toBe(1)
  })
})
