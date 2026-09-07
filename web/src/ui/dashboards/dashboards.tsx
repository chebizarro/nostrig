/**
 * Dashboards: signed questions, derived answers.
 *
 * Everything rendered here is a Worker-qualified result derived at one shared
 * frontier per render. Charts always ship WITH their table alternative as a
 * required product path — the table is the record, the chart is a reading of
 * it — and every widget carries its own evidence qualification: a
 * bounded-incomplete widget names its gaps, and a refused widget states
 * itself without hiding the rest.
 */
import { useState } from 'preact/hooks'
import type {
  DashboardRenderModel,
  DashboardSeriesBucketModel,
  DashboardSummary,
  DashboardWidgetModel,
} from '../../worker/messages'
import type { FreshnessEvidence } from '../../app/view-models'
import { EvidencePanel } from '../Evidence'

function instant(value: number): string {
  return new Date(value * 1000).toISOString().slice(0, 10)
}

function WidgetBadge({ widget }: { widget: DashboardWidgetModel }) {
  if (widget.refused !== undefined) {
    return <p class="notice" role="status" data-testid="widget-refused">refused: {widget.refused}</p>
  }
  if (widget.complete) {
    return <p data-testid="widget-complete">complete at this workspace's qualified frontier</p>
  }
  return (
    <div class="notice" role="status" data-testid="widget-incomplete">
      <p>bounded incomplete — every gap is named:</p>
      <ul>
        {widget.reasons.map((reason) => <li key={reason}>{reason}</li>)}
      </ul>
    </div>
  )
}

function seriesValues(buckets: readonly DashboardSeriesBucketModel[]): number[] {
  return buckets.map((bucket) =>
    bucket.tasks !== 0 ? bucket.tasks
      : bucket.samples !== 0 ? bucket.samples
        : bucket.pointsAdded !== 0 || bucket.pointsRemoved !== 0 ? bucket.pointsAdded - bucket.pointsRemoved
          : bucket.points)
}

/** An accessible SVG reading of the series; the table beside it is the record. */
function SeriesChart({ widget, buckets }: { widget: DashboardWidgetModel; buckets: readonly DashboardSeriesBucketModel[] }) {
  const values = seriesValues(buckets)
  const max = Math.max(1, ...values.map((value) => Math.abs(value)))
  const width = Math.max(120, buckets.length * 28)
  const height = 64
  const label = `${widget.title}: ${widget.chart} of ${values.join(', ')}`
  if (widget.chart === 'number') {
    const total = values.reduce((sum, value) => sum + value, 0)
    return <p class="dashboard-number" data-testid="widget-number"><strong>{total}</strong></p>
  }
  if (widget.chart === 'bar') {
    return (
      <svg role="img" aria-label={label} width={width} height={height} data-testid="widget-chart">
        {values.map((value, index) => {
          const barHeight = Math.round((Math.abs(value) / max) * (height - 8))
          return <rect key={index} x={index * 28 + 4} y={height - barHeight - 2} width={20} height={barHeight} />
        })}
      </svg>
    )
  }
  const points = values
    .map((value, index) => `${index * 28 + 14},${height - 4 - Math.round((Math.abs(value) / max) * (height - 8))}`)
    .join(' ')
  return (
    <svg role="img" aria-label={label} width={width} height={height} data-testid="widget-chart">
      <polyline fill="none" stroke="currentColor" stroke-width="2" points={points} />
    </svg>
  )
}

