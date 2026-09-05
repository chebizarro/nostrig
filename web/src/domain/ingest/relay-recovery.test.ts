import 'fake-indexeddb/auto'
import { describe, expect, it } from 'vitest'
import { IngestSession } from './pipeline'
import { materializedOperationFilters } from '../relay/filter-plan'
import { getCoverage, projectCheckpoint, putRawEvent } from '../store/repository'
import { openManifestDatabase } from '../store/schema'
import { allowSignedOperation } from '../store/repository'
import { REPOSITORY, TestSigner, buildCheckpointEvent, buildOperationEvent, fakeRelayFleet } from '../../test/relay-fixtures'

async function settle(times = 20): Promise<void> {
  for (let index = 0; index < times; index += 1) await Promise.resolve()
  await new Promise((resolve) => globalThis.setTimeout(resolve, 10))
}

/**
 * Waits for an asynchronous condition rather than a fixed number of turns:
 * under a loaded parallel test run, a fixed settle count is a race.
 */
async function settleUntil(condition: () => Promise<boolean>, attempts = 200): Promise<void> {
  for (let index = 0; index < attempts; index += 1) {
    if (await condition()) return
    await settle(5)
  }
}

describe('digest-continuous relay recovery', () => {
  it('replays an equal-timestamp handoff inclusively, folds once, and closes only at replacement EOSE', async () => {
    const signer = new TestSigner(51)
    const checkpoint = buildCheckpointEvent(signer, { taskId: 'task-recovery', title: 'before', createdAt: 90 })
    const candidates = [
      buildOperationEvent(signer, { taskId: 'task-recovery', createdAt: 100, op: 'field/set', field: 'title', value: 'first' }),
      buildOperationEvent(new TestSigner(52), { taskId: 'task-recovery', createdAt: 100, op: 'field/set', field: 'title', value: 'missed' }),
    ].sort((left, right) => left.id.localeCompare(right.id))
    const first = candidates[0]!
    const missed = candidates[1]!
    const fleet = fakeRelayFleet([{ url: 'wss://relay.a', script: { events: [first] } }])
    const relay = fleet.relays.get('wss://relay.a')!
    const timers = new Map<number, () => void>()
    let timerId = 0
    let now = 1_000
    const db = await openManifestDatabase(`relay-recovery-${crypto.randomUUID()}`)
    await putRawEvent(db, checkpoint, relay.url, now)
    await projectCheckpoint(db, checkpoint)
    const session = new IngestSession({
      db, relays: [relay.url], socketFactory: fleet.factory, now: () => now,
      random: () => 0.5, authorizeOperation: allowSignedOperation,
      setTimeoutFn: (handler) => { timerId += 1; timers.set(timerId, handler); return timerId },
      clearTimeoutFn: (handle) => { timers.delete(handle as number) },
    })
    session.connect()
    const set = materializedOperationFilters(REPOSITORY, {})
    await session.run(set, REPOSITORY)
    const before = await getCoverage(db, relay.url, set.digest)
    expect(before).toMatchObject({ filterDigest: set.digest, highWaterCreatedAt: 100, highWaterEventId: first.id, openGaps: [] })
    const firstEOSE = before!.eoseAt

    now = 2_000
    relay.script = { events: [first, missed] }
    relay.disconnect()
    await settle()
    const disconnected = await getCoverage(db, relay.url, set.digest)
    expect(disconnected).toMatchObject({ filterDigest: set.digest, highWaterCreatedAt: 100, highWaterEventId: first.id, eoseAt: firstEOSE })
    expect(disconnected!.openGaps).toContain('relay-disconnected')
    expect((await session.freshnessFor(set, REPOSITORY)).coverage).toBe('bounded_incomplete')
    expect(session.relayPool.healthSnapshot()[0]).toMatchObject({ phase: 'backing-off', attempt: 1, nextAttemptAt: 2_500 })

    now = 3_000
    expect(timers.size).toBe(1)
    ;[...timers.values()][0]!()
    await settleUntil(async () => {
      const candidate = await getCoverage(db, relay.url, set.digest)
      return candidate?.openGaps.length === 0 && candidate.highWaterEventId === missed.id
    })
    const recovered = await getCoverage(db, relay.url, set.digest)
    expect(recovered).toMatchObject({ filterDigest: set.digest, highWaterCreatedAt: 100, highWaterEventId: missed.id, openGaps: [] })
    expect(recovered!.eoseAt).toBe(3_000)
    expect(await db.count('raw_events')).toBe(3)
    expect(await db.count('coverage')).toBe(1)
    expect((await session.freshnessFor(set, REPOSITORY)).coverage).toBe('complete')
    expect(session.relayPool.healthSnapshot()[0]).toMatchObject({ phase: 'subscribed', attempt: 0 })

    const requests = relay.requests.filter(([id]) => id?.startsWith('operations-') === true)
    expect(requests).toHaveLength(2)
    expect(requests[0]![0]).toContain(set.digest.slice(0, 12))
    expect(requests[1]![0]).toContain(set.digest.slice(0, 12))
    const resumedFilters = JSON.parse(requests[1]![1]!) as Array<{ since?: number }>
    expect(resumedFilters.every((filter) => filter.since === 100)).toBe(true)
    session.close()
    db.close()
  })

  it('restores the inclusive cursor after a Worker restart without changing its digest', async () => {
    const signer = new TestSigner(71)
    const event = buildOperationEvent(signer, { taskId: 'task-restart', createdAt: 200, op: 'field/set', field: 'title', value: 'retained' })
    const checkpoint = buildCheckpointEvent(signer, { taskId: 'task-restart', createdAt: 190 })
    const databaseName = `relay-restart-${crypto.randomUUID()}`
    const set = materializedOperationFilters(REPOSITORY, {})
    const firstFleet = fakeRelayFleet([{ url: 'wss://relay.a', script: { events: [event] } }])
    let db = await openManifestDatabase(databaseName)
    await putRawEvent(db, checkpoint, 'wss://relay.a', 1)
    await projectCheckpoint(db, checkpoint)
    let session = new IngestSession({ db, relays: ['wss://relay.a'], socketFactory: firstFleet.factory, authorizeOperation: allowSignedOperation })
    session.connect()
    await session.run(set, REPOSITORY)
    session.close()
    db.close()

    const secondFleet = fakeRelayFleet([{ url: 'wss://relay.a', script: { events: [event], duplicateEvents: 2 } }])
    db = await openManifestDatabase(databaseName)
    session = new IngestSession({ db, relays: ['wss://relay.a'], socketFactory: secondFleet.factory, authorizeOperation: allowSignedOperation })
    session.connect()
    await session.run(set, REPOSITORY)
    const request = secondFleet.relays.get('wss://relay.a')!.requests.find(([id]) => id?.startsWith('operations-') === true)!
    expect(request[0]).toContain(set.digest.slice(0, 12))
    expect(JSON.parse(request[1]!)[0].since).toBe(200)
    expect(await db.count('raw_events')).toBe(2)
    expect((await getCoverage(db, 'wss://relay.a', set.digest))?.filterDigest).toBe(set.digest)
    // Let any in-flight EOSE completion finish before the database closes:
    // closing under it raises an InvalidStateError from another test's report.
    await settle()
    session.close()
    db.close()
  })
})
