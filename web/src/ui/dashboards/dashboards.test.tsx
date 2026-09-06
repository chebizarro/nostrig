/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { formatAxeViolations, runAxe } from '../../test/a11y'
import type { DashboardRenderModel, DashboardSummary } from '../../worker/messages'
import { DashboardDetailScreen, DashboardsScreen } from './dashboards'

const evidence = { coverage: 'complete' as const, reasons: [], relays: [], relaysAnswering: [], filterDigests: [], lastSuccessAt: 1, highWaterCreatedAt: 1 }

const summary: DashboardSummary = {
  coordinate: '30910:owner:dashboard:repo:personal.delivery', entityId: 'personal.delivery',
  eventId: 'e'.repeat(64), name: 'Delivery', scope: 'personal', owner: 'o'.repeat(64),
  widgets: 4, deleted: false, valid: true, policy: 'policy', policyEventId: 'p'.repeat(64),
}

const renderModel: DashboardRenderModel = {
  coordinate: summary.coordinate, eventId: summary.eventId, name: 'Delivery', deleted: false,
  widgets: [
    {
      id: 'throughput', title: 'Throughput', chart: 'line', kind: 'series', complete: true, reasons: [],
      series: {
        windowFrom: 100, windowTo: 100 + 172_800, bucket: 'day',
        factsDigest: 'f'.repeat(64), frontierDigest: 'a'.repeat(64),
        totals: [
          { from: 100, to: 86_500, tasks: 2, points: 5, samples: 0, sumSeconds: 0, pointsAdded: 0, pointsRemoved: 0 },
          { from: 86_500, to: 172_900, tasks: 1, points: 2, samples: 0, sumSeconds: 0, pointsAdded: 0, pointsRemoved: 0 },
        ],
        groups: [],
      },
    },
    {
      id: 'velocity', title: 'Velocity', chart: 'line', kind: 'velocity-chain', complete: true, reasons: [],
      velocity: {
        missing: false,
        points: [
          { coordinate: 'c1', name: 'Cycle 1', sequence: 1, closed: true, eventId: '1'.repeat(64), initial: { tasks: 2, points: 8 }, completed: { tasks: 1, points: 3 }, factsDigest: 'd'.repeat(64) },
          { coordinate: 'c2', name: 'Cycle 2', sequence: 2, closed: false, eventId: '2'.repeat(64), initial: { tasks: 1, points: 0 }, completed: { tasks: 0, points: 0 }, factsDigest: '' },
        ],
      },
    },
    {
      id: 'everything', title: 'Everything', chart: 'number', kind: 'saved-view', complete: false,
      reasons: ['view-membership-unsettled:task-x'],
      view: { eventId: 'v'.repeat(64), mode: 'count', count: 3, rows: [], truncated: false },
    },
    {
      id: 'alpha', title: 'Alpha', chart: 'table', kind: 'project-trend', complete: false,
      reasons: ['widget-refused:alpha'],
      refused: 'the project-trend derivation is not ported to the browser in v1; render it with `manifest dashboard render`',
    },
  ],
}

afterEach(cleanup)

describe('dashboards as signed state with derived answers', () => {
  it('lists dashboards and opens one by keyboard-reachable button', () => {
    const onOpen = vi.fn()
    render(<main><DashboardsScreen dashboards={[summary]} evidence={evidence} busy={false} onOpen={onOpen} onPublish={vi.fn()} onUpdate={vi.fn()} onDelete={vi.fn()} /></main>)
    fireEvent.click(screen.getByRole('button', { name: 'Delivery' }))
    expect(onOpen).toHaveBeenCalledWith(summary.coordinate)
  })

  it('publishes through the typed editor, with CAS from the selected revision', () => {
    const onUpdate = vi.fn()
    render(<main><DashboardsScreen dashboards={[summary]} evidence={evidence} busy={false} onOpen={vi.fn()} onPublish={vi.fn()} onUpdate={onUpdate} onDelete={vi.fn()} /></main>)
    fireEvent.input(screen.getByTestId('dashboard-document'), { target: { value: '{}' } })
    fireEvent.input(screen.getByTestId('dashboard-select'), { target: { value: summary.coordinate } })
    fireEvent.click(screen.getByTestId('dashboard-publish'))
    expect(onUpdate).toHaveBeenCalledWith('{}', summary.eventId)
  })

  it('renders every widget with its table record, evidence badge, and stated refusals', () => {
    render(<main><DashboardDetailScreen render={renderModel} evidence={evidence} onBack={vi.fn()} onWindow={vi.fn()} /></main>)
    // A chart never ships without its tabular record.
    expect(screen.getByTestId('widget-chart')).not.toBeNull()
    expect(screen.getByTestId('widget-table')).toHaveTextContent('the tabular record this chart reads')
    // Signed velocity points say they are signed; the open tip says it is not.
    expect(screen.getByTestId('velocity-closed')).toHaveTextContent('closed (signed)')
    expect(screen.getByTestId('velocity-open')).toHaveTextContent('open (live count)')
    // A bounded-incomplete widget names its gaps.
    expect(screen.getByTestId('widget-incomplete')).toHaveTextContent('view-membership-unsettled:task-x')
    // A refused widget states itself without hiding the other three.
    expect(screen.getByTestId('widget-refused')).toHaveTextContent('not ported to the browser in v1')
    expect(screen.getAllByTestId('dashboard-widget')).toHaveLength(4)
  })

  for (const width of [1280, 360]) {
    it(`passes axe at ${width}px`, async () => {
      Object.defineProperty(window, 'innerWidth', { value: width, configurable: true })
      render(
        <main>
          <DashboardsScreen dashboards={[summary]} evidence={evidence} busy={false} onOpen={vi.fn()} onPublish={vi.fn()} onUpdate={vi.fn()} onDelete={vi.fn()} />
          <DashboardDetailScreen render={renderModel} evidence={evidence} onBack={vi.fn()} onWindow={vi.fn()} />
        </main>,
      )
      const results = await runAxe(document.body)
      expect(results.violations, formatAxeViolations(results)).toEqual([])
    })
  }
})
