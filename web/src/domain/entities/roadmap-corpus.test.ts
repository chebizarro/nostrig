import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { deriveRoadmap } from './roadmap';
import type { RoadmapInput, RoadmapResult } from './roadmap-types';

interface Vector { name: string; input: RoadmapInput; result: RoadmapResult }
interface Corpus { schema: string; vectors: Vector[] }

const path = resolve(dirname(fileURLToPath(import.meta.url)), '../../../../internal/project/testdata/web/v1/roadmap.json');
const corpus = JSON.parse(readFileSync(path, 'utf8')) as Corpus;
const reversed = <T,>(values: T[]): T[] => [...values].reverse();

describe('certified roadmap corpus', () => {
  it('reads the Go fixture in place', () => {
    expect(corpus.schema).toBe('manifest.web-roadmap.v1');
    expect(corpus.vectors.map((vector) => vector.name)).toEqual([
      'nested-cycles-and-unscheduled', 'incomplete-and-missing-facts', 'proven-empty',
    ]);
  });

  for (const vector of corpus.vectors) {
    it(`matches Go bytes for ${vector.name}`, () => {
      expect(JSON.stringify(deriveRoadmap(vector.input))).toBe(JSON.stringify(vector.result));
    });
    it(`is permutation-stable for ${vector.name}`, () => {
      expect(deriveRoadmap({
        ...vector.input,
        projects: reversed(vector.input.projects),
        cycles: reversed(vector.input.cycles),
        tasks: reversed(vector.input.tasks),
      })).toEqual(vector.result);
    });
  }

  it('qualifies missing scope, stale evidence, missing timezone, nil estimates, and excludes archived work', () => {
    const incomplete = deriveRoadmap({
      repository: 'repo', generation: 'g', time_zone: '', coverage_complete: false,
      projects: [{ coordinate: 'p', name: 'P', scope: 'repo', rank: 1, status: 'planned', archived: true, completeness: 'complete' }],
      cycles: [{ coordinate: 'c', name: 'C', time_zone: '', completeness: 'bounded_incomplete', reason: 'stale-evidence' }],
      tasks: [{ task_id: 't', project_ids: ['missing'], status_category: 'unstarted', completeness: 'complete' }],
    });
    expect(incomplete.rows.map((row) => row.id)).toEqual(['c']);
    expect(incomplete.complete).toBe(false);
    expect(incomplete.incomplete_reasons).toEqual(expect.arrayContaining(['missing-project', 'stale-evidence']));
  });
});
