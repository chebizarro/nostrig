import type { RoadmapResult } from '../../domain/entities/roadmap-types';

function date(seconds: number | undefined, timeZone: string): string {
  if (seconds === undefined || timeZone === '') return 'Unknown';
  try { return new Intl.DateTimeFormat('en-CA', { timeZone, dateStyle: 'medium' }).format(seconds * 1000); }
  catch { return 'Unknown'; }
}

export function RoadmapTable({ result }: { result: RoadmapResult }) {
  const rollups = new Map(result.rollups.map((rollup) => [`${rollup.kind}:${rollup.id}`, rollup]));
  return (
    <div class="table-scroll" tabIndex={0} role="region" aria-label="Roadmap table, horizontally scrollable">
      <table data-testid="roadmap-table">
        <caption>Certified project and cycle planning facts</caption>
        <thead><tr><th scope="col">Type</th><th scope="col">Name</th><th scope="col">Start</th><th scope="col">End</th><th scope="col">Time zone</th><th scope="col">Tasks</th><th scope="col">Estimate</th><th scope="col">Progress</th><th scope="col">Qualification</th></tr></thead>
        <tbody>{result.rows.map((row) => {
          const rollup = rollups.get(`${row.kind}:${row.id}`)!;
          const complete = row.complete && rollup.complete;
          return <tr key={`${row.kind}:${row.id}`} data-roadmap-id={row.id}>
            <td>{row.kind}</td><th scope="row">{row.name}</th><td>{date(row.start_at, row.time_zone)}</td><td>{date(row.end_at, row.time_zone)}</td><td>{row.time_zone || 'Unknown'}</td>
            <td>{complete ? rollup.tasks.total_count : 'Unknown'}</td><td>{complete && rollup.estimate_points !== undefined ? rollup.estimate_points : 'Unknown'}</td><td>{complete ? `${rollup.tasks.progress_ppm / 10_000}%` : 'Unknown'}</td>
            <td>{complete ? 'Complete' : `Incomplete: ${[...(row.incomplete_reasons ?? []), ...(rollup.incomplete_reasons ?? [])].filter((value, index, all) => all.indexOf(value) === index).join(', ')}`}</td>
          </tr>;
        })}</tbody>
      </table>
    </div>
  );
}
