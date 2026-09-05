import type { RelayStream } from '../nostr/filter'

/**
 * Freshness is evidence, not an online badge.
 *
 * A green dot says "the socket is up". It does not say whether this client has
 * seen everything the repository contains, and those are different questions
 * with different consequences: a list rendered from a partial answer with no
 * qualification is a lie a user cannot detect. So what gets recorded is what
 * actually happened -- which relay answered which question, how far it got,
 * when it last succeeded, and what is still open -- and the verdict is derived
 * from that rather than asserted alongside it.
 */

/** A stable reason code. A caller acts on these, never on a message. */
export type GapReason =
  | 'never-observed'
  | 'no-eose'
  | 'relay-error'
  | 'relay-disconnected'
  | 'relay-closed-subscription'
  | 'relay-unreachable'
  | 'rejected-events'

export interface CoverageRecord {
  /** Composite key: one row per relay per filter identity. */
  readonly relay: string
  readonly filterDigest: string
  readonly stream: RelayStream
  /** The coordinate this filter set was anchored at, when it had one. */
  readonly scope: string | null
  /** Inclusive resumption high-water mark. Nostr resumption is inclusive. */
  readonly highWaterCreatedAt: number | null
  readonly highWaterEventId: string | null
  /** Client clock, milliseconds, of the most recent stored-events-complete signal. */
  readonly eoseAt: number | null
  readonly lastSuccessAt: number | null
  readonly lastErrorAt: number | null
  readonly lastError: string | null
  readonly openGaps: readonly GapReason[]
  readonly accepted: number
  readonly rejected: number
}

export function newCoverageRecord(
  relay: string,
  filterDigest: string,
  stream: RelayStream,
  scope: string | null,
): CoverageRecord {
  return {
    relay,
    filterDigest,
    stream,
    scope,
    highWaterCreatedAt: null,
    highWaterEventId: null,
    eoseAt: null,
    lastSuccessAt: null,
    lastErrorAt: null,
    lastError: null,
    openGaps: ['never-observed'],
    accepted: 0,
    rejected: 0,
  }
}

function withoutGap(gaps: readonly GapReason[], reason: GapReason): GapReason[] {
  return gaps.filter((gap) => gap !== reason)
}

function withGap(gaps: readonly GapReason[], reason: GapReason): GapReason[] {
  return gaps.includes(reason) ? [...gaps] : [...gaps, reason]
}

/**
 * Advances the resumption mark.
 *
 * The mark is `(created_at, event_id)` rather than `created_at` alone because
 * relays hand out ties, and resuming from a bare timestamp would either replay
 * or skip everything sharing that second. It only ever moves forward: a relay
 * replaying older events must not rewind a cursor another relay already
 * advanced past.
 */
export function observeEvent(
  record: CoverageRecord,
  event: { readonly created_at: number; readonly id: string },
  at: number,
): CoverageRecord {
  const forward =
    record.highWaterCreatedAt === null ||
    event.created_at > record.highWaterCreatedAt ||
    (event.created_at === record.highWaterCreatedAt &&
      (record.highWaterEventId === null || event.id > record.highWaterEventId))
  return {
    ...record,
    highWaterCreatedAt: forward ? event.created_at : record.highWaterCreatedAt,
    highWaterEventId: forward ? event.id : record.highWaterEventId,
    lastSuccessAt: at,
    accepted: record.accepted + 1,
    openGaps: withoutGap(record.openGaps, 'never-observed'),
  }
}

/**
 * Records a refusal.
 *
 * A rejected event is a gap, not a non-event: this relay claimed something this
 * client could not accept, so what else it is withholding or mangling is
 * unknown. The run stays qualified until an operator looks.
 */
export function observeRejection(record: CoverageRecord, at: number, reason: string): CoverageRecord {
  return {
    ...record,
    lastErrorAt: at,
    lastError: reason,
    rejected: record.rejected + 1,
    openGaps: withGap(withoutGap(record.openGaps, 'never-observed'), 'rejected-events'),
  }
}

/** Stored events complete, for this relay, for this filter, at this instant. */
export function observeEose(record: CoverageRecord, at: number): CoverageRecord {
  return {
    ...record,
    eoseAt: at,
    lastSuccessAt: at,
    openGaps: withoutGap(withoutGap(withoutGap(record.openGaps, 'no-eose'), 'never-observed'), 'relay-disconnected'),
  }
}

/** Records a transport gap without erasing the cursor or earlier EOSE fact. */
export function observeDisconnect(record: CoverageRecord, at: number, detail: string): CoverageRecord {
  return {
    ...record,
    lastErrorAt: at,
    lastError: detail,
    openGaps: withGap(record.openGaps, 'relay-disconnected'),
  }
}

export function observeFailure(record: CoverageRecord, at: number, reason: GapReason, detail: string): CoverageRecord {
  return {
    ...record,
    lastErrorAt: at,
    lastError: detail,
    eoseAt: null,
    openGaps: withGap(record.openGaps, reason),
  }
}

