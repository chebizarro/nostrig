export const SCHEMA_NOTIFICATION_PREFERENCES_V1 = 'manifest.notification-preferences.v1'
export const SCHEMA_NOTIFICATION_DERIVATION_V1 = 'manifest.notification-derivation.v1'
export const SCHEMA_NOTIFICATION_EVALUATION_V1 = 'manifest.notification-evaluation.v1'
export const NOTIFICATION_EVALUATOR_REVISION_V1 = 'manifest.notification-rules.v1'
export const NOTIFICATION_IDEMPOTENCY_FRAMING_V1 = 'manifest.notification-idempotency.v1'
export const SCHEMA_MEMBERSHIP_DELTA_V1 = 'manifest.view-membership-delta.v1'

export const MAX_NOTIFICATION_ROUTES = 8
export const MAX_NOTIFICATION_MUTES = 128
export const MAX_NOTIFICATION_TASK_SUBSCRIPTIONS = 512
export const MAX_NOTIFICATION_PROJECT_FOLLOWS = 256
export const MAX_NOTIFICATION_RULE_FILTERS = 6
export const MAX_NOTIFICATION_SCHEDULE_MINUTE = 1439
export const MAX_NOTIFICATION_TARGET_REF_BYTES = 128
export const MAX_NOTIFICATION_RECIPIENTS = 4096
export const MAX_NOTIFICATION_CANDIDATES = 16384

export const NOTIFICATION_RULES = [
  'grant-changed',
  'project-health-updated',
  'task-assigned',
  'task-comment-created',
  'view-task-entered',
  'view-task-left',
] as const
export type NotificationRule = typeof NOTIFICATION_RULES[number]

export const NOTIFICATION_CHANNELS = ['email', 'inbox', 'push', 'webhook'] as const
export type NotificationChannel = typeof NOTIFICATION_CHANNELS[number]

export const NOTIFICATION_SOURCE_TYPES = [
  'comment-operation',
  'project-health-operation',
  'security-operation',
  'task-operation',
] as const
export type NotificationSourceType = typeof NOTIFICATION_SOURCE_TYPES[number]

export type NotificationSubjectType = 'task' | 'project' | 'view-task' | 'grant'
export type NotificationViewTransition = 'entered' | 'left'
export type NotificationScheduleMode = 'immediate' | 'paused' | 'daily' | 'weekly'
export type NotificationWeekday = 'mon' | 'tue' | 'wed' | 'thu' | 'fri' | 'sat' | 'sun'
export type NotificationMuteSubjectType = 'all' | 'task' | 'project' | 'view' | 'team' | 'actor'
export type ViewSubscriptionTargetType = 'principal' | 'slack-channel'

export interface PolicyPin {
  readonly coordinate: string
  readonly event_id: string
}

export interface Visibility {
  readonly readable: boolean
  readonly complete: boolean
  readonly reason?: string
}

export interface TaskTransition {
  readonly task_id: string
  readonly complete: boolean
  readonly reason?: string
  readonly assignee_before?: string
  readonly assignee_after?: string
}

export interface CommentFact {
  readonly task_id: string
  readonly action: 'create' | 'edit' | 'delete'
  readonly mode: 'comment' | 'note'
}

export interface ProjectHealthFact {
  readonly project: string
  readonly project_event_id: string
}

export interface GrantTransition {
  readonly grant_id: string
  readonly team: string
  readonly principal: string
  readonly changed: boolean
  readonly complete: boolean
  readonly reason?: string
}

export interface SourceEvent {
  readonly type: NotificationSourceType
  readonly event_id: string
  readonly created_at: number
  readonly signer: string
  readonly actor_root: string
  readonly authorized: boolean
  readonly team?: string
  readonly task?: TaskTransition
  readonly comment?: CommentFact
  readonly project_health?: ProjectHealthFact
  readonly grant?: GrantTransition
}

export interface NotificationSchedule {
  readonly mode: NotificationScheduleMode
  readonly time_zone?: string
  readonly minute?: number
  readonly weekday?: NotificationWeekday
}

export interface NotificationRoute {
  readonly channel: NotificationChannel
  readonly target_ref?: string
  readonly enabled: boolean
  readonly rules?: readonly NotificationRule[]
  readonly schedule: NotificationSchedule
}

export interface NotificationMute {
  readonly subject_type: NotificationMuteSubjectType
  readonly subject?: string
  readonly rules?: readonly NotificationRule[]
}

