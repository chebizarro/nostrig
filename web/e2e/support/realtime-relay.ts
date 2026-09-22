import type { Page } from '@playwright/test'

export const REALTIME_ORIGIN = 'http://127.0.0.1:4173'
export const REALTIME_RELAY = 'wss://relay.invalid'
export const REALTIME_OWNER = 'a'.repeat(64)
export const REALTIME_MEMBER = 'b'.repeat(64)
export const REALTIME_REPOSITORY = `30617:${REALTIME_OWNER}:realtime-e2e`
export const REALTIME_DIGEST = 'f'.repeat(64)
export const REALTIME_CHECKPOINT = 'c'.repeat(64)
/**
 * The compare-and-swap base, deliberately NOT equal to the checkpoint event id.
 *
 * `checkpointEventId` identifies the delivery a view was built from and answers
 * "did the board move under me"; `baseRevision` names the task revision the
 * coordinator's compare-and-swap speaks (nostrig-mdop). Keeping them distinct
 * here is what makes this fixture able to catch them being conflated again.
 */
export const REALTIME_REVISION = '9'.repeat(64)

export type RealtimeSignerMode = 'nip07' | 'nip46'

type ClientName = 'a' | 'b'

/** The relay health register the disconnect/EOSE controls mutate and the specs read. */
export interface RealtimeHealthState {
  relay: string
  phase: string
  attempt: number
  nextAttemptAt: number | null
  lastMessageAt: number
  lastEOSEAt: number
  activeFilterDigests: string[]
  settledFilterDigests: string[]
  openGapCodes: string[]
  lastErrorCode: string | null
}

/** The `window.__realtime` control block, typed so spec assertions against relay state are checked, not `any`. */
export interface RealtimeState {
  repository: string
  relay: string
  digest: string
  checkpoint: string
  signerPubkey: string
  mode: RealtimeSignerMode
  evidence: { coverage: string; relaysAnswering: string[]; reasons: string[]; [key: string]: unknown }
  task: Record<string, unknown>
  queue: unknown[]
  presence: unknown[]
  rejectSigning: boolean
  presencePublishes: number
  foldCount: number
  applied: string[]
  replay: unknown[]
  eoseDelayed: boolean
  socketUrls: string[]
  workers: unknown[]
  health: RealtimeHealthState
}

/**
 * Test-only deterministic relay controls. Production still owns real sockets in
 * the Worker; this seam gives Playwright precise disconnect, EOSE, replay, and
 * ephemeral fan-out controls without introducing an application API.
 */
export class RealtimeRelayControl {
  private readonly pages = new Map<ClientName, Page>()
  readonly deliveries: Array<{ from: ClientName; to: ClientName; recipients: readonly string[]; operation: 'viewing' | 'typing' }> = []

