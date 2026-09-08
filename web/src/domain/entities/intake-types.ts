export const INTAKE_DECISION_OPERATIONS = ['triage/accept', 'triage/decline', 'triage/merge', 'triage/snooze', 'triage/route', 'triage/admission-set', 'triage/withdraw'] as const;
export type IntakeDecisionOperation = typeof INTAKE_DECISION_OPERATIONS[number];
export type IntakeDisposition = 'admitted' | 'quarantined' | '';

export interface IntakeRequest { schema: string; repository: string; policy: string; policy_event_id: string; intake_id: string; source: string; requester: { type: string; pubkey?: string; ref?: string }; title: string; sla_policy?: string; configuration_event_id?: string; form: { template_event_id?: string; [key: string]: unknown }; [key: string]: unknown }
export interface IntakeRevision { event_id: string; author: string; created_at: number; coordinate: string; request: IntakeRequest; evidence: { Author: string; EventID: string; NonceTargets: number[] | null } }
export interface IntakeDecisionPayload { schema: string; intake: string; intake_event_id: string; reason: string; note?: string; linked_task?: string; merge_target?: { type: string; intake?: string; intake_event_id?: string; task?: string }; snooze_until?: number; route_target?: { type: string; queue?: string }; disposition?: IntakeDisposition; previous_frontier_digest: string }
export interface IntakeDecision { event_id: string; author: string; created_at: number; op: IntakeDecisionOperation; parents?: string[]; payload: IntakeDecisionPayload }
export interface IntakePolicy { Repository: string; Policy: string; PolicyEventID: string; Settings: { writers: string[] | null; intake?: { mode: string; allowlist?: string[]; min_difficulty_bits?: number }; [key: string]: unknown } }
export interface IntakeFoldInput { coordinate: string; revisions: IntakeRevision[] | null; decisions: IntakeDecision[] | null; policy: IntakePolicy; policy_resolved: boolean; configuration: Record<string, unknown>; configuration_event_id?: string; configuration_resolved: boolean; known_revisions: Record<string, { coordinate: string; created_at: number; request: IntakeRequest }>; known_decision_intake: Record<string, string>; evaluation_instant: number }

export interface IntakeCompleteness { request_observed: boolean; admission_resolved: boolean; configuration_resolved: boolean; decisions_settled: boolean; template_deferred: boolean }
export interface IntakeFold { coordinate: string; has_request: boolean; current_event_id?: string; submitter?: string; submitted_at?: number; retained_revisions?: string[]; title?: string; source?: string; baseline: { disposition: IntakeDisposition; mode: string; reasons?: string[]; policy_event_id: string; submitter_is_writer: boolean }; baseline_resolved: boolean; state: string; state_event_id?: string; disposition?: IntakeDisposition; disposition_event_id?: string; linked_task?: string; merge_target?: IntakeDecisionPayload['merge_target']; snooze_until?: number; route_target?: IntakeDecisionPayload['route_target']; applied?: string[]; pending?: string[]; rejected?: string[]; applied_frontier?: string[]; observed_frontier?: string[]; history?: string[]; sla: { applies: boolean; settled: boolean; [key: string]: unknown }; completeness: IntakeCompleteness }
export interface IntakeFoldResult { fold: IntakeFold; dispositions: Record<string, 'applied' | 'pending' | 'rejected'>; reasons: Record<string, string> }
export interface IntakeSlaBadgeInfo { customer: string; tier: string; clocks: { respondBy: number; resolveBy: number; response: string; resolution: string } }
export interface ConversationAnchor { reference_id: string; reference: { kind: string; label: string; url: string } }
export interface IntakeQueueItem { coordinate: string; title: string; submitter: string; currentRevision: string; fold: IntakeFoldResult; canWithdraw?: boolean; sla?: IntakeSlaBadgeInfo; conversation?: ConversationAnchor[] }
export interface TriageQueueModel { rows: IntakeQueueItem[]; count: number; complete: boolean; incompleteReasons: string[]; canTriage: boolean }

/** Applies visibility before returning either rows or their count. Relay content remains public. */
export function visibleIntakeRows(rows: readonly IntakeQueueItem[], viewer: string | null, owner: string, triagers: readonly string[]): IntakeQueueItem[] {
  if (viewer === null) return [];
  const privileged = viewer === owner || triagers.includes(viewer);
  return rows.filter((row) => privileged || row.submitter === viewer);
}
