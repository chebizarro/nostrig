import 'fake-indexeddb/auto'
import { describe, expect, it } from 'vitest'
import { WorkerCore } from './core'
import { nextRequestId, type PresencePreparedResponse, type PresencePublishedResponse, type PresenceSnapshotResponse, type StorageResponse } from './messages'
import { TestSigner, fakeRelayFleet } from '../test/relay-fixtures'
import { buildDValue, taskCheckpointDValue } from '../domain/protocol/coordinates'
import { frontierDigest } from '../domain/protocol/validate'
import { unsignedPresence } from '../domain/protocol/presence'

let database = 0

describe('worker presence boundary', () => {
  it('routes verified kind-20900 events only to memory and never IndexedDB', async () => {
    database += 1
    const owner = new TestSigner(61)
    const repository = `30617:${owner.pubkey}:manifest/repo`
    const policy = `30910:${owner.pubkey}:${buildDValue('policy', repository, 'current')}`
    const policyEvent = owner.sign({
      kind: 30910, created_at: 90,
      tags: [['s', 'manifest.collaboration-entity.v1'], ['d', buildDValue('policy', repository, 'current')], ['t', 'manifest:policy'], ['a', repository]],
      content: JSON.stringify({ schema: 'manifest.collaboration-entity.v1', type: 'policy', scope: repository, id: 'current', data: { schema: 'manifest.repository-policy.v1' } }),
    })
    const checkpoint = owner.sign({
      kind: 30911, created_at: 90,
      tags: [['s', 'manifest.task-checkpoint.v3'], ['d', taskCheckpointDValue(repository, 'task-1')], ['t', 'manifest:task-checkpoint'], ['a', repository], ['a', policy], ['status', 'open'], ['status-category', 'unstarted']],
      content: JSON.stringify({ schema: 'manifest.task-checkpoint.v3', repository, policy, policy_event_id: policyEvent.id, protocol_version: '3', materializer_version: 'work-item-1', frontier: [], frontier_digest: frontierDigest([]), compatibility_revision: 'd'.repeat(64), task: { id: 'task-1', title: 'Task', status: 'open', status_category: 'unstarted', repository } }),
    })
    const presence = owner.sign(unsignedPresence({ schema: 'manifest.presence.v1', op: 'viewing', scope: repository, target: 'task-1', recipients: [owner.pubkey], expires_at: 175 }, 100))
    const { factory } = fakeRelayFleet([{ url: 'wss://relay.a', script: { eventsByStream: { checkpoints: [checkpoint], entities: [policyEvent], presence: [presence] } } }])
    const worker = new WorkerCore({ socketFactory: factory, databaseName: `presence-worker-${database}`, now: () => 100_000, eoseTimeoutMs: 20 })
    const configure = () => worker.handle({ type: 'configure', requestId: nextRequestId(), repository, relays: ['wss://relay.a'], recipient: owner.pubkey })
    await configure()
    await worker.handle({ type: 'sync', requestId: nextRequestId() })
    const before = await worker.handle({ type: 'storage', requestId: nextRequestId(), action: 'diagnostics' }) as StorageResponse
    await configure()
    await new Promise((resolve) => setTimeout(resolve, 25))
    const snapshot = await worker.handle({ type: 'presence-snapshot', requestId: nextRequestId(), taskId: 'task-1' }) as PresenceSnapshotResponse
    const prepared = await worker.handle({ type: 'prepare-presence', requestId: nextRequestId(), operation: 'typing', target: 'task-1' }) as PresencePreparedResponse
    const published = await worker.handle({ type: 'publish-presence', requestId: nextRequestId(), event: owner.sign(prepared.unsignedEvent), authorityEventIds: prepared.authorityEventIds }) as PresencePublishedResponse
    const after = await worker.handle({ type: 'storage', requestId: nextRequestId(), action: 'diagnostics' }) as StorageResponse
    expect(snapshot.snapshot.people).toEqual([expect.objectContaining({ rootPubkey: owner.pubkey, operation: 'viewing' })])
    expect(published).toMatchObject({ type: 'presence-published', relaysAsked: ['wss://relay.a'] })
    expect(after.diagnostics).toEqual(before.diagnostics)
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })
})
