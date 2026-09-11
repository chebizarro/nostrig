import { RelayPool, type PoolEvent, type RelayHealth } from '../relay/pool'
import type { RelaySocketFactory } from '../relay/socket'
import { isUnboundedFilterSet, type FilterSet, type RelayStream } from '../nostr/filter'
import {
  exactQuestionProven,
  newCoverageRecord,
  observeDisconnect,
  observeEose,
  observeEvent,
  observeFailure,
  observeRejection,
  summarizeFreshness,
  type CoverageRecord,
  type FreshnessEvidence,
} from '../store/evidence'
import {
  coverageForStream,
  getCoverage,
  projectCheckpoint,
  projectEntity,
  refoldRepositoryTasks,
  validateMaterializedOperation,
  putCoverage,
  putRawEvent,
  receiveGiftWrap,
} from '../store/repository'
import type { ManifestDatabase } from '../store/schema'
import {
  KIND_COLLABORATION_ENTITY,
  KIND_GIFT_WRAP,
  KIND_OPERATION,
  KIND_TASK_CHECKPOINT,
} from '../protocol/coordinates'
import type { NostrEvent } from '../wire/nostr-event'
import type { OperationAuthorizationResolver } from '../materializer'
import { validateIntakeRequestEvent } from '../protocol/intake-events'
import { validateTriageDecisionEvent } from '../protocol/triage-events'
import { firstTagValue } from '../wire/nostr-event'
import { decodeOperationEnvelope } from '../protocol/operation-envelope'
import { SECURITY_OPERATIONS } from '../relay/filter-plan'

/**
 * Ingestion.
 *
 * The order here is the whole contract and it never varies: verify the
 * signature, validate the structure, persist the raw event, then project. Any
 * other order lets something unverified become indistinguishable from something
 * proven the moment it is read back.
 *
 * The second contract is that a refusal is recorded rather than swallowed. A
 * relay that hands over an event this client cannot accept has told us
 * something about that relay, and the coverage row says so, because the honest
 * consequence of "one answer was wrong" is "I do not know what else is wrong".
 */

export interface IngestOptions {
  readonly db: ManifestDatabase
  readonly relays: readonly string[]
  readonly socketFactory: RelaySocketFactory
  /** The caller's own public key, when a session is authenticated. */
  readonly recipient?: string | null
  readonly now?: () => number
  readonly stalenessHorizonMs?: number
  /** How long to wait for a relay to signal end-of-stored-events. */
  readonly eoseTimeoutMs?: number
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
  readonly random?: () => number
  readonly online?: boolean
  readonly signal?: AbortSignal
  readonly onRelayHealth?: (health: readonly RelayHealth[]) => void
  /** Optional indexed-policy decision provider; absence remains authorization-unresolved. */
  readonly authorizeOperation?: OperationAuthorizationResolver
}

export interface RoundResult {
  readonly digest: string
  readonly stream: RelayStream
  readonly scope: string | null
  readonly accepted: number
  readonly refused: number
  readonly duplicates: number
  readonly relaysAnswering: readonly string[]
  readonly relaysSilent: readonly string[]
}

interface DurableFilter {
  readonly set: FilterSet
  readonly scope: string | null
  readonly subscriptionId: string
}

interface PendingRound {
  readonly set: FilterSet
  readonly scope: string | null
  readonly awaiting: Set<string>
  accepted: number
  refused: number
  duplicates: number
  readonly answered: Set<string>
  resolve: (() => void) | null
  timer: unknown
}

export class IngestSession {
  private readonly options: IngestOptions
  private readonly pool: RelayPool
  private readonly rounds = new Map<string, PendingRound>()
  private readonly durable = new Map<string, DurableFilter>()
  private readonly highWater = new Map<string, { readonly createdAt: number; readonly eventId: string }>()
  private readonly work: Promise<unknown>[] = []
  private readonly downRelays = new Map<string, string>()
  /**
   * One serialization chain per coverage row.
   *
   * Events stream in concurrently, and a coverage record is read, updated, and
   * written back. Without this, two concurrent updates both read the same base
   * row and the second write silently discards the first -- which showed up as
   * a resumption mark that moved backwards and an EOSE that vanished. Coverage
   * is the evidence the whole completeness story rests on, so it is updated
   * strictly one at a time.
   */
  private readonly coverageChains = new Map<string, Promise<void>>()
  /** Extra observers of raw pool traffic, e.g. the mutation publisher. */
  private readonly observers: ((event: PoolEvent) => void)[] = []

