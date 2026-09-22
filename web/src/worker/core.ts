import { SEMANTIC_CORE_VERSION } from '../domain/version'
import { IngestSession } from '../domain/ingest/pipeline'
import { bootstrapRepository } from '../domain/ingest/discovery'
import {
  DATABASE_VERSION,
  DISPOSABLE_STORES,
  PROJECTION_VERSION,
  openManifestDatabase,
  type ManifestDatabase,
} from '../domain/store/schema'
import { projectionsAreStale, rebuildProjections, unresolvedOperationAuthorization } from '../domain/store/repository'
import { assembleTaskWorkspace } from '../domain/store/task-workspace'
import { assembleSavedViewBoard, assembleWorkflowBoard } from '../domain/store/boards'
import { assembleDashboardRender, buildDashboards } from '../domain/store/dashboards'
import { assembleRoadmap } from '../domain/store/roadmap'
import { assembleTriageCorpus, assembleTriageQueue } from '../domain/store/intake'
import { assembleCustomerDirectory } from '../domain/store/customers'
import { assembleAdminSnapshot } from '../domain/store/admin'
import { checkpointFilters, materializedOperationFilters } from '../domain/relay/filter-plan'
import { newFilterSet } from '../domain/nostr/filter'
import { KIND_PRESENCE } from '../domain/protocol/coordinates'
import { verifyEventIdentity } from '../domain/nostr/verify'
import { PresenceRegistry } from '../domain/relay/presence-registry'
import { deriveGuestVisibility, guestCanReadProject, guestCanReadTask, guestTaskIDs, guestVisibleTasks } from '../domain/store/guest-visibility'
import { derivePresenceRecipients, type PresenceVisibilityEvidence } from '../domain/identity/presence-authority'
import { presenceDisplayDecision, unsignedPresence, validatePresenceEvent } from '../domain/protocol/presence'
import { resolveRelaySet, type RelayEnvironment } from '../domain/relay/relays'
import { assertRepositoryCoordinate, coordinateParts } from '../domain/protocol/coordinates'
import { webSocketFactory, type RelaySocketFactory } from '../domain/relay/socket'
import type { FreshnessEvidence } from '../domain/store/evidence'
import type { NostrEvent } from '../domain/wire/nostr-event'
import type { OperationAuthorizationResolver } from '../domain/materializer'
import {
  buildBoard,
  buildCycles,
  buildProjects,
  findRepositoryWorkflow,
  sortSummaries,
  toDetail,
  toSummary,
} from '../domain/store/selectors'
import type {
  BoardModel,
  InboxEntry,
  QueryName,
  QueueEntrySummary,
  TaskSummary,
  WorkerRequest,
  WorkerResponse,
  RelayHealthPush,
} from './messages'

/**
 * The semantic core, separated from the Worker plumbing.
 *
 * Keeping the request handling here rather than inside `onmessage` is what lets
 * the whole ingestion and evidence story be tested against a scripted relay
 * fleet and a fake IndexedDB, deterministically, instead of only against a
 * browser and a live network.
 */
export interface WorkerCoreDependencies {
  readonly socketFactory?: RelaySocketFactory
  readonly databaseName?: string
  readonly now?: () => number
  readonly eoseTimeoutMs?: number
  readonly online?: () => boolean
  readonly authorizeOperation?: OperationAuthorizationResolver
  readonly relayEnvironment?: RelayEnvironment
  readonly random?: () => number
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
  readonly onPush?: (push: RelayHealthPush) => void
}

interface Configured {
  readonly repository: string
  readonly relays: readonly string[]
  readonly recipient: string | null
  readonly socketOwner: boolean
  readonly db: ManifestDatabase
  readonly session: IngestSession
  readonly presence: PresenceRegistry
  readonly controller: AbortController
  presenceSubscription: string | null
  stopPresenceObserver: (() => void) | null
}

export class WorkerCore {
  private readonly deps: WorkerCoreDependencies
  private configured: Configured | null = null
  private configureGeneration = 0

  constructor(deps: WorkerCoreDependencies = {}) {
    this.deps = deps
  }

  private online(): boolean {
    return (this.deps.online ?? (() => true))()
  }