/**
 * Coverage completeness for one question.
 *
 * `complete` is bounded by construction and says so in `relays` and
 * `filterDigests`: it means "everything the configured relays hold for exactly
 * these filters", never "everything that exists". A relay fleet is not the
 * network, and EOSE is a statement about one relay's store.
 */
export type Coverage = 'complete' | 'stale' | 'bounded_incomplete'

export interface FreshnessEvidence {
  /** True when this verdict was intentionally produced from an offline cache. */
  readonly offline?: boolean
  readonly coverage: Coverage
  readonly reasons: readonly GapReason[]
  readonly relays: readonly string[]
  readonly relaysAnswering: readonly string[]
  readonly filterDigests: readonly string[]
  readonly lastSuccessAt: number | null
  readonly highWaterCreatedAt: number | null
}

export function exactQuestionProven(
  records: readonly CoverageRecord[],
  expectedRelays: readonly string[],
  digest: string,
  scope: string | null,
): boolean {
  const expected = [...new Set(expectedRelays)].sort()
  const matching = records.filter(
    (record) => record.filterDigest === digest && record.scope === scope,
  )
  if (matching.length !== expected.length) return false
  const byRelay = new Map(matching.map((record) => [record.relay, record]))
  return expected.every((relay) => {
    const record = byRelay.get(relay)
    return record !== undefined && record.eoseAt !== null && record.openGaps.length === 0
  })
}

export interface FreshnessOptions {
  /** How long an EOSE stays current before the answer is presented as stale. */
  readonly stalenessHorizonMs: number
  readonly now: number
  /** False when the client knows it is offline; a cached answer is then stale. */
  readonly online: boolean
}

export function summarizeFreshness(
  records: readonly CoverageRecord[],
  options: FreshnessOptions,
): FreshnessEvidence {
  const relays = [...new Set(records.map((record) => record.relay))].sort()
  const filterDigests = [...new Set(records.map((record) => record.filterDigest))].sort()
  const answering = [...new Set(records.filter((r) => r.lastSuccessAt !== null).map((r) => r.relay))].sort()
  const reasons = new Set<GapReason>()
  let lastSuccessAt: number | null = null
  let highWaterCreatedAt: number | null = null

  if (records.length === 0) {
    return {
      offline: !options.online,
      coverage: 'bounded_incomplete',
      reasons: ['never-observed'],
      relays,
      relaysAnswering: answering,
      filterDigests,
      lastSuccessAt: null,
      highWaterCreatedAt: null,
    }
  }

  for (const record of records) {
    for (const gap of record.openGaps) {
      reasons.add(gap)
    }
    if (record.eoseAt === null) {
      // No relay has told this client it had reached the end of its store for
      // this question. Whatever arrived so far is a prefix of an unknown whole.
      reasons.add('no-eose')
    }
    if (record.lastSuccessAt !== null && (lastSuccessAt === null || record.lastSuccessAt > lastSuccessAt)) {
      lastSuccessAt = record.lastSuccessAt
    }
    if (
      record.highWaterCreatedAt !== null &&
      (highWaterCreatedAt === null || record.highWaterCreatedAt > highWaterCreatedAt)
    ) {
      highWaterCreatedAt = record.highWaterCreatedAt
    }
  }

  const ordered = [...reasons].sort()
  if (ordered.length !== 0) {
    return {
      offline: !options.online,
      coverage: 'bounded_incomplete',
      reasons: ordered,
      relays,
      relaysAnswering: answering,
      filterDigests,
      lastSuccessAt,
      highWaterCreatedAt,
    }
  }
  const aged = lastSuccessAt === null || options.now - lastSuccessAt > options.stalenessHorizonMs
  return {
    offline: !options.online,
    coverage: !options.online || aged ? 'stale' : 'complete',
    reasons: [],
    relays,
    relaysAnswering: answering,
    filterDigests,
    lastSuccessAt,
    highWaterCreatedAt,
  }
}

/**
 * How complete a *task's own state* is, which is a different question from
 * whether the query that found it was complete.
 *
 * Under checkpoint-first reading a task is materialized from a signed
 * checkpoint, so its state is exactly the fold's published result at that
 * checkpoint's frontier -- and nothing is known about operations published
 * after it. That is `bounded_incomplete`, the same verdict the Go materializer
 * returns for a checkpoint-only restore. It rises when the fold lands and
 * operations can be applied past the frontier.
 */
export type TaskCompleteness = 'complete' | 'pending_parents' | 'stale' | 'bounded_incomplete'

export interface TaskEvidence {
  readonly completeness: TaskCompleteness
  readonly reason: string
  readonly frontier: readonly string[]
  readonly frontierDigest: string
}

export function checkpointOnlyEvidence(frontier: readonly string[], frontierDigest: string): TaskEvidence {
  return {
    completeness: 'bounded_incomplete',
    reason: 'materialized from a signed checkpoint; operations after its frontier are not folded',
    frontier: [...frontier],
    frontierDigest,
  }
}
