import type { Coverage, FreshnessEvidence, TaskCompleteness } from '../domain/store/evidence'
import type { AliasStanding } from '../domain/identity/display-alias'
import type { FieldConflictRecord, TaskStateV3 } from '../domain/protocol/task-state'
import type { Conflict, FoldSource, PendingOperation, StateInfo } from '../domain/materializer'
import type { Operation } from '../domain/protocol/operation'
import type { UnsignedEvent } from '../domain/auth/signer'
import type { NostrEvent } from '../domain/wire/nostr-event'
import type { PresenceOperation } from '../domain/protocol/presence'
import type { QueuePresentationHint } from '../domain/mutation/queue'

/**
 * The window/Worker protocol.
 *
 * The Worker owns every semantic decision: relay sessions, signature
 * verification, structural validation, persistence, projection, and selection.
 * The window owns Preact and the signer, because NIP-07 is a window API and a
 * signer secret must never cross into a context that persists anything.
 *
 * Every request carries a monotonically increasing id and every response echoes
 * it. A relay-backed UI reconfigures and re-queries constantly; without an
 * explicit request id a late reply to a superseded question would present stale
 * evidence as current, which is precisely the failure this app exists to avoid.
 *
 * Every reply that carries data also carries the evidence for it. There is no
 * response shape in this protocol that lets the window render a list without
 * being told how complete that list is.
 */
export type RequestId = number & { readonly __requestId: unique symbol }

export interface ConfigureRequest {
  readonly type: 'configure'
  readonly requestId: RequestId
  readonly repository: string
  readonly relays: readonly string[]
  /** The caller's own public key, when a signer has been connected. */
  readonly recipient: string | null
  readonly stalenessHorizonMs?: number
  /** False for cross-tab followers: they may read the shared cache but never own relay sockets. */
  readonly socketOwner?: boolean
}

export interface SyncRequest {
  readonly type: 'sync'
  readonly requestId: RequestId
}

export interface RebuildRequest {
  readonly type: 'rebuild'
  readonly requestId: RequestId
  readonly reason: 'schema-version' | 'operator-request' | 'corruption'
}

export type QueryName =
  | 'queue'
  | 'tasks'
  | 'task'
  | 'task-workspace'
  | 'board'
  | 'workflow-board'
  | 'saved-view-board'
  | 'roadmap'
  | 'triage'
  | 'intake-detail'
  | 'customers'
  | 'admin-snapshot'
  | 'projects'
  | 'cycles'
  | 'dashboards'
  | 'dashboard-render'
  | 'entities'
  | 'inbox'
  | 'freshness'

export interface QueryRequest {
  readonly type: 'query'
  readonly requestId: RequestId
  readonly query: QueryName
  readonly params?: Readonly<Record<string, string>>
}

export type StorageResetMode = 'projections' | 'observed-evidence' | 'all-local-data'

export interface StorageDiagnostics {
  readonly rawEvents: number
  readonly coverage: number
  readonly taskProjections: number
  readonly entityProjections: number
  readonly inbox: number
  readonly queue: number
  readonly databaseVersion: number
  readonly projectionVersion: number
}

export interface StorageRequest {
  readonly type: 'storage'
  readonly requestId: RequestId
  readonly action: 'diagnostics' | 'export' | 'reset'
  readonly resetMode?: StorageResetMode
}

export interface PreparePresenceRequest {
  readonly type: 'prepare-presence'
  readonly requestId: RequestId
  readonly operation: PresenceOperation
  readonly target?: string
  readonly frontier?: readonly string[]
}

export interface PublishPresenceRequest {
  readonly type: 'publish-presence'
  readonly requestId: RequestId
  readonly event: NostrEvent
  readonly authorityEventIds: readonly string[]
}

export interface PresenceSnapshotRequest {
  readonly type: 'presence-snapshot'
  readonly requestId: RequestId
  readonly taskId: string
}

export interface ClearPresenceRequest {
  readonly type: 'clear-presence'
  readonly requestId: RequestId
}