export interface NotificationPreferences {
  readonly schema: string
  readonly repository: string
  readonly owner: string
  readonly action: 'set'
  readonly policy: string
  readonly policy_event_id: string
  readonly previous_event_id?: string
  readonly enabled: boolean
  readonly routes?: readonly NotificationRoute[]
  readonly mutes?: readonly NotificationMute[]
  readonly task_subscriptions?: readonly string[]
  readonly project_follows?: readonly string[]
}

export interface RecipientFacts {
  readonly principal: string
  readonly preferences?: NotificationPreferences
  readonly preference_event_id?: string
  readonly source_visibility: Visibility
  readonly current_visibility: Visibility
  readonly visibility_revision: string
}

export interface MembershipSide {
  readonly generation_id: string
  readonly evaluated_at: number
  readonly input_digest: string
  readonly result_digest: string
  readonly task_count: number
  readonly match_count: number
}

export interface MembershipDelta {
  readonly schema: string
  readonly repository: string
  readonly view_coordinate: string
  readonly view_event_id: string
  readonly view_digest: string
  readonly time_zone: string
  readonly from: MembershipSide
  readonly to: MembershipSide
  readonly entered: readonly string[]
  readonly left: readonly string[]
  readonly unchanged: number
  readonly digest: string
}

export interface ViewTransitionFact {
  readonly owner: string
  readonly intent_event_id: string
  readonly view_coordinate: string
  readonly view_event_id: string
  readonly target_type: ViewSubscriptionTargetType
  readonly channel_ref?: string
  readonly delta: MembershipDelta
}

export interface NotificationFacts {
  readonly complete: boolean
  readonly reasons?: readonly string[]
  readonly recipients?: readonly RecipientFacts[]
  readonly view_transitions?: readonly ViewTransitionFact[]
}

export interface EvaluationInput {
  readonly repository: string
  readonly policy: PolicyPin
  readonly source: SourceEvent
  readonly facts: NotificationFacts
  readonly evaluated_at: number
}

export interface NotificationSourcePin {
  readonly type: NotificationSourceType
  readonly event_id: string
  readonly created_at: number
}

export interface NotificationRulePins {
  readonly evaluator_revision: string
  readonly rule: NotificationRule
  readonly subject_type: NotificationSubjectType
  readonly subject: string
  readonly team?: string
  readonly target_ref?: string
  readonly actor_root: string
  readonly policy_event_id: string
  readonly preference_event_id?: string
  readonly preference_digest: string
  readonly view_coordinate?: string
  readonly view_event_id?: string
  readonly view_intent_event_id?: string
  readonly membership_delta_digest?: string
  readonly transition?: NotificationViewTransition
}

export interface NotificationDerivationEvidence {
  readonly schema: string
  readonly repository: string
  readonly source: NotificationSourcePin
  readonly pins: NotificationRulePins
  readonly visibility_revision: string
  readonly evaluated_at: number
  readonly complete: boolean
  readonly reasons?: readonly string[]
}

export interface NotificationCandidate {
  readonly recipient: string
  readonly rule: NotificationRule
  readonly channel: NotificationChannel
  readonly target_ref?: string
  readonly subject_type: NotificationSubjectType
  readonly subject: string
  readonly team?: string
  readonly source_type: NotificationSourceType
  readonly source_event_id: string
  readonly source_created_at: number
  readonly rule_revision: string
  readonly idempotency_key: string
  readonly evidence: NotificationDerivationEvidence
}

export interface NotificationOmission {
  readonly recipient: string
  readonly rule: NotificationRule
  readonly subject: string
  readonly channel?: NotificationChannel
  readonly target_ref?: string
  readonly reason: string
}

export interface NotificationEvaluationEvidence {
  readonly schema: string
  readonly repository: string
  readonly source: NotificationSourcePin
  readonly evaluator_revision: string
  readonly evaluated_at: number
  readonly recipient_count: number
  readonly candidate_count: number
  readonly omission_count: number
  readonly complete: boolean
  readonly incomplete_reasons?: readonly string[]
  readonly input_digest: string
  readonly result_digest: string
}

export interface NotificationEvaluationResult {
  readonly candidates?: readonly NotificationCandidate[]
  readonly omissions?: readonly NotificationOmission[]
  readonly evidence: NotificationEvaluationEvidence
}

/** Go returns a useful fail-closed result and an error together; this preserves both. */
export interface NotificationEvaluation {
  readonly result: NotificationEvaluationResult
  readonly error?: string
}
