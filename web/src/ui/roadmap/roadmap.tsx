import type { RoadmapResult } from '../../domain/entities/roadmap-types';
import type { FreshnessEvidence } from '../../domain/store/evidence';
import { QualifiedView, qualifiedEmptyState, type QualifiedViewState } from '../components/qualified-view';
import { EvidencePanel } from '../Evidence';
import { RoadmapChart } from './roadmap-chart';
import { RoadmapTable } from './roadmap-table';

export function RoadmapView({ result, evidence, scope }: {
  result: RoadmapResult | null;
  evidence: FreshnessEvidence;
  scope?: { kind: 'project' | 'cycle'; id: string };
}) {
  if (result === null) return <QualifiedView state={qualifiedEmptyState(evidence)} />;
  const rows = scope === undefined ? result.rows : result.rows.filter((row) => row.kind === scope.kind && row.id === scope.id);
  const emptyState: QualifiedViewState<never> = result.complete
    ? qualifiedEmptyState(evidence)
    : evidence.coverage === 'stale'
      ? { kind: 'stale-offline', evidence, value: null }
      : { kind: 'bounded-incomplete', evidence, value: null };
  if (scope !== undefined && rows.length === 0) return <QualifiedView state={emptyState} />;
  const scoped: RoadmapResult = { ...result, rows, rollups: result.rollups.filter((rollup) => rows.some((row) => row.kind === rollup.kind && row.id === rollup.id)) };
  const heading = scope === undefined ? 'Roadmap' : rows[0]?.name ?? scope.id;
  return (
    <section aria-labelledby="roadmap-heading">
      <header class="view-header"><h2 id="roadmap-heading" data-route-heading>{heading}</h2></header>
      <EvidencePanel evidence={evidence} subject="certified roadmap projection" />
      {!scoped.complete && <div class="notice" role="status"><strong>Qualified roadmap.</strong> Missing or stale facts are unknown, not zero. {(scoped.incomplete_reasons ?? []).join(', ')}</div>}
      {scoped.rows.length === 0 ? <QualifiedView state={emptyState} /> : <>
        <RoadmapChart result={scoped} />
        <RoadmapTable result={scoped} />
      </>}
    </section>
  );
}
