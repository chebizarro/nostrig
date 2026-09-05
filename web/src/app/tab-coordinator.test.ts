import { describe, expect, it } from 'vitest'
import { TabCoordinator } from './tab-coordinator'
import type { RelayHealthView, TaskPresenceSnapshot } from '../worker/messages'

class Hub {
  readonly channels = new Set<FakeChannel>()
  channel(): FakeChannel { const channel = new FakeChannel(this); this.channels.add(channel); return channel }
}
class FakeChannel {
  private listener: ((event: MessageEvent<never>) => void) | null = null
  constructor(private readonly hub: Hub) {}
  postMessage(message: never): void { for (const channel of this.hub.channels) if (channel !== this) channel.listener?.({ data: message } as MessageEvent<never>) }
  addEventListener(_type: 'message', listener: (event: MessageEvent<never>) => void): void { this.listener = listener }
  removeEventListener(): void { this.listener = null }
  close(): void { this.hub.channels.delete(this) }
}
class Locks {
  held = false
  async request(_name: string, _options: unknown, callback: (lock: unknown | null) => Promise<void>): Promise<void> {
    if (this.held) return callback(null)
    this.held = true
    try { await callback({}) } finally { this.held = false }
  }
}

const health: RelayHealthView[] = [{ relay: 'wss://relay', phase: 'subscribed', attempt: 0, nextAttemptAt: null, lastMessageAt: 1, lastEOSEAt: 1, activeFilterDigests: ['a'], settledFilterDigests: ['a'], openGapCodes: [], lastErrorCode: null }]
const presence: TaskPresenceSnapshot = { taskId: 'task', people: [], observedAt: 1, staleHint: false }

async function flush(): Promise<void> { for (let index = 0; index < 8; index += 1) await Promise.resolve() }

describe('cross-tab relay ownership', () => {
  it('gives one tab leadership and broadcasts health/presence snapshots to followers', async () => {
    const hub = new Hub()
    const locks = new Locks()
    const timers: (() => void)[] = []
    const leaders: boolean[][] = [[], []]
    const followerHealth: RelayHealthView[][] = []
    const followerPresence: TaskPresenceSnapshot[] = []
    const first = new TabCoordinator({ id: 'a', channel: hub.channel() as never, requestLock: locks.request.bind(locks) as never, setTimeoutFn: (handler) => { timers.push(handler); return handler }, clearTimeoutFn: () => undefined })
    const second = new TabCoordinator({ id: 'b', channel: hub.channel() as never, requestLock: locks.request.bind(locks) as never, setTimeoutFn: (handler) => { timers.push(handler); return handler }, clearTimeoutFn: () => undefined })
    first.start({ onLeadership: (value) => leaders[0]!.push(value), onHealth: () => undefined, onPresence: () => undefined })
    await flush()
    second.start({ onLeadership: (value) => leaders[1]!.push(value), onHealth: (value) => followerHealth.push([...value]), onPresence: (value) => followerPresence.push(value) })
    await flush()
    expect(first.isLeader).toBe(true)
    expect(second.isLeader).toBe(false)
    first.broadcastHealth(health)
    first.broadcastPresence(presence)
    expect(followerHealth).toEqual([health])
    expect(followerPresence).toEqual([presence])
    second.broadcastHealth([])
    expect(followerHealth).toEqual([health])

    first.dispose()
    await flush()
    timers.splice(0).forEach((timer) => timer())
    await flush()
    expect(second.isLeader).toBe(true)
    expect(leaders[0]).toEqual([true, false])
    second.dispose()
  })
})