  constructor(options: IngestOptions) {
    this.options = options
    this.pool = new RelayPool({
      relays: options.relays,
      socketFactory: options.socketFactory,
      onEvent: (event) => this.handle(event),
      ...(options.setTimeoutFn === undefined ? {} : { setTimeoutFn: options.setTimeoutFn }),
      ...(options.clearTimeoutFn === undefined ? {} : { clearTimeoutFn: options.clearTimeoutFn }),
      ...(options.random === undefined ? {} : { random: options.random }),
      ...(options.now === undefined ? {} : { now: options.now }),
      ...(options.online === undefined ? {} : { online: options.online }),
      ...(options.signal === undefined ? {} : { signal: options.signal }),
      ...(options.onRelayHealth === undefined ? {} : { onHealth: options.onRelayHealth }),
    })
  }

  private now(): number {
    return (this.options.now ?? Date.now)()
  }

  connect(): void {
    this.pool.connect()
  }

  close(): void {
    this.pool.close()
  }

  setOnline(online: boolean): void {
    this.pool.setOnline(online)
  }

  async relayHealth(): Promise<RelayHealth[]> {
    await this.drainCoverage()
    const records = await this.options.db.getAll('coverage')
    return this.pool.healthSnapshot().map((health) => {
      const active = new Set(health.activeFilterDigests)
      const gaps = records
        .filter((record) => record.relay === health.relay && active.has(record.filterDigest))
        .flatMap((record) => record.openGaps)
      return { ...health, openGapCodes: [...new Set([...health.openGapCodes, ...gaps])].sort() }
    })
  }

  /**
   * Runs one filter set to completion, where "completion" means every relay
   * either answered EOSE or ran out of time. A relay that timed out is recorded
   * as an open `no-eose` gap rather than treated as having nothing to say.
   */
  async run(set: FilterSet, scope: string | null): Promise<RoundResult> {
    const round: PendingRound = {
      set,
      scope,
      awaiting: new Set(this.pool.relays),
      accepted: 0,
      refused: 0,
      duplicates: 0,
      answered: new Set<string>(),
      resolve: null,
      timer: null,
    }
    this.rounds.set(set.digest, round)
    const previous = this.durable.get(set.digest)
    if (previous !== undefined) this.pool.unsubscribe(previous.subscriptionId)
    for (const relay of this.pool.relays) {
      const existing = await getCoverage(this.options.db, relay, set.digest)
      if (existing === undefined) {
        await putCoverage(this.options.db, newCoverageRecord(relay, set.digest, set.stream, scope))
      } else if (existing.highWaterCreatedAt !== null && existing.highWaterEventId !== null) {
        this.highWater.set(`${relay}\u0000${set.digest}`, { createdAt: existing.highWaterCreatedAt, eventId: existing.highWaterEventId })
      }
    }
    const subscriptionId = this.pool.subscribe(set, {
      wireSetForRelay: (relay, logical) => this.resumeSet(relay, logical),
    })
    this.durable.set(set.digest, { set, scope, subscriptionId })

    await new Promise<void>((resolve) => {
      round.resolve = resolve
      const timeout = this.options.eoseTimeoutMs ?? 10_000
      round.timer = (this.options.setTimeoutFn ?? globalThis.setTimeout)(() => {
        round.timer = null
        this.settle(set.digest)
      }, timeout)
      if (round.awaiting.size === 0) {
        this.settle(set.digest)
      }
    })

    // The subscription remains active after its first EOSE. Reconnect is a
    // continuation of this exact digest, not a new polling round.
    // Every persistence task queued while events streamed in must land before
    // this round reports what it observed; otherwise a caller could read a
    // projection that is still being written.
    await Promise.all(this.work.splice(0, this.work.length))
    await this.drainCoverage()
    this.rounds.delete(set.digest)

    // Silence is measured against the relays that actually answered, not
    // against whatever is left waiting. A relay that vanished stopped holding
    // the round open, but it did not answer, and recording it as though it had
    // nothing to say is exactly the false completeness this design refuses.
    const silent = this.pool.relays.filter((relay) => !round.answered.has(relay)).sort()
    for (const relay of silent) {
      const reason = this.downRelays.get(relay)
      await this.updateCoverage(relay, set, scope, (record) =>
        reason === undefined
          ? observeFailure(record, this.now(), 'no-eose', 'relay did not signal end of stored events')
          : observeDisconnect(record, this.now(), reason),
      )
    }
    await this.drainCoverage()

    if (set.stream === 'operations' && scope !== null) {
      const records = await coverageForStream(this.options.db, 'operations')
      const proven =
        isUnboundedFilterSet(set) &&
        exactQuestionProven(records, this.pool.relays, set.digest, scope)
      await refoldRepositoryTasks(
        this.options.db,
        scope,
        set.digest,
        proven,
        this.options.authorizeOperation,
      )
    }

    return {
      digest: set.digest,
      stream: set.stream,
      scope,
      accepted: round.accepted,
      refused: round.refused,
      duplicates: round.duplicates,
      relaysAnswering: [...round.answered].sort(),
      relaysSilent: silent,
    }
  }