export interface NetworkStatusRequest {
  readonly type: 'network-status'
  readonly requestId: RequestId
  readonly online: boolean
}

export interface ShutdownRequest {
  readonly type: 'shutdown'
  readonly requestId: RequestId
}

export type WorkerRequest =
  | ConfigureRequest
  | SyncRequest
  | RebuildRequest
  | QueryRequest
  | StorageRequest
  | PreparePresenceRequest
  | PublishPresenceRequest
  | PresenceSnapshotRequest
  | ClearPresenceRequest
  | NetworkStatusRequest
  | ShutdownRequest

export interface StorageResponse {
  readonly type: 'storage-result'
  readonly requestId: RequestId
  readonly action: 'diagnostics' | 'export' | 'reset'
  readonly diagnostics: StorageDiagnostics
  /** Redacted diagnostic snapshot; never contains signed queue bytes or sealed payloads. */
  readonly exported?: unknown
  readonly resetMode?: StorageResetMode
}

export interface TaskPresencePerson {
  readonly rootPubkey: string
  readonly operation: 'viewing' | 'typing'
  readonly createdAt: number
  readonly expiresAt: number
  readonly eventId: string
}

/** Worker-qualified, session-only presence result for one visible task. */
export interface TaskPresenceSnapshot {
  readonly taskId: string
  readonly people: readonly TaskPresencePerson[]
  readonly observedAt: number
  readonly staleHint: boolean
}

export interface PresencePreparedResponse {
  readonly type: 'presence-prepared'
  readonly requestId: RequestId
  readonly unsignedEvent: UnsignedEvent
  readonly authorityEventIds: readonly string[]
}

export interface PresencePublishedResponse {
  readonly type: 'presence-published'
  readonly requestId: RequestId
  readonly eventId: string
  readonly relaysAsked: readonly string[]
}

export interface PresenceSnapshotResponse {
  readonly type: 'presence-snapshot'
  readonly requestId: RequestId
  readonly snapshot: TaskPresenceSnapshot
}

export interface PresenceClearedResponse {
  readonly type: 'presence-cleared'
  readonly requestId: RequestId
}

export type RelayHealthPhase = 'idle' | 'connecting' | 'subscribed' | 'backing-off' | 'offline' | 'stopped'

/** Presentation-safe socket facts. These never replace FreshnessEvidence. */
export interface RelayHealthView {
  readonly relay: string
  readonly phase: RelayHealthPhase
  readonly attempt: number
  readonly nextAttemptAt: number | null
  readonly lastMessageAt: number | null
  readonly lastEOSEAt: number | null
  readonly activeFilterDigests: readonly string[]
  readonly settledFilterDigests: readonly string[]
  readonly openGapCodes: readonly string[]
  readonly lastErrorCode: string | null
}

export interface RelayHealthPush {
  readonly type: 'relay-health'
  readonly health: readonly RelayHealthView[]
}

export interface NetworkStatusResponse {
  readonly type: 'network-status-result'
  readonly requestId: RequestId
  readonly online: boolean
}

export interface ReadyResponse {
  readonly type: 'ready'
  readonly requestId: RequestId
  readonly semanticVersion: string
  readonly repository: string
  readonly relays: readonly string[]
  readonly rebuilt: boolean
}

/** One projected dashboard entity, as the listing shows it. */
export interface DashboardSummary {
  readonly coordinate: string
  readonly entityId: string
  readonly eventId: string
  readonly name: string | null
  readonly scope: string | null
  readonly owner: string | null
  readonly widgets: number
  readonly deleted: boolean
  /** False when the projected entity fails the certified validator. */
  readonly valid: boolean
  /** The policy pin the payload carries, for CAS-based tombstones. */
  readonly policy: string | null
  readonly policyEventId: string | null
}

export interface DashboardSeriesBucketModel {
  readonly from: number
  readonly to: number
  readonly tasks: number
  readonly points: number
  readonly samples: number
  readonly sumSeconds: number
  readonly pointsAdded: number
  readonly pointsRemoved: number
}

