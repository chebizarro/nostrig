import { deriveRoadmap } from '../entities/roadmap';
import type { RoadmapCompleteness, RoadmapCycleFact, RoadmapInput, RoadmapProjectFact, RoadmapResult } from '../entities/roadmap-types';
import type { FreshnessEvidence } from './evidence';
import type { EntityProjection, ManifestDatabase, TaskProjection } from './schema';

interface ProjectionGeneration {
  tasks: TaskProjection[];
  entities: EntityProjection[];
}

async function readGeneration(db: ManifestDatabase, repository: string): Promise<ProjectionGeneration> {
  const transaction = db.transaction(['projection_tasks', 'projection_entities'], 'readonly');
  const [tasks, entities] = await Promise.all([
    transaction.objectStore('projection_tasks').index('by-repository').getAll(repository),
    transaction.objectStore('projection_entities').getAll(),
  ]);
  await transaction.done;
  return { tasks, entities };
}

function object(data: string): Record<string, unknown> | null {
  try {
    const value = JSON.parse(data) as unknown;
    return typeof value === 'object' && value !== null && !Array.isArray(value) ? value as Record<string, unknown> : null;
  } catch { return null; }
}

const text = (value: unknown): string | undefined => typeof value === 'string' && value.length > 0 ? value : undefined;
const integer = (value: unknown): number | undefined => typeof value === 'number' && Number.isSafeInteger(value) ? value : undefined;
const completeness = (complete: boolean): RoadmapCompleteness => complete ? 'complete' : 'bounded_incomplete';

function civilDateSeconds(value: string | undefined, timeZone: string | undefined): number | undefined {
  if (value === undefined || timeZone === undefined || !/^\d{4}-\d{2}-\d{2}$/.test(value)) return undefined;
  const [year, month, day] = value.split('-').map(Number) as [number, number, number];
  try {
    const formatter = new Intl.DateTimeFormat('en-US', {
      timeZone, year: 'numeric', month: '2-digit', day: '2-digit',
      hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23',
    });
    const wanted = Date.UTC(year, month - 1, day);
    let instant = wanted;
    for (let attempt = 0; attempt < 2; attempt += 1) {
      const parts = Object.fromEntries(formatter.formatToParts(instant).map((part) => [part.type, part.value]));
      const represented = Date.UTC(Number(parts['year']), Number(parts['month']) - 1, Number(parts['day']), Number(parts['hour']), Number(parts['minute']), Number(parts['second']));
      instant = wanted - (represented - instant);
    }
    return Math.floor(instant / 1000);
  } catch { return undefined; }
}

function projectFact(entity: EntityProjection): RoadmapProjectFact {
  const data = object(entity.data);
  const name = text(data?.['name']);
  const complete = data !== null && name !== undefined;
  return {
    coordinate: entity.entityId, name: name ?? entity.entityId, scope: entity.scope,
    ...(text(data?.['parent']) ? { parent: text(data?.['parent']) } : {}),
    rank: integer(data?.['roadmap_rank']) ?? 0, status: text(data?.['status']) ?? '',
    ...(integer(data?.['start_at']) !== undefined ? { start_at: integer(data?.['start_at']) } : {}),
    ...(integer(data?.['target_at']) !== undefined ? { target_at: integer(data?.['target_at']) } : {}),
    ...(integer(data?.['archived_at']) !== undefined ? { archived: true } : {}),
    completeness: completeness(complete), ...(complete ? {} : { reason: 'incomplete-project-payload' }),
  };
}

function cycleFact(entity: EntityProjection): RoadmapCycleFact {
  const data = object(entity.data);
  const name = text(data?.['name']);
  const zone = text(data?.['time_zone']);
  const start = civilDateSeconds(text(data?.['start_date']), zone);
  const end = civilDateSeconds(text(data?.['end_date']), zone);
  const complete = data !== null && name !== undefined && zone !== undefined && start !== undefined && end !== undefined;
  return {
    coordinate: entity.entityId, name: name ?? entity.entityId, time_zone: zone ?? '',
    ...(start !== undefined ? { start_at: start } : {}), ...(end !== undefined ? { end_at: end } : {}),
    completeness: completeness(complete), ...(complete ? {} : { reason: zone === undefined ? 'entity-time-zone-missing' : 'incomplete-cycle-payload' }),
  };
}

export function buildRoadmapInput(generation: ProjectionGeneration, repository: string, evidence: FreshnessEvidence): RoadmapInput {
  const projects = generation.entities.filter((entity) => entity.type === 'project' || entity.type === 'initiative').map(projectFact);
  const cycles = generation.entities.filter((entity) => entity.type === 'cycle').map(cycleFact);
  const zones = [...new Set(cycles.map((cycle) => cycle.time_zone).filter(Boolean))].sort();
  return {
    repository,
    generation: [...generation.tasks.map((task) => task.sourceEventId), ...generation.entities.map((entity) => entity.sourceEventId)].sort().join('|'),
    time_zone: zones.length === 1 ? zones[0]! : '', projects, cycles,
    tasks: generation.tasks.map((task) => ({
      task_id: task.taskId,
      ...(task.state.project_ids?.length ? { project_ids: [...task.state.project_ids] } : {}),
      ...(task.state.cycle_id ? { cycle_id: task.state.cycle_id } : {}),
      status_category: task.statusCategory,
      ...(task.state.estimate_points !== undefined ? { estimate_points: task.state.estimate_points } : {}),
      ...(task.state.deleted_at !== undefined ? { deleted: true } : {}),
      ...(task.state.archived_at !== undefined ? { archived: true } : {}),
      completeness: completeness(task.foldCompleteness === 'complete'),
    })),
    coverage_complete: evidence.coverage === 'complete',
  };
}

export async function assembleRoadmap(db: ManifestDatabase, repository: string, evidence: FreshnessEvidence): Promise<RoadmapResult> {
  return deriveRoadmap(buildRoadmapInput(await readGeneration(db, repository), repository, evidence));
}