  private settle(digest: string): void {
    const round = this.rounds.get(digest)
    if (round === undefined || round.resolve === null) {
      return
    }
    if (round.timer !== null) {
      ;(this.options.clearTimeoutFn ?? globalThis.clearTimeout)(round.timer as never)
      round.timer = null
    }
    const resolve = round.resolve
    round.resolve = null
    resolve()
  }

  private resumeSet(relay: string, logical: FilterSet): FilterSet {
    const mark = this.highWater.get(`${relay}\u0000${logical.digest}`)
    if (mark === undefined) return logical
    return {
      ...logical,
      // NIP-01 has no tuple cursor. Resume at the equal timestamp and let the
      // existing event-id dedupe/high-water ordering retain every tie exactly once.
      filters: logical.filters.map((filter) => ({
        ...filter,
        since: Math.max(filter.since ?? 0, mark.createdAt),
      })),
    }
  }

  /** Lets another component share this session's single relay connection. */
  observe(observer: (event: PoolEvent) => void): () => void {
    this.observers.push(observer)
    return () => {
      const index = this.observers.indexOf(observer)
      if (index >= 0) {
        this.observers.splice(index, 1)
      }
    }
  }

  get relayPool(): RelayPool {
    return this.pool
  }

  private handle(event: PoolEvent): void {
    for (const observer of this.observers) {
      observer(event)
    }
    switch (event.type) {
      case 'relay-open':
        this.downRelays.delete(event.relay)
        return
      case 'relay-down': {
        this.downRelays.set(event.relay, event.reason)
        for (const active of this.durable.values()) {
          this.work.push(this.updateCoverage(
            event.relay, active.set, active.scope,
            (record) => observeDisconnect(record, this.now(), event.reason),
            false,
          ))
        }
        // A relay that went away has not answered and will not, so it must stop
        // holding a round open: waiting for it would trade an honest gap for an
        // indefinite hang.
        for (const [digest, round] of this.rounds) {
          if (round.awaiting.delete(event.relay) && round.awaiting.size === 0) {
            this.settle(digest)
          }
        }
        return
      }
      case 'malformed': {
        if (event.digest !== undefined) {
          const active = this.durable.get(event.digest)
          if (active !== undefined) {
            const round = this.rounds.get(event.digest)
            if (round !== undefined) round.refused += 1
            this.work.push(this.updateCoverage(event.relay, active.set, active.scope, (record) =>
              observeRejection(record, this.now(), `malformed frame: ${event.reason}`),
            ))
          }
        }
        return
      }
      case 'ok':
        return
      case 'closed': {
        const active = this.durable.get(event.digest)
        if (active === undefined) return
        const round = this.rounds.get(event.digest)
        this.work.push(this.updateCoverage(event.relay, active.set, active.scope, (record) =>
          observeFailure(record, this.now(), 'relay-closed-subscription', event.reason),
        ))
        if (round !== undefined && round.awaiting.delete(event.relay) && round.awaiting.size === 0) this.settle(event.digest)
        return
      }
      case 'eose': {
        const active = this.durable.get(event.digest)
        if (active === undefined) return
        const round = this.rounds.get(event.digest)
        round?.answered.add(event.relay)
        const prior = [...this.work]
        this.work.push(Promise.all(prior).then(() => this.completeEose(event.relay, active)))
        if (round !== undefined && round.awaiting.delete(event.relay) && round.awaiting.size === 0) {
          this.settle(event.digest)
        }
        return
      }
      case 'event': {
        const active = this.durable.get(event.digest)
        if (active === undefined) return
        this.work.push(this.ingest(active, event.relay, event.event, this.rounds.get(event.digest)))
      }
    }
  }