  async handle(request: WorkerRequest): Promise<WorkerResponse> {
    try {
      return await this.dispatch(request)
    } catch (error) {
      return {
        type: 'domain-error',
        requestId: request.requestId,
        code: 'refused',
        message: (error as Error).message,
      }
    }
  }

  private async dispatch(request: WorkerRequest): Promise<WorkerResponse> {
    switch (request.type) {
      case 'configure':
        return this.configure(request)
      case 'sync':
        return this.sync(request)
      case 'rebuild':
        return this.rebuild(request)
      case 'query':
        return this.query(request)
      case 'storage':
        return this.storage(request)
      case 'prepare-presence':
        return this.preparePresence(request)
      case 'publish-presence':
        return this.publishPresence(request)
      case 'presence-snapshot':
        return this.presenceSnapshot(request)
      case 'clear-presence':
        return this.clearPresence(request)
      case 'network-status': {
        const state = this.require()
        state.session.setOnline(state.socketOwner && request.online)
        return { type: 'network-status-result', requestId: request.requestId, online: request.online }
      }
      case 'shutdown': {
        this.closeConfigured()
        this.configured = null
        return {
          type: 'ready',
          requestId: request.requestId,
          semanticVersion: SEMANTIC_CORE_VERSION,
          repository: '',
          relays: [],
          rebuilt: false,
        }
      }
    }
  }

  private async publishRelayHealth(generation: number, session: IngestSession): Promise<void> {
    if (generation !== this.configureGeneration || this.configured?.session !== session) return
    try {
      const health = await session.relayHealth()
      if (generation !== this.configureGeneration || this.configured?.session !== session) return
      this.deps.onPush?.({ type: 'relay-health', health })
    } catch {
      // Reconfiguration can close IndexedDB while an obsolete health render is queued.
    }
  }

  private closeConfigured(): void {
    const state = this.configured
    if (state === null) return
    this.configured = null
    if (state.presenceSubscription !== null) state.session.relayPool.unsubscribe(state.presenceSubscription)
    state.stopPresenceObserver?.()
    state.presence.close()
    state.controller.abort()
    state.session.close()
    state.db.close()
  }

  private require(): Configured {
    if (this.configured === null) {
      throw new Error('the worker has not been configured with a repository yet')
    }
    return this.configured
  }

  private async configure(
    request: Extract<WorkerRequest, { type: 'configure' }>,
  ): Promise<WorkerResponse> {
    const generation = ++this.configureGeneration
    assertRepositoryCoordinate(request.repository)
    const relays = resolveRelaySet(request.relays, {
      environment: this.deps.relayEnvironment ?? 'development-test',
    })
    this.closeConfigured()

    const db = await openManifestDatabase(this.deps.databaseName)
    if (generation !== this.configureGeneration) {
      db.close()
      return { type: 'domain-error', requestId: request.requestId, code: 'superseded', message: 'configuration was superseded' }
    }
    // A projection written under different rules is not evidence about this
    // repository; it is a leftover. Rebuilding from the proven events is
    // cheaper than reasoning about what the old rows meant.
    const operationSet = materializedOperationFilters(request.repository, {})
    const stale = await projectionsAreStale(db)
    if (stale) {
      await rebuildProjections(db, request.recipient, {
        repository: request.repository,
        operationFilterDigest: operationSet.digest,
        relays,
        ...(this.deps.authorizeOperation === undefined
          ? {}
          : { authorizeOperation: this.deps.authorizeOperation }),
      })
    }
    if (generation !== this.configureGeneration) {
      db.close()
      return { type: 'domain-error', requestId: request.requestId, code: 'superseded', message: 'configuration was superseded' }
    }
    const controller = new AbortController()
    let session: IngestSession
    session = new IngestSession({
      db,
      relays,
      socketFactory: this.deps.socketFactory ?? webSocketFactory,
      recipient: request.recipient,
      ...(this.deps.now === undefined ? {} : { now: this.deps.now }),
      stalenessHorizonMs: request.stalenessHorizonMs ?? 5 * 60_000,
      ...(this.deps.eoseTimeoutMs === undefined ? {} : { eoseTimeoutMs: this.deps.eoseTimeoutMs }),
      ...(this.deps.random === undefined ? {} : { random: this.deps.random }),
      ...(this.deps.setTimeoutFn === undefined ? {} : { setTimeoutFn: this.deps.setTimeoutFn }),
      ...(this.deps.clearTimeoutFn === undefined ? {} : { clearTimeoutFn: this.deps.clearTimeoutFn }),
      online: request.socketOwner !== false && this.online(), signal: controller.signal,
      onRelayHealth: () => { void this.publishRelayHealth(generation, session) },
      ...(this.deps.authorizeOperation === undefined
        ? {}
        : { authorizeOperation: this.deps.authorizeOperation }),
    })
    const presence = new PresenceRegistry({ ...(this.deps.now === undefined ? {} : { now: this.deps.now }) })
    const state: Configured = {
      repository: request.repository, relays, recipient: request.recipient, socketOwner: request.socketOwner !== false, db, session, presence, controller,
      presenceSubscription: null, stopPresenceObserver: null,
    }
    this.configured = state
    session.connect()
    if (request.recipient !== null) {
      const set = newFilterSet('presence', [{
        kinds: [KIND_PRESENCE],
        tags: { a: [request.repository], p: [request.recipient], t: ['manifest:presence'] },
        since: Math.floor((this.deps.now ?? Date.now)() / 1000) - 120,
      }])
      state.stopPresenceObserver = session.observe((poolEvent) => {
        if (poolEvent.type === 'event' && poolEvent.digest === set.digest && poolEvent.event.kind === KIND_PRESENCE) {
          void this.acceptPresence(state, poolEvent.event)
        }
      })
      state.presenceSubscription = session.relayPool.subscribe(set, { volatile: true })
    }
    return {
      type: 'ready',
      requestId: request.requestId,
      semanticVersion: SEMANTIC_CORE_VERSION,
      repository: request.repository,
      relays,
      rebuilt: stale,
    }
  }

