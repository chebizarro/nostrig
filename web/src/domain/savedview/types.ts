import type { TaskStateV3 } from '../protocol/task-state'

export const SCHEMA_SAVED_VIEW_V1 = 'manifest.saved-view.v1'
export const SCHEMA_EVALUATION_EVIDENCE_V1 = 'manifest.view-evaluation.v1'

export const REASON_TASK_INCOMPLETE = 'task-incomplete'
export const REASON_TEXT_INCOMPLETE = 'text-incomplete'
export const REASON_GRAPH_INCOMPLETE = 'graph-incomplete'
export const REASON_PROJECT_FACTS = 'project-facts-incomplete'
export const REASON_CYCLE_FACTS = 'cycle-facts-incomplete'
export const REASON_TEAM_FACTS = 'team-facts-incomplete'
export const REASON_OPEN_COVERAGE_GAPS = 'open-coverage-gaps'
export const REASON_GRAPH_TARGET_UNSEEN = 'graph-target-unseen'
export const REASON_HIERARCHY_CYCLE = 'hierarchy-cycle'

export type Truth = 'false' | 'true' | 'unknown'
export type ViewScope = 'personal' | 'team' | 'repository'
export type ViewVisibility = ViewScope
export type SavedViewRevisionAction = 'create' | 'share' | 'update' | 'delete'
export type ViewNodeKind = 'and' | 'or' | 'not' | 'predicate'
export type ViewPredicateField =
  | 'status'
  | 'status-category'
  | 'assignee'
  | 'priority'
  | 'issue-type'
  | 'labels'
  | 'created-at'
  | 'updated-at'
  | 'due-at'
  | 'project'
  | 'cycle'
  | 'team'
  | 'full-text'
  | 'dependency-to'
  | 'dependency-from'
  | 'descendant-of'
  | 'ancestor-of'
export type ViewPredicateOperator =
  | 'in'
  | 'is-missing'
  | 'contains-all'
  | 'contains-any'
  | 'range'
  | 'all-terms'
  | 'traverse'
export type ViewGraphRelation =
  | 'blocks'
  | 'blocked-by'
  | 'tracks'
  | 'related'
  | 'parent-child'
  | 'discovered-from'
  | 'until'
  | 'caused-by'
  | 'validates'
  | 'supersedes'
export type ViewSortField =
  | 'relevance'
  | 'title'
  | 'status'
  | 'status-category'
  | 'assignee'
  | 'priority'
  | 'created-at'
  | 'updated-at'
  | 'due-at'
  | 'project'
  | 'cycle'
  | 'team'
  | 'task-id'
export type ViewSortDirection = 'asc' | 'desc'
export type ViewNullsPlacement = 'nulls-first' | 'nulls-last'
export type ViewGroupField =
  | 'status'
  | 'status-category'
  | 'assignee'
  | 'priority'
  | 'issue-type'
  | 'project'
  | 'cycle'
  | 'team'
export type ViewLayout = 'list' | 'table' | 'board'
export type ViewDensity = 'compact' | 'comfortable'
export type ViewColumn =
  | 'title'
  | 'status'
  | 'priority'
  | 'assignee'
  | 'labels'
  | 'project'
  | 'cycle'
  | 'team'
  | 'due-at'
  | 'updated-at'
  | 'created-at'
  | 'issue-type'
export type SearchFieldName = 'title' | 'description' | 'design' | 'notes' | 'comments'

export interface ViewDateBoundV1 {
  at?: number
  relative_days?: number
}

export interface ViewPredicateV1 {
  field: ViewPredicateField
  operator: ViewPredicateOperator
  values?: string[]
  numbers?: number[]
  terms?: string[]
  from?: ViewDateBoundV1
  to?: ViewDateBoundV1
  relations?: ViewGraphRelation[]
  depth?: number
}

export interface ViewExpressionV1 {
  kind: ViewNodeKind
  children?: ViewExpressionV1[]
  predicate?: ViewPredicateV1
}

export interface ViewSortV1 {
  field: ViewSortField
  direction: ViewSortDirection
  nulls: ViewNullsPlacement
}

export interface ViewGroupV1 {
  field: ViewGroupField
  direction: ViewSortDirection
}

export interface ViewDisplayV1 {
  layout: ViewLayout
  columns: ViewColumn[]
  density: ViewDensity
  show_subtasks?: boolean
  show_empty_groups?: boolean
}

export interface SavedViewV1 {
  schema: string
  repository: string
  scope: ViewScope
  scope_token: string
  id: string
  view_coordinate: string
  action: SavedViewRevisionAction
  owner: string
  team?: string
  visibility: ViewVisibility
  policy: string
  policy_event_id: string
  previous_event_id?: string
  source_view?: string
  source_view_event_id?: string
  name: string
  description?: string
  time_zone: string
  filter?: ViewExpressionV1
  sort?: ViewSortV1[]
  group?: ViewGroupV1
  display?: ViewDisplayV1
}

export interface SearchField {
  name: SearchFieldName
  text?: string
  tokens: string[]
}

export interface SearchDocument {
  fields: SearchField[]
  unique_terms: string[]
  hashed_terms: string[]
  hashed_stream: string
}

export interface TaskFact {
  task_id: string
  state: TaskStateV3
  document: SearchDocument
  text_complete: boolean
  complete: boolean
  incomplete_reason?: string
  projection_revision?: string
  frontier_digest?: string
}

export interface ScopeFacts {
  complete: boolean
  reason?: string
  coordinates?: string[]
}

export interface GraphEdgeFact {
  source_task_id: string
  relation: ViewGraphRelation
  target: string
  target_is_task: boolean
}

export interface GraphFacts {
  complete: boolean
  reason?: string
  edges?: GraphEdgeFact[]
}

export interface FactSnapshot {
  repository: string
  generation_id: string
  tasks: TaskFact[]
  projects: ScopeFacts
  cycles: ScopeFacts
  teams: ScopeFacts
  graph: GraphFacts
  open_gaps?: string[]
}

export interface EvaluationInput {
  view: SavedViewV1
  view_event_id: string
  facts: FactSnapshot
  evaluated_at: number
}

export interface EvaluationOptions {
  allow_incomplete?: boolean
  limit?: number
}

export interface Match {
  task_id: string
  score?: number
  matched_fields?: SearchFieldName[]
  snippet?: string
  group_keys?: string[]
}

export interface Group {
  key: string
  missing?: boolean
  task_ids: string[]
}

export interface EvaluationEvidence {
  schema: string
  repository: string
  generation_id: string
  view_coordinate: string
  view_event_id: string
  view_digest: string
  evaluated_at: number
  time_zone: string
  task_count: number
  match_count: number
  unknown_count: number
  complete: boolean
  incomplete_reasons?: string[]
  input_digest: string
  result_digest: string
}

export interface EvaluationResult {
  matches: Match[]
  groups?: Group[]
  unknown_task_ids?: string[]
  truncated?: boolean
  evidence: EvaluationEvidence
}