  private async ingest(active: Pick<DurableFilter, 'set' | 'scope'>, relay: string, event: NostrEvent, round?: PendingRound): Promise<void> {
    const at = this.now()
    const outcome = await putRawEvent(this.options.db, event, relay, at)
    if (!outcome.stored && !outcome.duplicate) {
      if (round !== undefined) round.refused += 1
      await this.updateCoverage(relay, active.set, active.scope, (record) =>
        observeRejection(record, at, `event ${event.id}: ${outcome.reason ?? 'refused'}`),
      )
      return
    }
    if (outcome.duplicate) {
      if (round !== undefined) round.duplicates += 1
    }
    // Duplicates still advance the cursor: the relay did answer, and the mark
    // only ever moves forward, so a replay cannot rewind it.
    await this.updateCoverage(relay, active.set, active.scope, (record) => observeEvent(record, event, at))
    const key = `${relay}\u0000${active.set.digest}`
    const previous = this.highWater.get(key)
    if (previous === undefined || event.created_at > previous.createdAt || (event.created_at === previous.createdAt && event.id > previous.eventId)) {
      this.highWater.set(key, { createdAt: event.created_at, eventId: event.id })
    }

    let projection: 'applied' | 'skipped' | 'refused'
    try {
      projection = await this.project(active, event, at)
    } catch (error) {
      if (round !== undefined) round.refused += 1
      await this.updateCoverage(relay, active.set, active.scope, (record) =>
        observeRejection(record, at, `event ${event.id} projection threw: ${(error as Error).message}`),
      )
      return
    }
    if (projection === 'refused') {
      if (round !== undefined) round.refused += 1
      await this.updateCoverage(relay, active.set, active.scope, (record) =>
        observeRejection(record, at, `event ${event.id} failed structural validation`),
      )
      return
    }
    if (!outcome.duplicate) {
      if (round !== undefined) round.accepted += 1
    }
  }