  private async presenceAuthority(state: Configured, target: string | undefined): Promise<{
    readonly recipients: readonly string[]
    readonly evidenceEventIds: readonly string[]
    readonly visibleTaskIds: readonly string[]
  }> {
    const entityEvidence = await state.session.freshness('entities', this.online())
    const visibleTaskIds: string[] = []
    let taskTeam = ''
    if (target !== undefined && target !== '') {
      const task = await state.db.get('projection_tasks', [state.repository, target])
      if (task === undefined) throw new Error('presence target is not a visible canonical task')
      visibleTaskIds.push(task.taskId)
      taskTeam = task.state.team_id ?? ''
    }
    const entities = await state.db.getAll('projection_entities')
    const owner = coordinateParts(state.repository).author
    const policy = entities.find((row) => row.type === 'policy' && row.scope === state.repository && row.author.toLowerCase() === owner)
    const principals: Array<PresenceVisibilityEvidence['principals'][number]> = []
    if (policy !== undefined) principals.push({ rootPubkey: owner, readable: true, evidenceEventIds: [policy.sourceEventId] })
    const now = Math.floor((this.deps.now ?? Date.now)() / 1000)
    for (const row of entities) {
      if (row.type !== 'role-grant-snapshot') continue
      try {
        const data = JSON.parse(row.data) as Record<string, unknown>
        const repositories = Array.isArray(data['repository_scopes']) ? data['repository_scopes'] : []
        const expiry = data['expires_at']
        if (data['schema'] !== 'manifest.role-grant-snapshot.v1' || data['state'] !== 'active' || !repositories.includes(state.repository) || (typeof expiry === 'number' && expiry <= now)) continue
        if (taskTeam !== '' && data['team'] !== taskTeam) continue
        const principal = data['principal']
        if (typeof principal !== 'string') continue
        principals.push({ rootPubkey: principal, readable: true, evidenceEventIds: [row.sourceEventId] })
      } catch { /* malformed projections are not visibility evidence */ }
    }
    const derived = derivePresenceRecipients({ complete: entityEvidence.coverage === 'complete' && policy !== undefined, principals })
    if (derived.kind === 'refused') throw new Error(`presence authority refused: ${derived.reason}`)
    return { recipients: derived.recipients, evidenceEventIds: derived.evidenceEventIds, visibleTaskIds }
  }