export interface DashboardVelocityPointModel {
  readonly coordinate: string
  readonly name: string
  readonly sequence: number
  /** True: the aggregates are SIGNED close-snapshot facts, never recomputed. */
  readonly closed: boolean
  readonly eventId: string
  readonly initial: { readonly tasks: number; readonly points: number }
  readonly completed: { readonly tasks: number; readonly points: number }
  readonly factsDigest: string
}

/**
 * One rendered widget. Exactly one result member is set; `refused` states a
 * widget that could not be derived — in the derivation's own words — without
 * hiding the rest of the dashboard.
 */
export interface DashboardWidgetModel {
  readonly id: string
  readonly title: string
  readonly chart: string
  readonly kind: string
  readonly complete: boolean
  readonly reasons: readonly string[]
  readonly refused?: string
  readonly series?: {
    readonly windowFrom: number
    readonly windowTo: number
    readonly bucket: string
    readonly factsDigest: string
    readonly frontierDigest: string
    readonly totals: readonly DashboardSeriesBucketModel[]
    readonly groups: readonly { readonly value: string; readonly buckets: readonly DashboardSeriesBucketModel[] }[]
  }
  readonly view?: {
    readonly eventId: string
    readonly mode: 'count' | 'list'
    readonly count: number
    readonly rows: readonly string[]
    readonly truncated: boolean
  }
  readonly velocity?: {
    readonly points: readonly DashboardVelocityPointModel[]
    readonly missing: boolean
  }
  readonly burnup?: {
    readonly cycle: string
    readonly cycleEventId: string
    readonly timeZone: string
    readonly startDate: string
    readonly endDate: string
    readonly windowFrom: number
    readonly windowTo: number
    readonly bucket: string
    readonly factsDigest: string
    readonly frontierDigest: string
    readonly buckets: readonly DashboardBurnupBucketModel[]
  }
  readonly projectTrend?: {
    readonly root: string
    readonly rootEventId: string
    readonly variant: string
    readonly windowFrom: number
    readonly windowTo: number
    readonly bucket: string
    readonly factsDigest: string
    readonly frontierDigest: string
    readonly samples: readonly DashboardTrendSampleModel[]
    readonly health: readonly DashboardTrendHealthModel[]
  }
}

/** One sampled instant of a cycle burnup: scope, completed, and the remainder. */
export interface DashboardBurnupBucketModel {
  readonly from: number
  readonly to: number
  readonly scopeTasks: number
  readonly scopePoints: number
  readonly completedTasks: number
  readonly completedPoints: number
  readonly remainingTasks: number
  readonly remainingPoints: number
}

/**
 * One sampled instant of a project or initiative trend. Nothing here is
 * extrapolated: `present` states whether the root existed at the instant, and
 * a renderer must never draw a value past the last sample.
 */
export interface DashboardTrendSampleModel {
  readonly from: number
  readonly to: number
  readonly present: boolean
  readonly totalTasks: number
  readonly completedTasks: number
  readonly deletedTasks: number
  readonly progressPPM: number
  readonly subprojectTotal: number
  readonly subprojectCompleted: number
  readonly subprojectProgressPPM: number
  readonly complete: boolean
  readonly gaps: readonly string[]
}

/**
 * One health reading, at the instant it was signed. These are discrete
 * points: the value between two readings is unknown, so a renderer draws
 * steps or points and never a slope.
 */
export interface DashboardTrendHealthModel {
  readonly at: number
  readonly health: string
  readonly narrative: string
  readonly author: string
}

export interface DashboardRenderModel {
  readonly coordinate: string
  readonly eventId: string
  readonly name: string
  readonly deleted: boolean
  readonly invalid?: string
  readonly widgets: readonly DashboardWidgetModel[]
}