  private async project(
    round: Pick<PendingRound, 'set' | 'scope'>,
    event: NostrEvent,
    at: number,
  ): Promise<'applied' | 'skipped' | 'refused'> {
    if (round.set.stream === 'operations' && event.kind !== KIND_OPERATION) return 'refused'
    switch (event.kind) {
      case KIND_TASK_CHECKPOINT: {
        const outcome = await projectCheckpoint(this.options.db, event)
        if (outcome.applied) return 'applied'
        return outcome.reason === 'superseded by a newer checkpoint revision' ? 'skipped' : 'refused'
      }
      case KIND_COLLABORATION_ENTITY: {
        if (firstTagValue(event, 't') === 'manifest:intake') validateIntakeRequestEvent(event)
        const outcome = await projectEntity(this.options.db, event)
        if (outcome.applied) return 'applied'
        return outcome.reason === 'superseded by a newer entity revision' ? 'skipped' : 'refused'
      }
      case KIND_OPERATION: {
        const topic = firstTagValue(event, 't')
        if (topic === 'manifest:security') {
          const operation = decodeOperationEnvelope(event.content)
          const op = firstTagValue(event, 'o')
          const value = operation.value
          const payload = value !== null && typeof value === 'object' && !Array.isArray(value)
            ? value as Record<string, unknown>
            : null
          if (
            operation.schema !== 'manifest.operation.v1' || operation.domain !== 'security' ||
            operation.op !== op || !SECURITY_OPERATIONS.includes(op as typeof SECURITY_OPERATIONS[number]) ||
            operation.targets?.length !== 1 || operation.targets[0] !== round.scope || payload?.['team'] !== round.scope
          ) return 'refused'
          return 'applied'
        }
        if (topic === 'manifest:triage') {
          validateTriageDecisionEvent(event)
          return 'applied'
        }
        if (round.set.stream !== 'operations' || round.scope === null) return 'skipped'
        return validateMaterializedOperation(event, round.scope).operation === undefined ? 'refused' : 'applied'
      }
      case KIND_GIFT_WRAP: {
        const recipient = this.options.recipient ?? null
        if (recipient === null) {
          return 'skipped'
        }
        const outcome = await receiveGiftWrap(this.options.db, event, recipient, at)
        if (outcome.applied || outcome.reason === 'already received') {
          return 'applied'
        }
        return 'refused'
      }
      default:
        // A wrong-kind answer to the exact operation question is a gap. On
        // other streams, unknown signed events remain retained but unprojected.
        return round.set.stream === 'operations' ? 'refused' : 'skipped'
    }
  }

  private async completeEose(relay: string, active: DurableFilter): Promise<void> {
    await this.updateCoverage(relay, active.set, active.scope, (record) => observeEose(record, this.now()))
    if (active.set.stream !== 'operations' || active.scope === null || !isUnboundedFilterSet(active.set)) return
    const records = await coverageForStream(this.options.db, 'operations')
    await refoldRepositoryTasks(
      this.options.db,
      active.scope,
      active.set.digest,
      exactQuestionProven(records, this.pool.relays, active.set.digest, active.scope),
      this.options.authorizeOperation,
    )
  }

  private updateCoverage(
    relay: string,
    set: FilterSet,
    scope: string | null,
    update: (record: CoverageRecord) => CoverageRecord,
    create = true,
  ): Promise<void> {
    const key = `${relay}\u0000${set.digest}`
    const previous = this.coverageChains.get(key) ?? Promise.resolve()
    const next = previous.then(async () => {
      const stored = await getCoverage(this.options.db, relay, set.digest)
      if (stored === undefined && !create) return
      const existing = stored ?? newCoverageRecord(relay, set.digest, set.stream, scope)
      await putCoverage(this.options.db, update(existing))
    })
    this.coverageChains.set(key, next)
    return next
  }

  /** Waits for every queued coverage update to land before reporting. */
  private async drainCoverage(): Promise<void> {
    await Promise.all([...this.coverageChains.values()])
  }

  /** Evidence for one exact cursor/coverage identity and the current relay fleet. */
  async freshnessFor(
    set: FilterSet,
    scope: string | null,
    online = true,
  ): Promise<FreshnessEvidence> {
    await this.drainCoverage()
    const records = await coverageForStream(this.options.db, set.stream)
    const byRelay = new Map(
      records
        .filter((record) => record.filterDigest === set.digest && record.scope === scope)
        .map((record) => [record.relay, record]),
    )
    const exact = this.pool.relays.map(
      (relay) => byRelay.get(relay) ?? newCoverageRecord(relay, set.digest, set.stream, scope),
    )
    return summarizeFreshness(exact, {
      stalenessHorizonMs: this.options.stalenessHorizonMs ?? 5 * 60_000,
      now: this.now(),
      online,
    })
  }

  /** The honest verdict for one stream, derived from what was actually recorded. */
  async freshness(stream: RelayStream, online = true): Promise<FreshnessEvidence> {
    await this.drainCoverage()
    const records = await coverageForStream(this.options.db, stream)
    return summarizeFreshness(records, {
      stalenessHorizonMs: this.options.stalenessHorizonMs ?? 5 * 60_000,
      now: this.now(),
      online,
    })
  }
}