  private async acceptPresence(state: Configured, event: NostrEvent): Promise<void> {
    if (state !== this.configured || !verifyEventIdentity(event).ok) return
    try {
      const body = validatePresenceEvent(event)
      const authority = await this.presenceAuthority(state, body.target)
      if (state !== this.configured) return
      state.presence.ingest(event, {
        receiptAt: Math.floor((this.deps.now ?? Date.now)() / 1000),
        configuredRepository: state.repository,
        readableRoots: authority.recipients,
        visibleTaskIds: authority.visibleTaskIds,
        rootForSigner: (signer) => authority.recipients.includes(signer) ? signer : null,
      })
    } catch { /* unverified, malformed, stale, invisible, or incomplete presence is ignored */ }
  }

  private async preparePresence(request: Extract<WorkerRequest, { type: 'prepare-presence' }>): Promise<WorkerResponse> {
    const state = this.require()
    if (state.recipient === null) throw new Error('connect a signer before sharing presence')
    const target = request.target
    const authority = await this.presenceAuthority(state, target)
    if (!authority.recipients.includes(state.recipient)) throw new Error('the signing root is not currently readable')
    const createdAt = Math.floor((this.deps.now ?? Date.now)() / 1000)
    const ttl = request.operation === 'viewing' ? 75 : request.operation === 'typing' ? 15 : 30
    const event = unsignedPresence({
      schema: 'manifest.presence.v1',
      op: request.operation, scope: state.repository,
      ...(target === undefined || target === '' ? {} : { target }),
      recipients: authority.recipients,
      ...(request.frontier === undefined || request.frontier.length === 0 ? {} : { frontier: request.frontier }),
      expires_at: createdAt + ttl,
    }, createdAt)
    return { type: 'presence-prepared', requestId: request.requestId, unsignedEvent: event, authorityEventIds: authority.evidenceEventIds }
  }

  private async publishPresence(request: Extract<WorkerRequest, { type: 'publish-presence' }>): Promise<WorkerResponse> {
    const state = this.require()
    if (state.recipient === null || request.event.pubkey !== state.recipient) throw new Error('signed presence is for another account')
    const verified = verifyEventIdentity(request.event)
    if (!verified.ok) throw new Error(`signed presence failed verification: ${verified.failure}`)
    const body = validatePresenceEvent(request.event)
    const authority = await this.presenceAuthority(state, body.target)
    if (!sameSet(body.recipients ?? [], authority.recipients) || !sameSet(request.authorityEventIds, authority.evidenceEventIds)) {
      throw new Error('presence authority changed before publication')
    }
    const decision = presenceDisplayDecision(request.event, {
      receiptAt: Math.floor((this.deps.now ?? Date.now)() / 1000), configuredRepository: state.repository,
      readableRoots: authority.recipients, visibleTaskIds: authority.visibleTaskIds,
      rootForSigner: (signer) => authority.recipients.includes(signer) ? signer : null,
    })
    if (body.op !== 'frontier' && !decision.display) throw new Error(`signed presence is not publishable: ${decision.reason}`)
    const relaysAsked = state.session.relayPool.publishToAll(request.event)
    return { type: 'presence-published', requestId: request.requestId, eventId: request.event.id, relaysAsked }
  }

  private async presenceSnapshot(request: Extract<WorkerRequest, { type: 'presence-snapshot' }>): Promise<WorkerResponse> {
    const state = this.require()
    const evidence = await state.session.freshness('entities', this.online())
    return { type: 'presence-snapshot', requestId: request.requestId, snapshot: state.presence.snapshot(state.repository, request.taskId, evidence.coverage !== 'complete') }
  }

  private clearPresence(request: Extract<WorkerRequest, { type: 'clear-presence' }>): WorkerResponse {
    this.require().presence.clear()
    return { type: 'presence-cleared', requestId: request.requestId }
  }