export interface TaskSummary {
  /** The canonical, immutable, repository-scoped id. Always present. */
  readonly taskId: string
  /** What to show. May be the canonical id; `standing` says how far to trust it. */
  readonly displayLabel: string
  readonly aliasStanding: AliasStanding
  readonly certifiedAlias: string | null
  readonly otherAliases: readonly string[]
  readonly title: string
  readonly status: string
  readonly statusCategory: string
  readonly workflowStateId: string | null
  readonly assignee: string | null
  readonly cycleId: string | null
  readonly projectIds: readonly string[]
  readonly updatedAt: number | null
  readonly completeness: TaskCompleteness
  readonly completenessReason: string
  readonly foldSource: FoldSource
  readonly conflictCount: number
  readonly pendingOperationCount: number
}

/** The full detail view of one task, plus the checkpoint it was read from. */
export interface TaskDetail extends TaskSummary {
  readonly state: TaskStateV3
  readonly frontier: readonly string[]
  readonly frontierDigest: string
  readonly compatibilityRevision: string
  readonly sourceEventId: string
  readonly sourceCreatedAt: number
  readonly conflicts: readonly FieldConflictRecord[]
  readonly pendingOperations: readonly PendingOperation[]
}

export interface BoardColumn {
  readonly id: string
  readonly name: string
  readonly category: string
  readonly disabled: boolean
  readonly taskIds: readonly string[]
}

export interface BoardResult {
  /**
   * Where the columns came from. A workflow configuration is the repository's
   * own signed pipeline; the fallback groups by the protocol's closed status
   * category vocabulary and says so, because inventing a pipeline would present
   * a process the repository does not run.
   */
  readonly columnSource: 'workflow-configuration' | 'status-category-fallback'
  readonly columns: readonly BoardColumn[]
  /** Tasks whose workflow state no observed configuration defines. */
  readonly unmapped: readonly string[]
  readonly tasks: readonly TaskSummary[]
}

export interface QualifiedBoardCount {
  readonly value: number
  readonly qualification: 'proven' | 'qualified'
  readonly reasons: readonly string[]
}

export interface BoardTask extends TaskSummary {
  readonly checkpointEventId: string
  /**
   * The compare-and-swap base for a mutation against this task.
   *
   * It is separate from `checkpointEventId` because the two answer different
   * questions: the checkpoint event id says which delivery this view was built
   * from, and is what a planner compares to detect that the board moved under
   * it; the base revision names the task revision itself, in the vocabulary the
   * coordinator's compare-and-swap actually speaks.
   */
  readonly baseRevision: string
}

export interface BoardModelColumn {
  readonly id: string
  readonly name: string
  readonly category: string | null
  readonly disabled: boolean
  readonly unresolved: boolean
  readonly taskIds: readonly string[]
  readonly count: QualifiedBoardCount
}

export interface BoardModel {
  readonly kind: 'workflow' | 'saved-view'
  readonly name: string
  readonly sourceRevision: string
  readonly columns: readonly BoardModelColumn[]
  readonly tasks: readonly BoardTask[]
  readonly unknownTaskIds: readonly string[]
  readonly truncated: boolean
  readonly count: QualifiedBoardCount
  readonly workflowStates: readonly { readonly id: string; readonly name: string; readonly category: string; readonly disabled: boolean }[]
  readonly evidence: FreshnessEvidence
}

export interface ScopeSummary {
  readonly coordinate: string
  readonly entityId: string
  readonly name: string | null
  readonly description: string | null
  /** False when the stored payload did not carry the fields a view wanted. */
  readonly payloadComplete: boolean
  readonly taskCount: number
  readonly extra: Readonly<Record<string, string | null>>
}

export interface InboxEntry {
  readonly idempotencyKey: string
  readonly source: 'received' | 'derived'
  readonly createdAt: number
  readonly opened: boolean
}

export type TimelineOutcome = 'applied' | 'pending-parent' | 'rejected'

export interface TaskTimelineEntry {
  readonly eventId: string
  readonly createdAt: number
  readonly signer: string
  readonly actorRoot: string
  readonly operation: Operation
  readonly outcome: TimelineOutcome
  readonly parents: readonly string[]
  readonly summary: string
}

