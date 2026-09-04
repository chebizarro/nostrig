import { SEMANTIC_CORE_VERSION } from '../domain/version'
import { IngestSession } from '../domain/ingest/pipeline'
import { bootstrapRepository } from '../domain/ingest/discovery'
import { openManifestDatabase, type ManifestDatabase } from '../domain/store/schema'
import { projectionsAreStale, rebuildProjections } from '../domain/store/repository'
import { resolveRelaySet } from '../domain/relay/relays'
import { assertRepositoryCoordinate } from '../domain/protocol/coordinates'
import { webSocketFactory, type RelaySocketFactory } from '../domain/relay/socket'
import type { FreshnessEvidence } from '../domain/store/evidence'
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
  InboxEntry,
  QueryName,
  QueueEntrySummary,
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
    const checkpointEvidence = () => state.session.freshness('checkpoints', online)
    const entityEvidence = () => state.session.freshness('entities', online)

    switch (query) {
      case 'tasks':
        return { payload: await this.summaries(state), evidence: await checkpointEvidence() }

      case 'task': {
        const taskId = params?.['taskId'] ?? ''
        const projection = await state.db.get('projection_tasks', [state.repository, taskId])
        if (projection === undefined) {
          // A task this client has never observed is reported as unobserved,
          // not as absent. Those are different claims, and only one of them is
          // true.
          return { payload: null, evidence: await checkpointEvidence() }
        }
        return { payload: toDetail(projection), evidence: await checkpointEvidence() }
      }

      case 'board': {
        const tasks = await this.summaries(state)
        const entities = await state.db.getAll('projection_entities')
        const board = buildBoard(tasks, findRepositoryWorkflow(entities, state.repository))
        // The board depends on both streams: the tasks and the signed workflow
        // configuration that orders them. Its verdict must be the weaker of the
        // two, or a missing configuration would be invisible.
        return { payload: board, evidence: weaker(await checkpointEvidence(), await entityEvidence()) }
      }

      case 'projects': {
        const tasks = await this.summaries(state)
        const entities = await state.db.getAll('projection_entities')
        return {
          payload: buildProjects(entities, tasks),
          evidence: weaker(await entityEvidence(), await checkpointEvidence()),
        }
      }

      case 'cycles': {
        const tasks = await this.summaries(state)
        const entities = await state.db.getAll('projection_entities')
        return {
          payload: buildCycles(entities, tasks),
          evidence: weaker(await entityEvidence(), await checkpointEvidence()),
        }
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
            entities: await entityEvidence(),
            privateNotifications: await state.session.freshness('private_notifications', online),
          },
          evidence: await checkpointEvidence(),
        }
    }
  }

  private async summaries(state: Configured): Promise<TaskSummary[]> {
    const rows = await state.db.getAllFromIndex('projection_tasks', 'by-repository', state.repository)
    return sortSummaries(rows.map(toSummary))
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
function weaker(left: FreshnessEvidence, right: FreshnessEvidence): FreshnessEvidence {
  const rank = { complete: 2, stale: 1, bounded_incomplete: 0 } as const
  const worst = rank[left.coverage] <= rank[right.coverage] ? left : right
  const reasons = [...new Set([...left.reasons, ...right.reasons])].sort()
  return {
    ...worst,
    reasons,
    relays: [...new Set([...left.relays, ...right.relays])].sort(),
    relaysAnswering: [...new Set([...left.relaysAnswering, ...right.relaysAnswering])].sort(),
    filterDigests: [...new Set([...left.filterDigests, ...right.filterDigests])].sort(),
  }
}
