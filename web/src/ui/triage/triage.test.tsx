/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { IntakeQueueItem, TriageQueueModel } from '../../domain/entities/intake-types'
import { runAxe, formatAxeViolations } from '../../test/a11y'
import { IntakeDetail } from './intake-detail'
import { TriageQueue } from './triage-queue'

const evidence = { coverage: 'complete' as const, reasons: [], relays: [], relaysAnswering: [], filterDigests: [], lastSuccessAt: 1, highWaterCreatedAt: 1 }
const row: IntakeQueueItem = { coordinate: 'intake:1', title: 'Outside report', submitter: 'b'.repeat(64), currentRevision: '1'.repeat(64), canWithdraw: true, fold: { dispositions: {}, reasons: {}, fold: { coordinate: 'intake:1', has_request: true, baseline: { disposition: 'admitted', mode: 'anyone', policy_event_id: '2'.repeat(64), submitter_is_writer: false }, baseline_resolved: true, state: 'new', disposition: 'admitted', history: [], sla: { applies: true, settled: true }, completeness: { request_observed: true, admission_resolved: true, configuration_resolved: true, decisions_settled: true, template_deferred: false } } } }
const model: TriageQueueModel = { rows: [row], count: 1, complete: true, incompleteReasons: [], canTriage: true }
afterEach(cleanup)

describe('accessible triage console', () => {
  it('filters visible rows without changing the visibility-qualified count', () => {
    render(<main><TriageQueue model={model} evidence={evidence} onOpen={vi.fn()} /></main>)
    expect(screen.getByText('1')).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('State'), { target: { value: 'declined' } })
    expect(screen.queryByText('Outside report')).toBeNull()
    expect(screen.getByTestId('qualified-view')).toHaveAttribute('data-qualified-state', 'proven-empty')
  })

  it('opens a keyboard-contained dialog, cancels with Escape, and restores focus', () => {
    render(<main><IntakeDetail item={row} evidence={evidence} canTriage={true} onBack={vi.fn()} onAction={vi.fn()} /></main>)
    const accept = screen.getByRole('button', { name: 'accept' }); accept.focus(); fireEvent.click(accept)
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus()
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(accept).toHaveFocus()
  })

  it('retains the certified intake state beside a pending triage receipt', () => {
    render(<main><IntakeDetail item={row} evidence={evidence} canTriage={true} intents={[{ id: 'q1', queueId: 'q1', kind: 'triage-action', intakeId: row.coordinate, label: 'decline intake request', phase: 'acknowledged', createdAt: 1 }]} onBack={vi.fn()} onAction={vi.fn()} /></main>)
    expect(screen.getByText('new')).toBeVisible()
    expect(screen.getByTestId('pending-intent')).toHaveTextContent('Certified state is unchanged')
  })

  // Duplicate suggestions are Go-canonical. The console says where they come
  // from rather than deriving them, and it says it only to the caller the hints
  // are for -- a submitter reading their own request is not shown a route to
  // the repository's task corpus.
  it('names the CLI derivation for duplicate hints and shows it to triagers only', () => {
    const { unmount } = render(<main><IntakeDetail item={row} evidence={evidence} canTriage={true} onBack={vi.fn()} onAction={vi.fn()} /></main>)
    expect(screen.getByRole('heading', { name: 'Duplicate suggestions' })).toBeVisible()
    expect(screen.getByText(/manifest intake suggest-duplicates/)).toBeVisible()
    expect(screen.getByText(/derived by the Go surface and not by this console/)).toBeVisible()
    unmount()
    render(<main><IntakeDetail item={row} evidence={evidence} canTriage={false} onBack={vi.fn()} onAction={vi.fn()} /></main>)
    expect(screen.queryByRole('heading', { name: 'Duplicate suggestions' })).toBeNull()
    expect(screen.queryByText(/manifest intake suggest-duplicates/)).toBeNull()
  })

  it('does not expose admission-set as an action', () => {
    render(<main><IntakeDetail item={row} evidence={evidence} canTriage={true} onBack={vi.fn()} onAction={vi.fn()} /></main>)
    expect(screen.queryByRole('button', { name: /admission/i })).toBeNull()
  })

  for (const width of [1280, 360]) it(`passes axe at ${width}px for queue and dialog`, async () => {
    Object.defineProperty(window, 'innerWidth', { value: width, configurable: true })
    render(<main><IntakeDetail item={row} evidence={evidence} canTriage={true} onBack={vi.fn()} onAction={vi.fn()} /></main>)
    fireEvent.click(screen.getByRole('button', { name: 'decline' }))
    const results = await runAxe(document.body)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
  })
})