export interface TaskRelationships {
  readonly parentId: string | null
  readonly projectIds: readonly string[]
  readonly cycleId: string | null
  readonly dependsOn: readonly string[]
  readonly dependencies: readonly {
    readonly edgeId: string
    readonly source: string
    readonly target: string
    readonly type: string
  }[]
  readonly duplicateOf: string | null
  readonly supersededBy: string | null
}

export interface TaskWorkspace {
  readonly generationId: string
  readonly task: TaskDetail
  readonly suggestedBranchName: string
  readonly checkpointEventId: string
  /** The compare-and-swap base for a mutation against this task. See `BoardTask.baseRevision`. */
  readonly baseRevision: string
  readonly stateInfo: StateInfo
  readonly frontier: readonly string[]
  readonly conflicts: readonly Conflict[]
  readonly timeline: readonly TaskTimelineEntry[]
  readonly historyBeforeCheckpointAvailable: boolean
  readonly relationships: TaskRelationships
  readonly evidence: FreshnessEvidence
}

/**
 * A result is never a bare list. `evidence` says which relays answered which
 * questions and what is still open, and `coverage` is the one-word verdict a
 * view is required to present alongside any count it renders.
 */
export interface QueryResultResponse {
  readonly type: 'query-result'
  readonly requestId: RequestId
  readonly query: QueryName
  readonly payload: unknown
  readonly coverage: Coverage
  readonly evidence: FreshnessEvidence
}

export interface SyncResultResponse {
  readonly type: 'sync-result'
  readonly requestId: RequestId
  readonly checkpoints: FreshnessEvidence
  readonly operations: FreshnessEvidence
  readonly entities: FreshnessEvidence
  readonly privateNotifications: FreshnessEvidence | null
  readonly organizations: readonly string[]
  readonly teams: readonly string[]
  readonly boundedByRoundLimit: boolean
}

/**
 * A refusal, not an exception. The Worker never throws across the boundary: a
 * relay-sourced failure is a fact the UI has to be able to present, and a stack
 * trace is not one.
 */
export type QueryFailureKind = 'unauthorized' | 'not-found' | 'fatal-storage' | 'refused'

export interface DomainErrorResponse {
  readonly type: 'domain-error'
  readonly requestId: RequestId
  readonly code: string
  readonly message: string
  /** Stable presentation classification when the failure qualifies a view. */
  readonly qualification?: QueryFailureKind
}

/**
 * The queue, as the Worker reads it.
 *
 * The Worker does not run the mutation transport -- that lives in the window
 * with the signer -- but it owns the database, so it serves the queue view from
 * the same store the transport writes. It deliberately exposes no request
 * signed bytes and no acknowledgement payload. It may expose only the reviewed,
 * scalar presentation hint recorded with the intent; inspecting the queue never
 * reveals a signed artifact or transport response.
 */
export interface QueueEntrySummary {
  readonly queueId: string
  readonly cliOperation: string
  readonly method: string
  readonly resourceId: string | null
  readonly state: string
  readonly attempts: number
  readonly ambiguous: boolean
  readonly error: string | null
  readonly supersededBy: string | null
  readonly rebasedFrom: string | null
  readonly createdAt: number
  /** Sanitized presentation context; never signed bytes, payloads, or raw errors. */
  readonly presentation?: QueuePresentationHint
}

export type WorkerResponse =
  | ReadyResponse
  | QueryResultResponse
  | SyncResultResponse
  | StorageResponse
  | PresencePreparedResponse
  | PresencePublishedResponse
  | PresenceSnapshotResponse
  | PresenceClearedResponse
  | NetworkStatusResponse
  | DomainErrorResponse

let counter = 0

export function nextRequestId(): RequestId {
  counter += 1
  return counter as RequestId
}

/** True when a reply answers the request the caller is still waiting on. */
export type WorkerMessage = WorkerResponse | RelayHealthPush

export function isCurrentReply(response: WorkerMessage, awaiting: RequestId): response is WorkerResponse {
  return 'requestId' in response && response.requestId === awaiting
}
