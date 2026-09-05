import type { RelayHealthView, TaskPresenceSnapshot } from '../worker/messages'

interface ChannelLike {
  postMessage(message: CrossTabMessage): void
  addEventListener(type: 'message', listener: (event: MessageEvent<CrossTabMessage>) => void): void
  removeEventListener(type: 'message', listener: (event: MessageEvent<CrossTabMessage>) => void): void
  close(): void
}

type CrossTabMessage =
  | { readonly type: 'relay-health'; readonly sender: string; readonly health: readonly RelayHealthView[] }
  | { readonly type: 'presence-snapshot'; readonly sender: string; readonly snapshot: TaskPresenceSnapshot }

type LockRequest = (
  name: string,
  options: { readonly ifAvailable: true; readonly mode: 'exclusive' },
  callback: (lock: unknown | null) => Promise<void>,
) => Promise<void>

export interface TabCoordinatorOptions {
  readonly id?: string
  readonly scope?: string
  readonly channel?: ChannelLike | null
  readonly requestLock?: LockRequest | null
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
  readonly retryMs?: number
}

/** One browser-wide socket/publication owner plus a snapshot-only follower path. */
export class TabCoordinator {
  private readonly id: string
  private readonly channel: ChannelLike | null
  private readonly requestLock: LockRequest | null
  private readonly setTimeoutFn: (handler: () => void, ms: number) => unknown
  private readonly clearTimeoutFn: (handle: unknown) => void
  private readonly retryMs: number
  private readonly lockName: string
  private retry: unknown = null
  private release: (() => void) | null = null
  private disposed = false
  private pending = false
  private leader = false
  private onLeadership: (leader: boolean) => void = () => undefined
  private onHealth: (health: readonly RelayHealthView[]) => void = () => undefined
  private onPresence: (snapshot: TaskPresenceSnapshot) => void = () => undefined

  constructor(options: TabCoordinatorOptions = {}) {
    this.id = options.id ?? crypto.randomUUID()
    const scope = options.scope ?? 'global'
    this.lockName = `manifest-relay-sync-leader:${scope}`
    this.channel = options.channel === undefined
      ? (typeof BroadcastChannel === 'undefined' ? null : new BroadcastChannel(`manifest-relay-sync:${scope}`) as ChannelLike)
      : options.channel
    const locks = typeof navigator === 'undefined' ? undefined : navigator.locks
    this.requestLock = options.requestLock === undefined
      ? (locks === undefined ? null : ((async (name, settings, callback) => {
          await (locks.request(name, settings, callback as never) as unknown as Promise<void>)
        }) as LockRequest))
      : options.requestLock
    this.setTimeoutFn = options.setTimeoutFn ?? globalThis.setTimeout
    this.clearTimeoutFn = options.clearTimeoutFn ?? ((handle) => globalThis.clearTimeout(handle as number))
    this.retryMs = options.retryMs ?? 1_000
  }

  start(callbacks: {
    readonly onLeadership: (leader: boolean) => void
    readonly onHealth: (health: readonly RelayHealthView[]) => void
    readonly onPresence: (snapshot: TaskPresenceSnapshot) => void
  }): void {
    this.onLeadership = callbacks.onLeadership
    this.onHealth = callbacks.onHealth
    this.onPresence = callbacks.onPresence
    this.channel?.addEventListener('message', this.receive)
    if (this.requestLock === null) {
      this.becomeLeader(true)
    } else {
      this.attemptLeadership()
    }
  }

  get isLeader(): boolean { return this.leader }

  broadcastHealth(health: readonly RelayHealthView[]): void {
    if (this.leader) this.channel?.postMessage({ type: 'relay-health', sender: this.id, health })
  }

  broadcastPresence(snapshot: TaskPresenceSnapshot): void {
    if (this.leader) this.channel?.postMessage({ type: 'presence-snapshot', sender: this.id, snapshot })
  }

  dispose(): void {
    if (this.disposed) return
    this.disposed = true
    if (this.retry !== null) this.clearTimeoutFn(this.retry)
    this.retry = null
    this.release?.()
    this.release = null
    this.becomeLeader(false)
    this.channel?.removeEventListener('message', this.receive)
    this.channel?.close()
  }

  private readonly receive = (event: MessageEvent<CrossTabMessage>): void => {
    if (event.data.sender === this.id || this.leader) return
    if (event.data.type === 'relay-health') this.onHealth(event.data.health)
    else this.onPresence(event.data.snapshot)
  }

  private becomeLeader(leader: boolean): void {
    if (this.leader === leader) return
    this.leader = leader
    this.onLeadership(leader)
  }

  private attemptLeadership(): void {
    if (this.disposed || this.pending || this.requestLock === null) return
    this.pending = true
    void this.requestLock(this.lockName, { ifAvailable: true, mode: 'exclusive' }, async (lock) => {
      this.pending = false
      if (lock === null || this.disposed) return
      this.becomeLeader(true)
      await new Promise<void>((resolve) => { this.release = resolve })
      this.release = null
      this.becomeLeader(false)
    }).finally(() => {
      this.pending = false
      if (!this.disposed && !this.leader) {
        this.retry = this.setTimeoutFn(() => { this.retry = null; this.attemptLeadership() }, this.retryMs)
      }
    })
  }
}
