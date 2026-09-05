/** @vitest-environment jsdom */
import { cleanup, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { formatAxeViolations, runAxe } from '../../test/a11y'
import { CustomersScreen } from './customers-screen'
import { IntakeDetail } from '../triage/intake-detail'
import type { CustomerDirectoryModel } from '../../domain/entities/customer-directory-types'
import type { IntakeQueueItem } from '../../domain/entities/intake-types'

const evidence = { coverage: 'complete' as const, offline: false, reasons: [], relays: ['wss://relay'], relaysAnswering: ['wss://relay'], filterDigests: ['f'], lastSuccessAt: 1, highWaterCreatedAt: 1_700_000_500 }

const customer = {
  coordinate: '30910:a:customer:repo:acme',
  sourceEventId: 'e'.repeat(64),
  customer: {
    schema: 'manifest.customer.v1', id: 'acme', customer_coordinate: '30910:a:customer:repo:acme',
    repository: 'repo', policy: 'policy', policy_event_id: 'f'.repeat(64), action: 'create' as const,
    name: 'Acme', tier: 'strategic',
    request_links: [{ kind: 'intake' as const, ref: 'intake-1' }],
  },
}

const visible: CustomerDirectoryModel = {
  visible: true, reason: null, count: 1, rows: [customer],
  slaTiers: [{ tier: 'strategic', response_seconds: 600, resolution_seconds: 7200 }],
  slaPolicyEventId: 'd'.repeat(64),
  requests: [{
    coordinate: 'intake-1', title: 'Sync is slow', state: 'new', submittedAt: 1_700_000_000,
    customer: 'acme', tier: 'strategic',
    clocks: { respondBy: 1_700_000_600, resolveBy: 1_700_007_200, response: 'open', resolution: 'open' },
  }],
  evaluatedAt: 1_700_000_500,
}

afterEach(cleanup)

describe('customer directory screen', () => {
  it('discloses neither rows nor counts to an ungranted identity', () => {
    const hidden: CustomerDirectoryModel = { visible: false, reason: 'identity holds no active grant for this repository', count: 0, rows: [], slaTiers: null, slaPolicyEventId: null, requests: [], evaluatedAt: 0 }
    render(<CustomersScreen model={hidden} evidence={evidence} onOpenCustomer={vi.fn()} onOpenIntake={vi.fn()} />)
    expect(screen.getByRole('status')).toHaveTextContent('Neither rows nor counts are disclosed')
    expect(screen.getByRole('heading', { name: 'Customers' })).toBeVisible()
    expect(document.body.textContent).not.toMatch(/\d+ customer/)
    expect(screen.queryByRole('list', { name: 'Customer directory' })).toBeNull()
    expect(document.body.textContent).not.toContain('Acme')
  })

  it('lists customers with tier badges and opens the detail with qualified clocks and the CLI report boundary', () => {
    const open = vi.fn()
    const { rerender } = render(<CustomersScreen model={visible} evidence={evidence} onOpenCustomer={open} onOpenIntake={vi.fn()} />)
    expect(screen.getByRole('list', { name: 'Customer directory' })).toHaveTextContent('Acme')
    expect(screen.getByLabelText('Tier strategic')).toHaveTextContent('strategic')
    rerender(<CustomersScreen model={visible} evidence={evidence} customerId="acme" onOpenCustomer={open} onOpenIntake={vi.fn()} />)
    expect(screen.getByRole('table', { name: 'Requests attributed to Acme' })).toHaveTextContent('Sync is slow')
    expect(document.body.textContent).toContain('manifest customer report')
    expect(document.body.textContent).toContain('does not fake one')
  })

  it('is axe-clean in list and detail states', async () => {
    const { rerender, container } = render(<main><CustomersScreen model={visible} evidence={evidence} onOpenCustomer={vi.fn()} onOpenIntake={vi.fn()} /></main>)
    expect(formatAxeViolations(await runAxe(container))).toBe('')
    rerender(<main><CustomersScreen model={visible} evidence={evidence} customerId="acme" onOpenCustomer={vi.fn()} onOpenIntake={vi.fn()} /></main>)
    expect(formatAxeViolations(await runAxe(container))).toBe('')
  })
})

describe('intake conversation anchors', () => {
  it('renders safe outbound anchors and the qualified SLA block', () => {
    const item: IntakeQueueItem = {
      coordinate: 'intake-1', title: 'Sync is slow', submitter: 'a'.repeat(64), currentRevision: 'b'.repeat(64),
      fold: {
        fold: {
          coordinate: 'intake-1', has_request: true, state: 'new',
          baseline: { disposition: 'admitted', mode: 'anyone', policy_event_id: 'f'.repeat(64), submitter_is_writer: false },
          baseline_resolved: true, disposition: 'admitted', sla: { applies: false, settled: true },
          completeness: { request_observed: true, admission_resolved: true, configuration_resolved: true, decisions_settled: true, template_deferred: false },
        },
        dispositions: {}, reasons: {},
      },
      sla: { customer: 'acme', tier: 'strategic', clocks: { respondBy: 1_700_000_600, resolveBy: 1_700_007_200, response: 'open', resolution: 'open' } },
      conversation: [{ reference_id: 'c'.repeat(64), reference: { kind: 'slack', label: 'Support thread', url: 'https://support.slack.com/archives/C42/p7' } }],
    }
    render(<IntakeDetail item={item} evidence={evidence} canTriage={false} onBack={vi.fn()} onAction={vi.fn()} />)
    const anchor = screen.getByRole('link', { name: 'Support thread' })
    expect(anchor).toHaveAttribute('target', '_blank')
    expect(anchor).toHaveAttribute('rel', 'noopener noreferrer')
    expect(anchor).toHaveAttribute('href', 'https://support.slack.com/archives/C42/p7')
    expect(document.body.textContent).toContain('never fetches these URLs')
    expect(screen.getByText('Customer SLA')).toBeVisible()
    expect(document.body.textContent).toContain('derived by the notification worker')
  })
})