  private async storage(request: Extract<WorkerRequest, { type: 'storage' }>): Promise<WorkerResponse> {
    const state = this.require()
    const diagnostics = async () => ({
      rawEvents: await state.db.count('raw_events'),
      coverage: await state.db.count('coverage'),
      taskProjections: await state.db.count('projection_tasks'),
      entityProjections: await state.db.count('projection_entities'),
      inbox: await state.db.count('inbox'),
      queue: await state.db.count('mutation_queue'),
      databaseVersion: DATABASE_VERSION,
      projectionVersion: PROJECTION_VERSION,
    })
    if (request.action === 'reset') {
      const mode = request.resetMode
      if (mode === undefined) throw new Error('a storage reset mode is required')
      if (mode === 'projections') {
        const tx = state.db.transaction([...DISPOSABLE_STORES], 'readwrite')
        await Promise.all(DISPOSABLE_STORES.map((store) => tx.objectStore(store).clear()))
        await tx.done
        const operationSet = materializedOperationFilters(state.repository, {})
        await rebuildProjections(state.db, state.recipient, {
          repository: state.repository,
          operationFilterDigest: operationSet.digest,
          relays: state.relays,
          ...(this.deps.authorizeOperation === undefined ? {} : { authorizeOperation: this.deps.authorizeOperation }),
        })
      } else {
        const stores = mode === 'all-local-data'
          ? Array.from(state.db.objectStoreNames)
          : ['raw_events', 'coverage', 'projection_tasks', 'projection_entities', 'inbox', 'meta']
        const tx = state.db.transaction(stores as never, 'readwrite')
        await Promise.all(stores.map((store) => tx.objectStore(store as never).clear()))
        await tx.done
      }
      const after = await diagnostics()
      if (mode === 'all-local-data') {
        this.closeConfigured()
        this.configured = null
      }
      return { type: 'storage-result', requestId: request.requestId, action: request.action, resetMode: mode, diagnostics: after }
    }
    if (request.action === 'export') {
      const [rawEvents, coverage, taskProjections, entityProjections, inbox, queue] = await Promise.all([
        state.db.getAll('raw_events'), state.db.getAll('coverage'), state.db.getAll('projection_tasks'),
        state.db.getAll('projection_entities'), state.db.getAll('inbox'), state.db.getAll('mutation_queue'),
      ])
      const exported = {
        rawEvidence: { rawEvents, coverage },
        disposableProjections: { taskProjections, entityProjections },
        privateDeliveryMetadata: inbox.map(({ sealed: _sealed, ...metadata }) => metadata),
        durableQueue: queue.map((row) => ({ queueId: row.queueId, cliOperation: row.cliOperation, method: row.method, resourceId: row.resourceId, state: row.state, attempts: row.attempts, ambiguous: row.ambiguous, error: row.error, supersededBy: row.supersededBy, rebasedFrom: row.rebasedFrom, createdAt: row.createdAt })),
        redactions: ['sealed delivery bytes', 'signed mutation bytes', 'signer and connect-secret material'],
      }
      return { type: 'storage-result', requestId: request.requestId, action: request.action, diagnostics: await diagnostics(), exported }
    }
    return { type: 'storage-result', requestId: request.requestId, action: request.action, diagnostics: await diagnostics() }
  }

  private async sync(request: Extract<WorkerRequest, { type: 'sync' }>): Promise<WorkerResponse> {
    const state = this.require()
    const report = await bootstrapRepository(
      state.session,
      state.db,
      state.repository,
      state.recipient,
    )
    const checkpointSet = checkpointFilters(state.repository, {})
    const operationSet = materializedOperationFilters(state.repository, {})
    return {
      type: 'sync-result',
      requestId: request.requestId,
      checkpoints: await state.session.freshnessFor(checkpointSet, state.repository, this.online()),
      operations: await state.session.freshnessFor(operationSet, state.repository, this.online()),
      entities: await state.session.freshness('entities', this.online()),
      privateNotifications:
        report.privateNotifications === null
          ? null
          : await state.session.freshness('private_notifications', this.online()),
      organizations: report.discovery.organizations,
      teams: report.discovery.teams,
      boundedByRoundLimit: report.discovery.boundedByRoundLimit,
    }
  }

  private async rebuild(
    request: Extract<WorkerRequest, { type: 'rebuild' }>,
  ): Promise<WorkerResponse> {
    const state = this.require()
    const operationSet = materializedOperationFilters(state.repository, {})
    await rebuildProjections(state.db, state.recipient, {
      repository: state.repository,
      operationFilterDigest: operationSet.digest,
      relays: state.relays,
      ...(this.deps.authorizeOperation === undefined
        ? {}
        : { authorizeOperation: this.deps.authorizeOperation }),
    })
    return {
      type: 'ready',
      requestId: request.requestId,
      semanticVersion: SEMANTIC_CORE_VERSION,
      repository: state.repository,
      relays: state.relays,
      rebuilt: true,
    }
  }