function SeriesTable({ widget }: { widget: DashboardWidgetModel }) {
  const series = widget.series
  if (series === undefined) return null
  return (
    <table data-testid="widget-table">
      <caption>{widget.title} — the tabular record this chart reads</caption>
      <thead>
        <tr><th scope="col">bucket</th><th scope="col">tasks</th><th scope="col">points</th><th scope="col">samples</th><th scope="col">sum seconds</th><th scope="col">added</th><th scope="col">removed</th></tr>
      </thead>
      <tbody>
        {series.totals.map((bucket) => (
          <tr key={bucket.from}>
            <th scope="row">{instant(bucket.from)}</th>
            <td>{bucket.tasks}</td>
            <td>{bucket.points}</td>
            <td>{bucket.samples}</td>
            <td>{bucket.sumSeconds}</td>
            <td>{bucket.pointsAdded}</td>
            <td>{bucket.pointsRemoved}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function VelocityWidget({ widget }: { widget: DashboardWidgetModel }) {
  const velocity = widget.velocity
  if (velocity === undefined) return null
  return (
    <table data-testid="widget-velocity">
      <caption>
        {widget.title} — closed points are SIGNED close-snapshot aggregates, read from the cycle
        entities and never recomputed; the open tip is a live count and says so
      </caption>
      <thead>
        <tr><th scope="col">cycle</th><th scope="col">state</th><th scope="col">initial</th><th scope="col">completed</th><th scope="col">facts digest</th></tr>
      </thead>
      <tbody>
        {velocity.points.map((point) => (
          <tr key={point.coordinate} data-testid={point.closed ? 'velocity-closed' : 'velocity-open'}>
            <th scope="row">{point.sequence}. {point.name}</th>
            <td>{point.closed ? 'closed (signed)' : 'open (live count)'}</td>
            <td>{point.initial.tasks} task(s), {point.initial.points} pt</td>
            <td>{point.completed.tasks} task(s), {point.completed.points} pt</td>
            <td><code>{point.factsDigest === '' ? '—' : point.factsDigest.slice(0, 16)}</code></td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function ViewWidget({ widget }: { widget: DashboardWidgetModel }) {
  const view = widget.view
  if (view === undefined) return null
  if (view.mode === 'count') {
    return (
      <p class="dashboard-number" data-testid="widget-view-count">
        <strong>{view.count}</strong> matching task(s) at view revision <code>{view.eventId.slice(0, 16)}</code>
      </p>
    )
  }
  return (
    <table data-testid="widget-view-list">
      <caption>{widget.title} — matches at view revision {view.eventId.slice(0, 16)}</caption>
      <thead><tr><th scope="col">task</th></tr></thead>
      <tbody>
        {view.rows.map((taskId) => <tr key={taskId}><td><code>{taskId}</code></td></tr>)}
      </tbody>
      {view.truncated && <tfoot><tr><td>list truncated; the saved view itself carries the full answer</td></tr></tfoot>}
    </table>
  )
}

/**
 * The cycle burnup, as a table beside its chart. Scope and completed scope
 * are two simultaneous tallies at each sampled instant, and the remainder is
 * their difference — never a projection past the last sample.
 */
function BurnupWidget({ widget }: { widget: DashboardWidgetModel }) {
  const burnup = widget.burnup
  if (burnup === undefined) return null
  return (
    <table data-testid="widget-burnup">
      <caption>
        {widget.title} — sampled at each {burnup.bucket} boundary of the cycle&apos;s own signed window
        ({burnup.startDate} to {burnup.endDate} in {burnup.timeZone})
      </caption>
      <thead>
        <tr><th scope="col">to</th><th scope="col">scope</th><th scope="col">completed</th><th scope="col">remaining</th></tr>
      </thead>
      <tbody>
        {burnup.buckets.map((bucket) => (
          <tr key={bucket.to}>
            <td>{new Date(bucket.to * 1000).toISOString().slice(0, 10)}</td>
            <td>{bucket.scopeTasks} task(s) / {bucket.scopePoints} pt</td>
            <td>{bucket.completedTasks} task(s) / {bucket.completedPoints} pt</td>
            <td>{bucket.remainingTasks} task(s) / {bucket.remainingPoints} pt</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

/**
 * The project or initiative trend. Health readings are rendered as discrete
 * rows rather than a line, because the value between two signed readings is
 * unknown, and no sample is extrapolated past the last one.
 */
function ProjectTrendWidget({ widget }: { widget: DashboardWidgetModel }) {
  const trend = widget.projectTrend
  if (trend === undefined) return null
  return (
    <>
      <table data-testid="widget-project-trend">
        <caption>{widget.title} — {trend.variant} rollup at each {trend.bucket} boundary</caption>
        <thead>
          <tr>
            <th scope="col">to</th><th scope="col">tasks</th><th scope="col">completed</th>
            <th scope="col">progress</th><th scope="col">subprojects</th>
          </tr>
        </thead>
        <tbody>
          {trend.samples.map((sample) => (
            <tr key={sample.to} data-testid={sample.present ? 'trend-present' : 'trend-absent'}>
              <td>{new Date(sample.to * 1000).toISOString().slice(0, 10)}</td>
              <td>{sample.present ? sample.totalTasks : '—'}</td>
              <td>{sample.present ? sample.completedTasks : '—'}</td>
              <td>{sample.present ? `${(sample.progressPPM / 10_000).toFixed(1)}%` : '—'}</td>
              <td>{sample.present ? `${sample.subprojectCompleted}/${sample.subprojectTotal}` : '—'}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {trend.health.length > 0 && (
        <table data-testid="widget-trend-health">
          <caption>
            health — discrete signed readings; the value between two readings is unknown, never interpolated
          </caption>
          <tbody>
            {trend.health.map((point) => (
              <tr key={point.at}>
                <td>{new Date(point.at * 1000).toISOString().slice(0, 10)}</td>
                <td>{point.health}</td>
                <td>{point.narrative}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  )
}

function Widget({ widget }: { widget: DashboardWidgetModel }) {
  return (
    <article class="dashboard-widget" aria-labelledby={`widget-${widget.id}`} data-testid="dashboard-widget">
      <h3 id={`widget-${widget.id}`}>{widget.title}</h3>
      <p>
        <code>{widget.kind}</code> as <code>{widget.chart}</code>
      </p>
      <WidgetBadge widget={widget} />
      {widget.series !== undefined && (
        <>
          <SeriesChart widget={widget} buckets={widget.series.totals} />
          <SeriesTable widget={widget} />
          <p>facts digest <code>{widget.series.factsDigest.slice(0, 16)}</code></p>
        </>
      )}
      <VelocityWidget widget={widget} />
      <BurnupWidget widget={widget} />
      <ProjectTrendWidget widget={widget} />
      <ViewWidget widget={widget} />
      {widget.burnup !== undefined && (
        <p>facts digest <code>{widget.burnup.factsDigest.slice(0, 16)}</code></p>
      )}
      {widget.projectTrend !== undefined && (
        <p>facts digest <code>{widget.projectTrend.factsDigest.slice(0, 16)}</code></p>
      )}
    </article>
  )
}

export function DashboardDetailScreen({
  render,
  evidence,
  onBack,
  onWindow,
}: {
  render: DashboardRenderModel | null
  evidence: FreshnessEvidence
  onBack: () => void
  onWindow: (windowFrom: number, windowTo: number) => void
}) {
  const [from, setFrom] = useState('')
  const [to, setTo] = useState('')
  return (
    <section aria-labelledby="dashboard-heading">
      <header class="view-header">
        <h2 data-route-heading id="dashboard-heading">
          {render === null ? 'Dashboard not proven' : `Dashboard: ${render.name}`}
        </h2>
        <button type="button" onClick={onBack}>back to dashboards</button>
      </header>
      <EvidencePanel evidence={evidence} subject="dashboard entities, task checkpoints, and operations — one shared frontier for every widget" />
      {render === null ? (
        <p data-testid="dashboard-missing">
          This dashboard has not been proven by any configured relay. That is not a claim that it does not exist.
        </p>
      ) : render.invalid !== undefined ? (
        <p class="notice" role="status" data-testid="dashboard-invalid">the projected entity is refused: {render.invalid}</p>
      ) : render.deleted ? (
        <p data-testid="dashboard-deleted">This dashboard is deleted; the identity is spent.</p>
      ) : (
        <>
          <form
            data-testid="dashboard-window"
            onSubmit={(event) => {
              event.preventDefault()
              const windowFrom = Math.floor(new Date(from).getTime() / 1000)
              const windowTo = Math.floor(new Date(to).getTime() / 1000)
              if (Number.isFinite(windowFrom) && Number.isFinite(windowTo)) onWindow(windowFrom, windowTo)
            }}
          >
            <label>
              window from{' '}
              <input type="date" value={from} onInput={(event) => setFrom((event.target as HTMLInputElement).value)} />
            </label>
            <label>
              window to{' '}
              <input type="date" value={to} onInput={(event) => setTo((event.target as HTMLInputElement).value)} />
            </label>
            <button type="submit">apply window override</button>
          </form>
          <p>revision <code>{render.eventId.slice(0, 16)}</code></p>
          {render.widgets.map((widget) => <Widget key={widget.id} widget={widget} />)}
        </>
      )}
    </section>
  )
}

export function DashboardsScreen({
  dashboards,
  evidence,
  busy,
  onOpen,
  onPublish,
  onUpdate,
  onDelete,
}: {
  dashboards: readonly DashboardSummary[]
  evidence: FreshnessEvidence
  busy: boolean
  onOpen: (coordinate: string) => void
  onPublish: (document: string) => void
  onUpdate: (document: string, expectedEventId: string) => void
  onDelete: (summary: DashboardSummary) => void
}) {
  const [documentText, setDocumentText] = useState('')
  const [selected, setSelected] = useState('')
  const selectedSummary = dashboards.find((candidate) => candidate.coordinate === selected)
  return (
    <section aria-labelledby="dashboards-heading">
      <header class="view-header">
        <h2 data-route-heading id="dashboards-heading">Dashboards</h2>
      </header>
      <EvidencePanel evidence={evidence} subject="dashboard entities" />
      {dashboards.length === 0 ? (
        <p data-testid="dashboards-empty">
          No dashboard entity has been proven yet. This is not a claim that there are none.
        </p>
      ) : (
        <ul class="scope-list" data-testid="dashboard-list">
          {dashboards.map((dashboard) => (
            <li key={dashboard.coordinate} data-testid="dashboard-row">
              <button type="button" onClick={() => onOpen(dashboard.coordinate)}>
                {dashboard.name ?? dashboard.entityId}
              </button>{' '}
              <span>{dashboard.scope ?? 'unknown scope'}</span>{' '}
              <span>{dashboard.widgets} widget(s)</span>
              {dashboard.deleted && <span class="notice"> deleted</span>}
              {!dashboard.valid && <span class="notice" data-testid="dashboard-invalid-row"> refused by the certified validator</span>}
              <br />
              <code>{dashboard.coordinate}</code>
            </li>
          ))}
        </ul>
      )}
      <details data-testid="dashboard-editor">
        <summary>Publish a dashboard (typed registry action, CAS-checked)</summary>
        <p>
          The document is validated by the same certified validator the coordinator runs; a bad
          widget is refused here in the coordinator's exact words, before anything is signed.
        </p>
        <label>
          dashboard document (JSON)
          <textarea
            rows={12}
            value={documentText}
            data-testid="dashboard-document"
            onInput={(event) => setDocumentText((event.target as HTMLTextAreaElement).value)}
          />
        </label>
        <label>
          revise existing{' '}
          <select value={selected} data-testid="dashboard-select" onInput={(event) => setSelected((event.target as HTMLSelectElement).value)}>
            <option value="">(new dashboard)</option>
            {dashboards.filter((candidate) => !candidate.deleted).map((candidate) => (
              <option key={candidate.coordinate} value={candidate.coordinate}>{candidate.name ?? candidate.entityId}</option>
            ))}
          </select>
        </label>
        <div>
          <button
            type="button"
            disabled={busy}
            data-testid="dashboard-publish"
            onClick={() => (selectedSummary === undefined ? onPublish(documentText) : onUpdate(documentText, selectedSummary.eventId))}
          >
            {selectedSummary === undefined ? 'publish new dashboard' : `publish revision of ${selectedSummary.name ?? selectedSummary.entityId}`}
          </button>
          {selectedSummary !== undefined && (
            <button type="button" disabled={busy} data-testid="dashboard-delete" onClick={() => onDelete(selectedSummary)}>
              delete (terminal tombstone)
            </button>
          )}
        </div>
      </details>
    </section>
  )
}
