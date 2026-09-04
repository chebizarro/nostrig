/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen } from '@testing-library/preact';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { runAxe, formatAxeViolations } from '../../test/a11y';
import type { RoadmapResult } from '../../domain/entities/roadmap-types';
import { RoadmapView } from './roadmap';

const evidence = { coverage: 'complete' as const, reasons: [], relays: [], relaysAnswering: [], filterDigests: [], lastSuccessAt: 1, highWaterCreatedAt: 1 };
const result: RoadmapResult = {
  rows: [{ kind: 'project', id: 'p', name: 'Project', start_at: 1_767_225_600, end_at: 1_770_508_800, time_zone: 'UTC', task_ids: ['t'], complete: true }],
  rollups: [{ kind: 'project', id: 'p', tasks: { total_count: 1, triage_count: 0, backlog_count: 0, unstarted_count: 1, started_count: 0, completed_count: 0, canceled_count: 0, deleted_count: 0, archived_count: 0, actionable_denominator: 1, completed_numerator: 0, progress_ppm: 0 }, estimate_points: 3, complete: true }],
  unscheduled_task_ids: [], complete: true,
};

afterEach(cleanup);

describe('accessible certified roadmap', () => {
  it('uses the same result rows in the chart and required semantic table and scrolls by keyboard', () => {
    render(<main><RoadmapView result={result} evidence={evidence} /></main>);
    expect(document.querySelector('.roadmap-chart [data-roadmap-id="p"]')).not.toBeNull();
    expect(screen.getByTestId('roadmap-table').querySelector('[data-roadmap-id="p"]')).not.toBeNull();
    expect(screen.getByTestId('roadmap-table')).toHaveTextContent('3');
    const chart = screen.getByRole('region', { name: 'Scrollable roadmap chart' });
    const scrollBy = vi.fn();
    Object.defineProperty(chart, 'scrollBy', { value: scrollBy });
    fireEvent.keyDown(chart, { key: 'ArrowRight' });
    expect(scrollBy).toHaveBeenCalledWith({ left: 80, behavior: 'smooth' });
  });

  for (const width of [1280, 360]) {
    it(`passes axe at ${width}px`, async () => {
      Object.defineProperty(window, 'innerWidth', { value: width, configurable: true });
      render(<main><RoadmapView result={result} evidence={evidence} /></main>);
      const results = await runAxe(document.body);
      expect(results.violations, formatAxeViolations(results)).toEqual([]);
    });
  }

  it('does not call an incomplete empty roadmap proven empty', () => {
    render(<main><RoadmapView result={{ rows: [], rollups: [], unscheduled_task_ids: [], complete: false, incomplete_reasons: ['stale-evidence'] }} evidence={{ ...evidence, coverage: 'stale', offline: true }} /></main>);
    expect(screen.getByTestId('qualified-view')).toHaveAttribute('data-qualified-state', 'stale-offline');
    expect(screen.queryByText('Proven empty.')).toBeNull();
  });

  it('renders incomplete facts as unknown rather than zero', () => {
    const partial: RoadmapResult = { ...result, complete: false, incomplete_reasons: ['stale-evidence'], rows: [{ ...result.rows[0]!, complete: false, incomplete_reasons: ['stale-evidence'] }], rollups: [{ ...result.rollups[0]!, complete: false, incomplete_reasons: ['stale-evidence'] }] };
    render(<main><RoadmapView result={partial} evidence={{ ...evidence, coverage: 'stale' }} /></main>);
    expect(screen.getByTestId('roadmap-table')).toHaveTextContent('Unknown');
    expect(screen.getByRole('region', { name: 'Scrollable roadmap chart' })).toHaveTextContent('Tasks unknown: stale-evidence');
    expect(screen.getByRole('status')).toHaveTextContent('stale-evidence');
  });
});