  private async query(request: Extract<WorkerRequest, { type: 'query' }>): Promise<WorkerResponse> {
    const state = this.require()
    const { payload, evidence } = await this.answer(state, request.query, request.params)
    return {
      type: 'query-result',
      requestId: request.requestId,
      query: request.query,
      payload,
      coverage: evidence.coverage,
      evidence,
    }
  }

  private async answer(
    state: Configured,
    query: QueryName,
    params: Readonly<Record<string, string>> | undefined,
  ): Promise<{ payload: unknown; evidence: FreshnessEvidence }> {
    const online = this.online()
    const checkpointSet = checkpointFilters(state.repository, {})
    const operationSet = materializedOperationFilters(state.repository, {})
    const checkpointEvidence = () => state.session.freshnessFor(checkpointSet, state.repository, online)
    const operationEvidence = () => state.session.freshnessFor(operationSet, state.repository, online)
    const entityEvidence = () => state.session.freshness('entities', online)
    const grantEvidence = await entityEvidence()
    const guest = deriveGuestVisibility(
      await state.db.getAll('projection_entities'), state.repository, state.recipient,
      Math.floor((this.deps.now ?? Date.now)() / 1000), grantEvidence.coverage === 'complete',
      await state.db.getAll('raw_events'),
    )
    const visibleSummary = (task: TaskSummary, method: string): boolean => guestCanReadTask(guest, method, task.taskId)
    const visibleSummaries = async (operations: FreshnessEvidence, method = 'task/list'): Promise<TaskSummary[]> => guestVisibleTasks(await this.summaries(state, operations), guest, method)
    const visibleBoard = (board: BoardModel | null, method: string): BoardModel | null => {
      if (board === null || guest === null) return board
      const tasks = board.tasks.filter((task) => visibleSummary(task, method))
      const ids = new Set(tasks.map((task) => task.taskId))
      return { ...board, tasks, unknownTaskIds: board.unknownTaskIds.filter((id) => ids.has(id)), count: { ...board.count, value: tasks.length }, columns: board.columns.map((column) => {
        const taskIds = column.taskIds.filter((id) => ids.has(id))
        return { ...column, taskIds, count: { ...column.count, value: taskIds.length } }
      }) }
    }

    switch (query) {
      case 'tasks': {
        const operations = await operationEvidence()
        return {
          payload: await visibleSummaries(operations),
          evidence: weaker(await checkpointEvidence(), operations, await entityEvidence()),
        }
      }

      case 'task-workspace': {
        const taskId = params?.['taskId'] ?? ''
        const operations = await operationEvidence()
        if (guest !== null) {
          const projection = await state.db.get('projection_tasks', [state.repository, taskId])
          if (projection === undefined || !visibleSummary(toSummary(projection, operations), 'task/get')) return { payload: null, evidence: weaker(await checkpointEvidence(), operations, grantEvidence) }
        }
        const evidence = weaker(await checkpointEvidence(), operations, grantEvidence)
        return {
          payload: await assembleTaskWorkspace(
            state.db,
            state.repository,
            taskId,
            evidence,
            this.deps.authorizeOperation ?? unresolvedOperationAuthorization,
          ),
          evidence,
        }
      }

      case 'task': {
        const taskId = params?.['taskId'] ?? ''
        const projection = await state.db.get('projection_tasks', [state.repository, taskId])
        if (projection === undefined) {
          // A task this client has never observed is reported as unobserved,
          // not as absent. Those are different claims, and only one of them is
          // true.
          return {
            payload: null,
            evidence: weaker(await checkpointEvidence(), await operationEvidence(), await entityEvidence()),
          }
        }
        const operations = await operationEvidence()
        if (!visibleSummary(toSummary(projection, operations), 'task/get')) return { payload: null, evidence: weaker(await checkpointEvidence(), operations, grantEvidence) }
        return {
          payload: toDetail(projection, operations),
          evidence: weaker(await checkpointEvidence(), operations, await entityEvidence()),
        }
      }

      case 'workflow-board': {
        const operations = await operationEvidence()
        const evidence = weaker(await checkpointEvidence(), operations, await entityEvidence())
        return {
          payload: visibleBoard(await assembleWorkflowBoard(state.db, state.repository, evidence, guestTaskIDs(guest, 'task/list')), 'task/list'),
          evidence,
        }
      }

      case 'saved-view-board': {
        const operations = await operationEvidence()
        const evidence = weaker(await checkpointEvidence(), operations, await entityEvidence())
        return {
          payload: visibleBoard(await assembleSavedViewBoard(
            state.db,
            state.repository,
            params?.['viewId'] ?? '',
            evidence,
            Math.floor((this.deps.now ?? Date.now)() / 1000),
            guestTaskIDs(guest, 'task/list'),
          ), 'task/list'),
          evidence,
        }
      }

      case 'board': {
        const operations = await operationEvidence()
        const tasks = await visibleSummaries(operations)
        const entities = await state.db.getAll('projection_entities')
        const board = buildBoard(tasks, findRepositoryWorkflow(entities, state.repository))
        // The board depends on both streams: the tasks and the signed workflow
        // configuration that orders them. Its verdict must be the weaker of the
        // two, or a missing configuration would be invisible.
        return {
          payload: board,
          evidence: weaker(await checkpointEvidence(), operations, await entityEvidence()),
        }
      }

      case 'admin-snapshot': {
        const evidence = await entityEvidence()
        return {
          payload: await assembleAdminSnapshot(
            state.db,
            state.repository,
            state.recipient,
            evidence,
            Math.floor((this.deps.now ?? Date.now)() / 1000),
          ),
          evidence,
        }
      }

      case 'triage':
      case 'intake-detail': {
        const evidence = await entityEvidence()
        const queue = await assembleTriageQueue(state.db, state.repository, state.recipient, evidence)
        if (query === 'intake-detail') {
          const coordinate = params?.['intakeId'] ?? ''
          return { payload: queue.rows.find((row) => row.coordinate === coordinate) ?? null, evidence }
        }
        return { payload: queue, evidence }
      }

      case 'customers': {
        const evidence = await entityEvidence()
        if (guest !== null) return { payload: { visible: false, reason: 'guest profile does not admit customer enumeration', count: 0, rows: [], slaTiers: null, slaPolicyEventId: null, requests: [], evaluatedAt: Math.floor((this.deps.now ?? Date.now)() / 1000) }, evidence }
        const corpus = await assembleTriageCorpus(state.db, state.repository, state.recipient, evidence)
        const directory = await assembleCustomerDirectory(
          state.db, state.repository, state.recipient, evidence,
          Math.floor((this.deps.now ?? Date.now)() / 1000),
          corpus.queue, corpus.decisions,
        )
        return { payload: directory, evidence }
      }

      case 'roadmap': {
        const operations = await operationEvidence()
        const evidence = weaker(await entityEvidence(), await checkpointEvidence(), operations)
        if (guest !== null) return { payload: { rows: [], rollups: [], unscheduled_task_ids: [], complete: evidence.coverage === 'complete' }, evidence }
        return { payload: await assembleRoadmap(state.db, state.repository, evidence), evidence }
      }

      case 'projects': {
        const operations = await operationEvidence()
        const tasks = await visibleSummaries(operations)
        const entities = await state.db.getAll('projection_entities')
        return {
          payload: buildProjects(entities, tasks).filter((project) => guestCanReadProject(guest, 'project/list', project.coordinate)),
          evidence: weaker(await entityEvidence(), await checkpointEvidence(), operations),
        }
      }

      case 'cycles': {
        const operations = await operationEvidence()
        if (guest !== null) return { payload: [], evidence: weaker(await entityEvidence(), await checkpointEvidence(), operations) }
        const tasks = await visibleSummaries(operations)
        const entities = await state.db.getAll('projection_entities')
        return {
          payload: buildCycles(entities, tasks),
          evidence: weaker(await entityEvidence(), await checkpointEvidence(), operations),
        }
      }

      case 'dashboards': {
        if (guest !== null) return { payload: [], evidence: await entityEvidence() }
        const entities = await state.db.getAll('projection_entities')
        return {
          payload: buildDashboards(entities),
          evidence: await entityEvidence(),
        }
      }

      case 'dashboard-render': {
        if (guest !== null) return { payload: null, evidence: await entityEvidence() }
        // Every widget of one dashboard derives inside this single call over
        // one store generation: one qualified frontier for the whole render.
        const operations = await operationEvidence()
        const evidence = weaker(await checkpointEvidence(), operations, await entityEvidence())
        const windowFrom = Number(params?.['windowFrom'] ?? '0')
        const windowTo = Number(params?.['windowTo'] ?? '0')
        return {
          payload: await assembleDashboardRender(state.db, state.repository, params?.['dashboard'] ?? '', evidence, {
            ...(Number.isFinite(windowFrom) && windowFrom > 0 ? { windowFrom } : {}),
            ...(Number.isFinite(windowTo) && windowTo > 0 ? { windowTo } : {}),
            evaluatedAt: Math.floor((this.deps.now ?? Date.now)() / 1000),
          }),
          evidence,
        }
      }

      case 'entities': {
        if (guest !== null) return { payload: [], evidence: await entityEvidence() }
        const rows = await state.db.getAll('projection_entities')
        return {
          payload: rows.map((row) => ({
            coordinate: row.coordinate,
            type: row.type,
            scope: row.scope,
            entityId: row.entityId,
            author: row.author,
          })),
          evidence: await entityEvidence(),
        }
      }

      case 'queue': {
        const rows = await state.db.getAll('mutation_queue')
        const payload: QueueEntrySummary[] = rows
          .sort((left, right) => left.createdAt - right.createdAt)
          .map((row) => ({
            queueId: row.queueId,
            cliOperation: row.cliOperation,
            method: row.method,
            resourceId: row.resourceId,
            state: row.state,
            attempts: row.attempts,
            ambiguous: row.ambiguous,
            error: row.error,
            supersededBy: row.supersededBy,
            rebasedFrom: row.rebasedFrom,
            createdAt: row.createdAt,
            ...(row.presentation === undefined ? {} : { presentation: row.presentation }),
          }))
        return { payload, evidence: await checkpointEvidence() }
      }

      case 'inbox': {
        const rows = await state.db.getAllFromIndex('inbox', 'by-created_at')
        const payload: InboxEntry[] = rows
          .map((row) => ({
            idempotencyKey: row.idempotencyKey,
            source: row.source,
            createdAt: row.createdAt,
            opened: row.opened,
          }))
          .reverse()
        return {
          payload,
          evidence: await state.session.freshness('private_notifications', online),
        }
      }

      case 'freshness':
        return {
          payload: {
            checkpoints: await checkpointEvidence(),
            operations: await operationEvidence(),
            entities: await entityEvidence(),
            privateNotifications: await state.session.freshness('private_notifications', online),
          },
          evidence: await checkpointEvidence(),
        }
    }
  }

