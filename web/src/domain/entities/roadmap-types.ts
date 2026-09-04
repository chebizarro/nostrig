export type RoadmapCompleteness = 'complete' | 'bounded_incomplete' | 'nothing_proven';

export interface RoadmapProjectFact {
  coordinate: string;
  name: string;
  scope: string;
  parent?: string;
  rank: number;
  status: string;
  start_at?: number;
  target_at?: number;
  archived?: boolean;
  completeness: RoadmapCompleteness;
  reason?: string;
}

export interface RoadmapCycleFact {
  coordinate: string;
  name: string;
  time_zone: string;
  start_at?: number;
  end_at?: number;
  completeness: RoadmapCompleteness;
  reason?: string;
}

export interface RoadmapTaskFact {
  task_id: string;
  project_ids?: string[];
  cycle_id?: string;
  status_category: string;
  estimate_points?: number;
  deleted?: boolean;
  archived?: boolean;
  completeness: RoadmapCompleteness;
}

export interface RoadmapInput {
  repository: string;
  generation: string;
  time_zone: string;
  projects: RoadmapProjectFact[];
  cycles: RoadmapCycleFact[];
  tasks: RoadmapTaskFact[];
  expected_task_ids?: string[];
  coverage_complete: boolean;
}

export interface RoadmapTaskRollup {
  total_count: number;
  triage_count: number;
  backlog_count: number;
  unstarted_count: number;
  started_count: number;
  completed_count: number;
  canceled_count: number;
  deleted_count: number;
  archived_count: number;
  actionable_denominator: number;
  completed_numerator: number;
  progress_ppm: number;
}

export interface RoadmapRow {
  kind: 'project' | 'cycle';
  id: string;
  name: string;
  parent_id?: string;
  start_at?: number;
  end_at?: number;
  time_zone: string;
  task_ids: string[];
  complete: boolean;
  incomplete_reasons?: string[];
}

export interface RoadmapRollup {
  kind: 'project' | 'cycle';
  id: string;
  tasks: RoadmapTaskRollup;
  estimate_points?: number;
  complete: boolean;
  incomplete_reasons?: string[];
}

export interface RoadmapResult {
  rows: RoadmapRow[];
  rollups: RoadmapRollup[];
  unscheduled_task_ids: string[];
  complete: boolean;
  incomplete_reasons?: string[];
}
