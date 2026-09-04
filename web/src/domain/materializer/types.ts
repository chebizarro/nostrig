import type { Operation, OperationName } from '../protocol/operation'
import type { NostrEvent } from '../wire/nostr-event'
import type { TaskCheckpointV3 } from '../protocol/validate'
import type { JsonObject, JsonValue } from '../wire/types'

export type ApplyStatus = 'applied' | 'pending-parent' | 'rejected'
export type AuthorizationOutcome = 'allow' | 'deny' | 'unresolved'
export type AuthorityCapability =
  | 'mutation'
  | 'coordination'
  | 'protected-transition'
  | 'review'
  | 'gate'
  | 'purge'
  | 'comment-moderation'

export type RejectionCode =
  | 'invalid_event'
  | 'wrong_materializer_scope'
  | 'coordinate_mismatch'
  | 'event_id_collision'
  | 'authorization_unresolved'
  | 'authorization_denied'
  | 'authority_missing'
  | 'missing_seed_provenance'
  | 'invalid_causal_reference'
  | 'parent_rejected'
  | 'invalid_field'
  | 'invalid_value'
  | 'illegal_transition'
  | 'protocol_limit'

export type Completeness = 'complete' | 'pending_parents' | 'stale' | 'bounded_incomplete'
export type ConflictKind = 'scalar' | 'set-element' | 'dependency-edge'
export type StreamKind =
  | 'checkpoint'
  | 'comment'
  | 'note'
  | 'lifecycle'
  | 'claim'
  | 'review'
  | 'evidence'
  | 'execution'
  | 'session'
  | 'quality'
  | 'delete'
  | 'gate'

export interface TaskCoordinate {
  repository: string
  task_id: string
}

export interface MaterializerConfig {
  protocol_version: string
  materializer_version: string
}

export interface AuthorizationDecision {
  outcome: AuthorizationOutcome
  capabilities?: AuthorityCapability[]
  protected_transition?: boolean
  reason?: string
}

export type OperationAuthorizationResolver = (
  event: NostrEvent,
  operation: Operation,
) => AuthorizationDecision | Promise<AuthorizationDecision>

export interface Rejection {
  code: RejectionCode
  message: string
  retryable: boolean
}

export interface CascadeResult {
  status: ApplyStatus
  event_id: string
  rejection?: Rejection
}

export interface ApplyResult {
  status: ApplyStatus
  event_id?: string
  duplicate?: boolean
  missing_parents?: string[]
  frontier: string[]
  cascade?: CascadeResult[]
  rejection?: Rejection
}

export interface OperationContext {
  event_id: string
  signer: string
  created_at: number
  operation: Operation
}

export interface PendingOperation {
  context: OperationContext
  parents: string[]
  missing_parents: string[]
}

export interface StateInfo {
  completeness: Completeness
  applied_count: number
  pending_count: number
  rejected_count: number
}

export interface VersionRef {
  event_id: string
  signer: string
  created_at: number
  operation: OperationName
}

export interface Conflict {
  kind: ConflictKind
  field: string
  winner: VersionRef
  loser: VersionRef
  winner_value?: JsonValue
  loser_value?: JsonValue
}

export interface AppendEntry {
  stream: StreamKind
  version: VersionRef
  parents?: string[]
  value: JsonValue
}

export interface StreamObservation {
  kind: StreamKind
  entries?: AppendEntry[]
}

export interface CommentRecord {
  id: string
  mode: 'comment' | 'note'
  parent_id?: string
  creator: string
  created_at: number
  current_revision_id: string
  body?: string
  format?: 'plain' | 'markdown'
  evidence?: JsonValue[]
  deleted?: boolean
  delete_event_id?: string
  asserted_author?: string
  asserted_created_at?: number
  import?: JsonObject
  sort_ordinal: number
}

export interface CommentRevision {
  comment_id: string
  revision_event_id: string
  action: 'create' | 'edit' | 'delete'
  mode: 'comment' | 'note'
  signer: string
  created_at: number
  body?: string
  format?: 'plain' | 'markdown'
  evidence?: JsonValue[]
  moderated?: boolean
  asserted_author?: string
  asserted_created_at?: number
  import?: JsonObject
  revision_ordinal: number
}

export interface CommentHistory {
  comment_id: string
  revisions: CommentRevision[]
}

export const REPLAY_BASIS_VERSION = 'manifest.replay-basis.v1'

export interface ReplayNode {
  context: OperationContext
  fingerprint: string
}

export interface ReplayPending {
  event: JsonObject
  context: OperationContext
  authorization: AuthorizationDecision
  fingerprint: string
}

export interface ReplayRejected {
  event_id: string
  fingerprint?: string
  rejection: Rejection
}

export interface ReplayBasis {
  version: typeof REPLAY_BASIS_VERSION
  coordinate: TaskCoordinate
  checkpoint_frontier: string[]
  checkpoint_digest: string
  compatibility_revision: string
  nodes?: ReplayNode[]
  pending?: ReplayPending[]
  rejected?: ReplayRejected[]
  digest: string
}

export type FoldSource = 'checkpoint-only' | 'checkpoint-tail' | 'full-history'

export interface MaterializerObservation {
  state: JsonObject
  snapshot?: TaskCheckpointV3
  replay_basis?: ReplayBasis
  replay_basis_error?: string
  conflicts: Conflict[]
  streams: StreamObservation[]
  comments: CommentRecord[]
  comment_histories: CommentHistory[]
  pending: PendingOperation[]
  frontier: string[]
  state_info: StateInfo
  v2_compatibility_revision?: string
}

export class MaterializerError extends Error {
  readonly code: RejectionCode

  constructor(code: RejectionCode, message: string) {
    super(`materializer ${code}: ${message}`)
    this.name = 'MaterializerError'
    this.code = code
  }
}