  private async summaries(
    state: Configured,
    operations?: FreshnessEvidence,
  ): Promise<TaskSummary[]> {
    const rows = await state.db.getAllFromIndex('projection_tasks', 'by-repository', state.repository)
    return sortSummaries(rows.map((row) => toSummary(row, operations)))
  }
}

/**
 * The weaker of two verdicts.
 *
 * A view built from two streams can only be as complete as its worse source. A
 * board drawn from complete tasks and an unobserved workflow configuration is
 * not complete, and reporting the better half would hide exactly the gap that
 * changes what the board means.
 */
function sameSet(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && new Set(left).size === left.length && new Set(right).size === right.length && left.every((value) => right.includes(value))
}

function weaker(...evidence: readonly FreshnessEvidence[]): FreshnessEvidence {
  if (evidence.length === 0) throw new Error('at least one evidence source is required')
  const rank = { complete: 2, stale: 1, bounded_incomplete: 0 } as const
  const worst = evidence.reduce((current, candidate) =>
    rank[candidate.coverage] < rank[current.coverage] ? candidate : current,
  )
  return {
    ...worst,
    reasons: [...new Set(evidence.flatMap((item) => item.reasons))].sort(),
    relays: [...new Set(evidence.flatMap((item) => item.relays))].sort(),
    relaysAnswering: [...new Set(evidence.flatMap((item) => item.relaysAnswering))].sort(),
    filterDigests: [...new Set(evidence.flatMap((item) => item.filterDigests))].sort(),
  }
}