  async install(page: Page, client: ClientName, signerMode: RealtimeSignerMode): Promise<void> {
    this.pages.set(client, page)
    const pubkey = client === 'a' ? REALTIME_OWNER : REALTIME_MEMBER
    await page.addInitScript(({ repository, relay, digest, checkpoint, revision, signerPubkey, mode }) => {
      const completeEvidence = () => ({
        coverage: 'complete', offline: false, reasons: [], relays: [relay], relaysAnswering: [relay],
        filterDigests: [digest], lastSuccessAt: Date.now(), highWaterCreatedAt: 100,
      })
      const task = () => ({
        taskId: 'task-1', displayLabel: 'task-1', aliasStanding: 'canonical', certifiedAlias: null, otherAliases: [],
        title: 'Realtime task', status: 'open', statusCategory: 'unstarted', workflowStateId: 'todo', assignee: null,
        cycleId: null, projectIds: [], updatedAt: 100, completeness: 'complete', completenessReason: 'complete',
        foldSource: 'history', conflictCount: 0, pendingOperationCount: 0,
        // `BoardTask.baseRevision`. `planBoardMove` sends it as `base_event_id`
        // and as `expectedBaseEventId`; without it the move plans `undefined`
        // and the mutation is refused before a ghost is ever rendered.
        baseRevision: revision,
      })
      const state: any = {
        repository, relay, digest, checkpoint, signerPubkey, mode, evidence: completeEvidence(),
        task: task(), queue: [], presence: [], rejectSigning: false, presencePublishes: 0,
        foldCount: 0, applied: [], replay: [], eoseDelayed: false, socketUrls: [], workers: [],
        health: {
          relay, phase: 'subscribed', attempt: 0, nextAttemptAt: null, lastMessageAt: Date.now(), lastEOSEAt: Date.now(),
          activeFilterDigests: [digest], settledFilterDigests: [digest], openGapCodes: [], lastErrorCode: null,
        },
      }
      ;(window as any).__realtime = state
      localStorage.setItem('manifest.web.settings.v2', JSON.stringify({
        repository, coordinator: signerPubkey, relays: [relay], signerMode: 'read-only', staleAfterSeconds: 300,
        theme: 'system', reducedMotion: false, nip46BunkerUrl: null,
      }))

      const board = () => ({
        kind: 'workflow', name: 'Realtime board', sourceRevision: 'e'.repeat(64), tasks: [state.task], unknownTaskIds: [], truncated: false,
        count: { value: 1, qualification: 'proven', reasons: [] }, evidence: state.evidence,
        workflowStates: [
          { id: 'todo', name: 'Todo', category: 'unstarted', disabled: false },
          { id: 'doing', name: 'Doing', category: 'started', disabled: false },
        ],
        columns: [
          { id: 'todo', name: 'Todo', category: 'unstarted', disabled: false, unresolved: false,
            taskIds: state.task.workflowStateId === 'todo' ? ['task-1'] : [], count: { value: state.task.workflowStateId === 'todo' ? 1 : 0, qualification: 'proven', reasons: [] } },
          { id: 'doing', name: 'Doing', category: 'started', disabled: false, unresolved: false,
            taskIds: state.task.workflowStateId === 'doing' ? ['task-1'] : [], count: { value: state.task.workflowStateId === 'doing' ? 1 : 0, qualification: 'proven', reasons: [] } },
        ],
      })
      const workspace = () => ({
        generationId: `${checkpoint}:generation`, checkpointEventId: checkpoint, baseRevision: revision,
        stateInfo: { completeness: 'complete', applied_count: state.foldCount, pending_count: 0, rejected_count: 0 },
        frontier: state.applied, conflicts: [], timeline: [], historyBeforeCheckpointAvailable: true,
        relationships: { parentId: null, projectIds: [], cycleId: null, dependsOn: [], dependencies: [], duplicateOf: null, supersededBy: null },
        evidence: state.evidence, task: { ...state.task, state: {}, frontier: state.applied, frontierDigest: digest,
          compatibilityRevision: revision, sourceEventId: checkpoint, sourceCreatedAt: 100, conflicts: [], pendingOperations: [] },
      })
      const emptyRoadmap = () => ({ rows: [], rollups: [], unscheduled_task_ids: [], complete: true, incomplete_reasons: [] })
      const queryPayload = (query: string) => {
        if (query === 'tasks') return [state.task]
        if (query === 'workflow-board' || query === 'saved-view-board') return board()
        if (query === 'task-workspace') return workspace()
        if (query === 'queue') return state.queue
        if (query === 'roadmap') return emptyRoadmap()
        if (query === 'triage') return { rows: [], count: 0, complete: true, incompleteReasons: [], canTriage: false }
        if (query === 'freshness') return { checkpoints: state.evidence, operations: state.evidence, entities: state.evidence, privateNotifications: state.evidence }
        return []
      }
      class WorkerMock {
        listeners: Array<(event: MessageEvent) => void> = []
        constructor() { state.workers.push(this) }
        addEventListener(_type: string, listener: (event: MessageEvent) => void) { this.listeners.push(listener) }
        postMessage(request: any) {
          let response: any
          if (request.type === 'configure') response = { type: 'ready', requestId: request.requestId, semanticVersion: 'realtime-e2e', repository, relays: [relay], rebuilt: false }
          else if (request.type === 'query') response = { type: 'query-result', requestId: request.requestId, query: request.query, payload: queryPayload(request.query), coverage: state.evidence.coverage, evidence: state.evidence }
          else if (request.type === 'presence-snapshot') response = { type: 'presence-snapshot', requestId: request.requestId, snapshot: { taskId: request.taskId, people: state.presence, observedAt: Date.now(), staleHint: false } }
          else if (request.type === 'prepare-presence') response = { type: 'presence-prepared', requestId: request.requestId, unsignedEvent: { kind: 20900, created_at: Math.floor(Date.now() / 1000), tags: [['a', repository], ['d', request.operation], ['p', signerPubkey], ...(request.target ? [['e', request.target]] : [])], content: '' }, authorityEventIds: ['9'.repeat(64)] }
          else if (request.type === 'publish-presence') { state.presencePublishes += 1; response = { type: 'presence-published', requestId: request.requestId, eventId: request.event.id, relaysAsked: [relay] } }
          else if (request.type === 'clear-presence') { state.presence = []; response = { type: 'presence-cleared', requestId: request.requestId } }
          else if (request.type === 'storage') response = { type: 'storage-result', requestId: request.requestId, action: request.action, diagnostics: { rawEvents: 1, coverage: 1, taskProjections: 1, entityProjections: 0, inbox: 0, queue: state.queue.length, databaseVersion: 2, projectionVersion: 2 }, exported: {} }
          else if (request.type === 'sync') response = { type: 'sync-result', requestId: request.requestId, checkpoints: state.evidence, operations: state.evidence, entities: state.evidence, privateNotifications: state.evidence }
          else response = { type: 'network-status-result', requestId: request.requestId, online: true }
          queueMicrotask(() => this.listeners.forEach((listener) => listener({ data: response } as MessageEvent)))
        }
        terminate() {}
      }
      ;(window as any).Worker = WorkerMock

      const makeSigner = () => ({
        pubkey: signerPubkey,
        async sign(event: any) {
          if (state.rejectSigning) throw new Error('signer refused presence')
          return { ...event, pubkey: signerPubkey, id: `${signerPubkey[0]}`.repeat(64), sig: '7'.repeat(128) }
        },
        async nip44Encrypt(_peer: string, value: string) { return value },
        async nip44Decrypt(_peer: string, value: string) { return value },
        async close() {},
      })
      const signer = makeSigner()
      ;(window as any).nostr = { getPublicKey: async () => signerPubkey, signEvent: signer.sign, nip44: { encrypt: signer.nip44Encrypt, decrypt: signer.nip44Decrypt } }
      ;(window as any).nostrBunker = { connect: async () => signer }

      class SocketMock {
        static OPEN = 1
        readyState = 1
        listeners = new Map<string, Function[]>()
        constructor(url: string) { state.socketUrls.push(url); queueMicrotask(() => this.emit('open', new Event('open'))) }
        addEventListener(type: string, listener: Function) { this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]) }
        send(raw: string) { const message = JSON.parse(raw); if (message[0] === 'EVENT') this.emit('message', new MessageEvent('message', { data: JSON.stringify(['OK', message[1].id, true, 'saved']) })) }
        close() { this.readyState = 3; this.emit('close', new CloseEvent('close')) }
        emit(type: string, event: Event) { for (const listener of this.listeners.get(type) ?? []) listener(event) }
      }
      ;(window as any).WebSocket = SocketMock
    }, { repository: REALTIME_REPOSITORY, relay: REALTIME_RELAY, digest: REALTIME_DIGEST, checkpoint: REALTIME_CHECKPOINT, revision: REALTIME_REVISION, signerPubkey: pubkey, mode: signerMode })
  }

  async forceDisconnect(client: ClientName): Promise<void> {
    await this.page(client).evaluate(() => {
      const state = (window as any).__realtime
      state.evidence = { ...state.evidence, coverage: 'bounded_incomplete', reasons: ['relay-disconnected'], relaysAnswering: [] }
      state.health = { ...state.health, phase: 'backing-off', attempt: 1, nextAttemptAt: Date.now() + 1_000, openGapCodes: ['relay-disconnected'], lastErrorCode: 'relay-disconnected' }
      for (const worker of state.workers) worker.listeners.forEach((listener: Function) => listener({ data: { type: 'relay-health', generation: 1, health: [state.health] } }))
    })
  }

  async reconnectWithDelayedEOSE(client: ClientName): Promise<void> {
    await this.page(client).evaluate(() => {
      const state = (window as any).__realtime
      state.eoseDelayed = true
      state.health = { ...state.health, phase: 'subscribed', nextAttemptAt: null, activeFilterDigests: [state.digest], settledFilterDigests: [], openGapCodes: ['relay-disconnected'] }
      for (const worker of state.workers) worker.listeners.forEach((listener: Function) => listener({ data: { type: 'relay-health', generation: 1, health: [state.health] } }))
    })
  }

  async reorderedReplay(client: ClientName, eventIds: readonly string[]): Promise<void> {
    await this.page(client).evaluate((ids) => { (window as any).__realtime.replay.push(...ids) }, [...eventIds].reverse())
  }

  async releaseEOSE(client: ClientName): Promise<void> {
    await this.page(client).evaluate(() => {
      const state = (window as any).__realtime
      for (const id of state.replay) if (!state.applied.includes(id)) { state.applied.push(id); state.foldCount += 1; state.task = { ...state.task, title: 'Recovered exactly once' } }
      state.eoseDelayed = false
      state.evidence = { ...state.evidence, coverage: 'complete', reasons: [], relaysAnswering: [state.relay], lastSuccessAt: Date.now() }
      state.health = { ...state.health, phase: 'subscribed', attempt: 0, lastEOSEAt: Date.now(), settledFilterDigests: [state.digest], openGapCodes: [], lastErrorCode: null }
      for (const worker of state.workers) worker.listeners.forEach((listener: Function) => listener({ data: { type: 'relay-health', generation: 1, health: [state.health] } }))
    })
  }

  async ephemeralFanOut(from: ClientName, to: ClientName, operation: 'viewing' | 'typing', ttlSeconds: number): Promise<void> {
    const root = await this.page(from).evaluate(() => (window as any).__realtime.signerPubkey) as string
    const recipient = await this.page(to).evaluate(() => (window as any).__realtime.signerPubkey) as string
    this.deliveries.push({ from, to, recipients: [recipient], operation })
    await this.page(to).evaluate(({ rootPubkey, op, ttl }) => {
      const now = Math.floor(Date.now() / 1000)
      ;(window as any).__realtime.presence = [{ rootPubkey, operation: op, createdAt: now, expiresAt: now + ttl, eventId: '8'.repeat(64) }]
    }, { rootPubkey: root, op: operation, ttl: ttlSeconds })
  }

  async expireEphemerals(client: ClientName): Promise<void> {
    await this.page(client).evaluate(() => { (window as any).__realtime.presence = [] })
  }

  async refuseSigning(client: ClientName): Promise<void> {
    await this.page(client).evaluate(() => { (window as any).__realtime.rejectSigning = true })
  }

  async allowSigning(client: ClientName): Promise<void> {
    await this.page(client).evaluate(() => { (window as any).__realtime.rejectSigning = false })
  }

  async acknowledgeBoardMove(client: ClientName, queueId: string): Promise<void> {
    await this.page(client).evaluate((id) => {
      ;(window as any).__realtime.queue = [{
        queueId: id, cliOperation: 'task-update', method: 'task/update', resourceId: 'task-1', state: 'published', attempts: 1,
        ambiguous: false, error: null, supersededBy: null, rebasedFrom: null, createdAt: Date.now(),
        presentation: { kind: 'board-move', subjectId: 'task-1', label: 'Move task-1 to Doing', targetStateId: 'doing', targetStateName: 'Doing' },
      }]
    }, queueId)
  }

  async materializeBoardMove(client: ClientName): Promise<void> {
    await this.page(client).evaluate(() => {
      const state = (window as any).__realtime
      state.task = { ...state.task, workflowStateId: 'doing', status: 'started', statusCategory: 'started' }
      state.queue = state.queue.map((row: any) => ({ ...row, state: 'materialized' }))
    })
  }

  async state(client: ClientName): Promise<RealtimeState> { return this.page(client).evaluate(() => (window as any).__realtime as RealtimeState) }

  private page(client: ClientName): Page {
    const page = this.pages.get(client)
    if (page === undefined) throw new Error(`realtime client ${client} is not installed`)
    return page
  }
}
