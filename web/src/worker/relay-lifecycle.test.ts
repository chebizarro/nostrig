import 'fake-indexeddb/auto'
import { describe, expect, it } from 'vitest'
import { WorkerCore } from './core'
import { nextRequestId, type RelayHealthPush } from './messages'
import { REPOSITORY, TestSigner, fakeRelayFleet } from '../test/relay-fixtures'

async function flush(times = 16): Promise<void> { for (let index = 0; index < times; index += 1) await Promise.resolve(); await new Promise((resolve) => globalThis.setTimeout(resolve, 5)) }

function configure(worker: WorkerCore, relays: readonly string[], recipient: string | null, socketOwner = true) {
  return worker.handle({ type: 'configure', requestId: nextRequestId(), repository: REPOSITORY, relays, recipient, socketOwner })
}

describe('Worker-owned relay lifecycle', () => {
  it('removes old relays, adds new relays, and ignores health from the old generation', async () => {
    const fleet = fakeRelayFleet([
      { url: 'wss://relay.a', script: { events: [] } },
      { url: 'wss://relay.b', script: { events: [] } },
    ])
    const pushes: RelayHealthPush[] = []
    const worker = new WorkerCore({ socketFactory: fleet.factory, databaseName: `relay-plan-${crypto.randomUUID()}`, onPush: (push) => pushes.push(push) })
    await configure(worker, ['wss://relay.a'], null)
    await flush()
    await configure(worker, ['wss://relay.b'], null)
    await flush()
    expect(fleet.relays.get('wss://relay.a')?.connections).toBe(1)
    expect(fleet.relays.get('wss://relay.b')?.connections).toBe(1)
    expect(pushes.at(-1)?.health.map((health) => health.relay)).toEqual(['wss://relay.b'])
    fleet.relays.get('wss://relay.a')?.disconnect('obsolete callback')
    await flush()
    expect(pushes.at(-1)?.health.map((health) => health.relay)).toEqual(['wss://relay.b'])
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('replaces account-qualified presence filters and follower configuration opens no socket', async () => {
    const fleet = fakeRelayFleet([{ url: 'wss://relay.a', script: { events: [] } }])
    const worker = new WorkerCore({ socketFactory: fleet.factory, databaseName: `relay-account-${crypto.randomUUID()}` })
    const first = new TestSigner(61).pubkey
    const second = new TestSigner(62).pubkey
    await configure(worker, ['wss://relay.a'], first)
    await flush()
    await configure(worker, ['wss://relay.a'], second)
    await flush()
    const presenceRequests = fleet.relays.get('wss://relay.a')!.requests.filter(([id]) => id?.startsWith('presence-') === true)
    expect(presenceRequests).toHaveLength(2)
    expect(presenceRequests[0]![1]).toContain(first)
    expect(presenceRequests[1]![1]).toContain(second)
    expect(fleet.relays.get('wss://relay.a')?.connections).toBe(2)
    await configure(worker, ['wss://relay.a'], second, false)
    await flush()
    expect(fleet.relays.get('wss://relay.a')?.connections).toBe(2)
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })
})
