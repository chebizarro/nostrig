import type { RoadmapResult } from '../../domain/entities/roadmap-types';

export function RoadmapChart({ result }: { result: RoadmapResult }) {
  const dated = result.rows.filter((row) => row.start_at !== undefined && row.end_at !== undefined);
  const minimum = Math.min(...dated.map((row) => row.start_at as number));
  const maximum = Math.max(...dated.map((row) => row.end_at as number));
  const span = Math.max(1, maximum - minimum);
  return (
    <section aria-labelledby="roadmap-chart-heading">
      <h3 id="roadmap-chart-heading">Planning timeline chart</h3>
      <div
        class="roadmap-chart" tabIndex={0} role="region" aria-label="Scrollable roadmap chart"
        onKeyDown={(event) => {
          if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
          event.preventDefault();
          event.currentTarget.scrollBy({ left: event.key === 'ArrowRight' ? 80 : -80, behavior: 'smooth' });
        }}
      >
        {result.rows.map((row) => {
          const completeDates = row.start_at !== undefined && row.end_at !== undefined;
          const left = completeDates ? ((row.start_at as number) - minimum) / span * 100 : 0;
          const width = completeDates ? Math.max(1, ((row.end_at as number) - (row.start_at as number)) / span * 100) : 100;
          return <div class="roadmap-chart-row" data-roadmap-id={row.id} key={`${row.kind}:${row.id}`}>
            <span class="roadmap-chart-label">{row.name}</span>
            <span class={`roadmap-chart-bar roadmap-chart-bar-${row.kind}`} style={{ marginLeft: `${left}%`, width: `${width}%` }}>
              {!completeDates ? 'Dates unknown' : row.complete ? `${row.task_ids.length} tasks` : `Tasks unknown: ${(row.incomplete_reasons ?? []).join(', ')}`}
            </span>
          </div>;
        })}
      </div>
    </section>
  );
}
