import type {
  RoadmapInput,
  RoadmapResult,
  RoadmapRollup,
  RoadmapRow,
  RoadmapTaskFact,
  RoadmapTaskRollup,
} from './roadmap-types';

const sortedUnique = (values: Iterable<string>): string[] => [...new Set(values)].sort();

function taskRollup(tasks: RoadmapTaskFact[]): RoadmapTaskRollup {
  const out: RoadmapTaskRollup = {
    total_count: tasks.length,
    triage_count: 0,
    backlog_count: 0,
    unstarted_count: 0,
    started_count: 0,
    completed_count: 0,
    canceled_count: 0,
    deleted_count: 0,
    archived_count: 0,
    actionable_denominator: 0,
    completed_numerator: 0,
    progress_ppm: 0,
  };
  for (const task of tasks) {
    const key = `${task.status_category}_count` as keyof RoadmapTaskRollup;
    if (key in out) out[key] += 1;
    if (task.deleted) out.deleted_count += 1;
    if (task.archived) out.archived_count += 1;
    if (!task.deleted && !task.archived && task.status_category !== 'canceled') {
      out.actionable_denominator += 1;
      if (task.status_category === 'completed') out.completed_numerator += 1;
    }
  }
  if (out.actionable_denominator > 0) {
    out.progress_ppm = Math.floor(out.completed_numerator * 1_000_000 / out.actionable_denominator);
  }
  return out;
}

function estimate(tasks: RoadmapTaskFact[]): number | undefined {
  let total = 0;
  for (const task of tasks) {
    if (task.deleted || task.archived) continue;
    if (task.estimate_points === undefined) return undefined;
    total += task.estimate_points;
  }
  return total;
}

function qualified<T extends RoadmapRow | RoadmapRollup>(value: T, reasons: string[]): T {
  const distinct = sortedUnique(reasons);
  return distinct.length === 0 ? value : { ...value, complete: false, incomplete_reasons: distinct };
}

export function deriveRoadmap(input: RoadmapInput): RoadmapResult {
  const projects = [...input.projects]
    .filter((project) => !project.archived)
    .sort((a, b) => a.scope.localeCompare(b.scope) || a.rank - b.rank || a.coordinate.localeCompare(b.coordinate));
  const cycles = [...input.cycles].sort((a, b) => {
    if (a.start_at === undefined && b.start_at !== undefined) return 1;
    if (a.start_at !== undefined && b.start_at === undefined) return -1;
    return (a.start_at ?? 0) - (b.start_at ?? 0) || a.coordinate.localeCompare(b.coordinate);
  });
  const tasks = [...input.tasks].sort((a, b) => a.task_id.localeCompare(b.task_id));
  const projectById = new Map(projects.map((project) => [project.coordinate, project]));
  const cycleById = new Map(cycles.map((cycle) => [cycle.coordinate, cycle]));
  const children = new Map<string, string[]>();
  for (const project of projects) {
    if (!project.parent || !projectById.has(project.parent)) continue;
    const values = children.get(project.parent) ?? [];
    values.push(project.coordinate);
    children.set(project.parent, values);
  }
  for (const values of children.values()) values.sort();

  const projectTaskIds = (projectId: string): string[] => {
    const descendants = new Set<string>();
    const visit = (id: string): void => {
      if (descendants.has(id)) return;
      descendants.add(id);
      for (const child of children.get(id) ?? []) visit(child);
    };
    visit(projectId);
    return sortedUnique(tasks.filter((task) => task.project_ids?.some((id) => descendants.has(id))).map((task) => task.task_id));
  };

  const rows: RoadmapRow[] = [];
  const rollups: RoadmapRollup[] = [];
  const allReasons: string[] = [];
  for (const project of projects) {
    const taskIds = projectTaskIds(project.coordinate);
    const memberTasks = tasks.filter((task) => taskIds.includes(task.task_id));
    const reasons: string[] = [];
    if (project.completeness !== 'complete') reasons.push(project.reason || 'incomplete-facts');
    if (project.start_at === undefined || project.target_at === undefined) reasons.push('project-dates-missing');
    if (input.time_zone === '') reasons.push('entity-time-zone-missing');
    if (estimate(memberTasks) === undefined) reasons.push('nil-estimate');
    const base: RoadmapRow = {
      kind: 'project', id: project.coordinate, name: project.name,
      ...(project.parent && projectById.has(project.parent) ? { parent_id: project.parent } : {}),
      ...(project.start_at !== undefined ? { start_at: project.start_at } : {}),
      ...(project.target_at !== undefined ? { end_at: project.target_at } : {}),
      time_zone: input.time_zone, task_ids: taskIds, complete: reasons.length === 0,
    };
    rows.push(qualified(base, reasons));
    const points = estimate(memberTasks);
    const rollup: RoadmapRollup = {
      kind: 'project', id: project.coordinate, tasks: taskRollup(memberTasks),
      ...(points !== undefined ? { estimate_points: points } : {}), complete: reasons.length === 0,
    };
    rollups.push(qualified(rollup, reasons));
    allReasons.push(...reasons);
  }

  for (const cycle of cycles) {
    const memberTasks = tasks.filter((task) => task.cycle_id === cycle.coordinate);
    const reasons: string[] = [];
    if (cycle.completeness !== 'complete') reasons.push(cycle.reason || 'incomplete-facts');
    if (cycle.start_at === undefined || cycle.end_at === undefined) reasons.push('cycle-dates-missing');
    if (cycle.time_zone === '') reasons.push('entity-time-zone-missing');
    const points = estimate(memberTasks);
    if (points === undefined) reasons.push('nil-estimate');
    const base: RoadmapRow = {
      kind: 'cycle', id: cycle.coordinate, name: cycle.name,
      ...(cycle.start_at !== undefined ? { start_at: cycle.start_at } : {}),
      ...(cycle.end_at !== undefined ? { end_at: cycle.end_at } : {}),
      time_zone: cycle.time_zone, task_ids: memberTasks.map((task) => task.task_id).sort(), complete: reasons.length === 0,
    };
    rows.push(qualified(base, reasons));
    const rollup: RoadmapRollup = {
      kind: 'cycle', id: cycle.coordinate, tasks: taskRollup(memberTasks),
      ...(points !== undefined ? { estimate_points: points } : {}), complete: reasons.length === 0,
    };
    rollups.push(qualified(rollup, reasons));
    allReasons.push(...reasons);
  }

  if (!input.coverage_complete) {
    allReasons.push('incomplete-facts');
    for (const project of input.projects) if (project.completeness !== 'complete') allReasons.push(project.reason || 'incomplete-facts');
  }
  const observed = new Set(tasks.map((task) => task.task_id));
  for (const expected of input.expected_task_ids ?? []) if (!observed.has(expected)) allReasons.push('missing-task-projection');
  for (const task of tasks) {
    if (task.completeness !== 'complete') allReasons.push('incomplete-task');
    for (const id of task.project_ids ?? []) if (!projectById.has(id)) allReasons.push('missing-project', 'project_absent');
    if (task.cycle_id && !cycleById.has(task.cycle_id)) allReasons.push('missing-cycle');
  }
  const unscheduled = tasks.filter((task) => !task.project_ids?.length && !task.cycle_id && !task.deleted && !task.archived).map((task) => task.task_id).sort();
  const incompleteReasons = sortedUnique(allReasons);
  return {
    rows,
    rollups,
    unscheduled_task_ids: unscheduled,
    complete: incompleteReasons.length === 0,
    ...(incompleteReasons.length ? { incomplete_reasons: incompleteReasons } : {}),
  };
}
