import type { Signer } from '../domain/auth/signer'
import type { TaskPresenceSnapshot } from '../worker/messages'
import type { SemanticCoreClient } from './worker-client'

interface VisibilitySource {
  readonly hidden: boolean
  addEventListener(type: 'visibilitychange', handler: () => void): void
  removeEventListener(type: 'visibilitychange', handler: () => void): void
}

export interface PresenceClientOptions {
  readonly visibility?: VisibilitySource
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
  readonly onSharingDisabled?: (reason: string) => void
}

/** Window-only signing and refresh policy for worker-prepared presence. */
export class PresenceClient {
  private readonly core: SemanticCoreClient
  private signer: Signer
  private readonly options: PresenceClientOptions
  private generation = 0
  private viewingTimer: unknown = null
  private typingTimer: unknown = null
  private taskId: string | null = null
  private typing = false
  private enabled = false

  constructor(core: SemanticCoreClient, signer: Signer, _repository: string, options: PresenceClientOptions = {}) {
    this.core = core
    this.signer = signer
    this.options = options
    this.options.visibility?.addEventListener('visibilitychange', this.visibilityChanged)
  }

  get sharing(): boolean { return this.enabled }

  setSharing(enabled: boolean): void {
    this.enabled = enabled
    this.generation += 1
    this.stopTimers()
    if (enabled && !this.hidden()) this.startRefreshes()
    if (!enabled) void this.clearWorker()
  }

  viewTask(taskId: string | null): void {
    if (this.taskId === taskId) return
    this.generation += 1
    this.taskId = taskId
    this.typing = false
    this.stopTimers()
    if (this.enabled && taskId !== null && !this.hidden()) this.startRefreshes()
  }

  typingStarted(): void {
    if (this.typing || this.taskId === null) return
    this.typing = true
    if (this.enabled && !this.hidden()) {
      void this.publish('typing')
      this.scheduleTyping()
    }
  }

  typingStopped(): void {
    this.typing = false
    if (this.typingTimer !== null) this.clearTimer(this.typingTimer)
    this.typingTimer = null
  }

  /** Account/repository changes cancel in-flight signatures and clear memory. */
  reconfigure(signer: Signer, _repository: string): void {
    this.generation += 1
    this.stopTimers()
    this.signer = signer
    this.taskId = null
    this.typing = false
    this.enabled = false
    void this.clearWorker()
  }

  async snapshot(taskId: string): Promise<TaskPresenceSnapshot | null> {
    const response = await this.core.request((requestId) => ({ type: 'presence-snapshot', requestId, taskId }))
    return response.type === 'presence-snapshot' ? response.snapshot : null
  }

  close(): void {
    this.generation += 1
    this.enabled = false
    this.stopTimers()
    this.options.visibility?.removeEventListener('visibilitychange', this.visibilityChanged)
    void this.clearWorker()
  }

  private readonly visibilityChanged = (): void => {
    this.generation += 1
    this.stopTimers()
    if (this.enabled && !this.hidden()) this.startRefreshes()
  }

  private hidden(): boolean { return this.options.visibility?.hidden === true }
  private setTimer(handler: () => void, ms: number): unknown { return (this.options.setTimeoutFn ?? globalThis.setTimeout)(handler, ms) }
  private clearTimer(handle: unknown): void { ;(this.options.clearTimeoutFn ?? globalThis.clearTimeout)(handle as never) }

  private startRefreshes(): void {
    if (this.taskId === null) return
    void this.publish('viewing')
    this.scheduleViewing()
    if (this.typing) {
      void this.publish('typing')
      this.scheduleTyping()
    }
  }

  private scheduleViewing(): void {
    if (!this.enabled || this.taskId === null || this.hidden()) return
    this.viewingTimer = this.setTimer(() => {
      this.viewingTimer = null
      void this.publish('viewing')
      this.scheduleViewing()
    }, 30_000)
  }

  private scheduleTyping(): void {
    if (!this.enabled || !this.typing || this.taskId === null || this.hidden()) return
    this.typingTimer = this.setTimer(() => {
      this.typingTimer = null
      void this.publish('typing')
      this.scheduleTyping()
    }, 5_000)
  }

  private stopTimers(): void {
    if (this.viewingTimer !== null) this.clearTimer(this.viewingTimer)
    if (this.typingTimer !== null) this.clearTimer(this.typingTimer)
    this.viewingTimer = null
    this.typingTimer = null
  }

  private async publish(operation: 'viewing' | 'typing'): Promise<void> {
    if (!this.enabled || this.taskId === null || this.hidden()) return
    const generation = this.generation
    try {
      const prepared = await this.core.request((requestId) => ({ type: 'prepare-presence', requestId, operation, target: this.taskId ?? undefined }))
      if (prepared.type !== 'presence-prepared' || generation !== this.generation || !this.enabled) return
      const signed = await this.signer.sign(prepared.unsignedEvent)
      if (generation !== this.generation || !this.enabled || this.hidden()) return
      await this.core.request((requestId) => ({ type: 'publish-presence', requestId, event: signed, authorityEventIds: prepared.authorityEventIds }))
    } catch (error) {
      if (generation !== this.generation) return
      this.enabled = false
      this.generation += 1
      this.stopTimers()
      this.options.onSharingDisabled?.(`Presence sharing stopped: ${(error as Error).message}`)
    }
  }

  private async clearWorker(): Promise<void> {
    try { await this.core.request((requestId) => ({ type: 'clear-presence', requestId })) } catch { /* shutdown owns final cleanup */ }
  }
}
