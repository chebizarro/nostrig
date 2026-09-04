import { SEMANTIC_CORE_VERSION } from '../domain/version'
import { IngestSession } from '../domain/ingest/pipeline'
import { bootstrapRepository } from '../domain/ingest/discovery'
import { openManifestDatabase, type ManifestDatabase } from '../domain/store/schema'
import { projectionsAreStale, rebuildProjections } from '../domain/store/repository'
import { resolveRelaySet } from '../domain/relay/relays'
import { assertRepositoryCoordinate } from '../domain/protocol/coordinates'
import { webSocketFactory, type RelaySocketFactory } from '../domain/relay/socket'
import type { FreshnessEvidence } from '../domain/store/evidence'
import type {
  QueryName,
  TaskSummary,
  WorkerRequest,
  WorkerResponse,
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
}

interface Configured {
  readonly repository: string
  readonly relays: readonly string[]
  readonly recipient: string | null
  readonly db: ManifestDatabase
  readonly session: IngestSession
}

export class WorkerCore {
  private readonly deps: WorkerCoreDependencies
  private configured: Configured | null = null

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
      case 'shutdown': {
        this.configured?.session.close()
        this.configured?.db.close()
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

  private require(): Configured {
    if (this.configured === null) {
      throw new Error('the worker has not been configured with a repository yet')
    }
    return this.configured
  }

  private async configure(
    request: Extract<WorkerRequest, { type: 'configure' }>,
  ): Promise<WorkerResponse> {
    assertRepositoryCoordinate(request.repository)
    const relays = resolveRelaySet(request.relays, {
      ...(request.allowInsecureRelays === undefined
        ? {}
        : { allowInsecure: request.allowInsecureRelays }),
    })
    this.configured?.session.close()
    this.configured?.db.close()

    const db = await openManifestDatabase(this.deps.databaseName)
    // A projection written under different rules is not evidence about this
    // repository; it is a leftover. Rebuilding from the proven events is
    // cheaper than reasoning about what the old rows meant.
    const stale = await projectionsAreStale(db)
    if (stale) {
      await rebuildProjections(db, request.recipient)
    }
    const session = new IngestSession({
      db,
      relays,
      socketFactory: this.deps.socketFactory ?? webSocketFactory,
      recipient: request.recipient,
      ...(this.deps.now === undefined ? {} : { now: this.deps.now }),
      ...(this.deps.eoseTimeoutMs === undefined ? {} : { eoseTimeoutMs: this.deps.eoseTimeoutMs }),
    })
    session.connect()
    this.configured = { repository: request.repository, relays, recipient: request.recipient, db, session }
    return {
      type: 'ready',
      requestId: request.requestId,
      semanticVersion: SEMANTIC_CORE_VERSION,
      repository: request.repository,
      relays,
      rebuilt: stale,
    }
  }

  private async sync(request: Extract<WorkerRequest, { type: 'sync' }>): Promise<WorkerResponse> {
    const state = this.require()
    const report = await bootstrapRepository(
      state.session,
      state.db,
      state.repository,
      state.recipient,
    )
    return {
      type: 'sync-result',
      requestId: request.requestId,
      checkpoints: await state.session.freshness('checkpoints', this.online()),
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
    await rebuildProjections(state.db, state.recipient)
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
    const { payload, evidence } = await this.answer(state, request.query)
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
  ): Promise<{ payload: unknown; evidence: FreshnessEvidence }> {
    const online = this.online()
    switch (query) {
      case 'tasks': {
        const rows = await state.db.getAllFromIndex(
          'projection_tasks',
          'by-repository',
          state.repository,
        )
        const payload: TaskSummary[] = rows
          .map((row) => ({
            taskId: row.taskId,
            title: row.state.title,
            status: row.status,
            statusCategory: row.statusCategory,
            assignee: row.state.assignee ?? null,
            completeness: row.evidence.completeness,
            completenessReason: row.evidence.reason,
          }))
          .sort((left, right) => (left.taskId < right.taskId ? -1 : 1))
        return { payload, evidence: await state.session.freshness('checkpoints', online) }
      }
      case 'entities': {
        const rows = await state.db.getAll('projection_entities')
        return {
          payload: rows.map((row) => ({
            coordinate: row.coordinate,
            type: row.type,
            scope: row.scope,
            entityId: row.entityId,
            author: row.author,
          })),
          evidence: await state.session.freshness('entities', online),
        }
      }
      case 'inbox': {
        const rows = await state.db.getAllFromIndex('inbox', 'by-created_at')
        return {
          payload: rows.map((row) => ({
            idempotencyKey: row.idempotencyKey,
            source: row.source,
            createdAt: row.createdAt,
            opened: row.opened,
          })),
          evidence: await state.session.freshness('private_notifications', online),
        }
      }
      case 'freshness':
        return {
          payload: {
            checkpoints: await state.session.freshness('checkpoints', online),
            entities: await state.session.freshness('entities', online),
            privateNotifications: await state.session.freshness('private_notifications', online),
          },
          evidence: await state.session.freshness('checkpoints', online),
        }
    }
  }
}
