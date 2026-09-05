/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { EMPTY_SETTINGS } from '../app/settings-client'
import { runAxe, formatAxeViolations } from '../test/a11y'
import { SettingsView } from './SettingsView'
import type { SettingsSection } from '../app/route-sections'

const evidence = { coverage: 'stale' as const, offline: true, reasons: ['relay-unreachable' as const], relays: ['wss://relay'], relaysAnswering: ['wss://relay'], filterDigests: ['f'], lastSuccessAt: 1, highWaterCreatedAt: 1 }
const base = (section: SettingsSection, overrides = {}) => ({
  settings: EMPTY_SETTINGS, section, signer: null, error: null, signerError: null, evidence,
  diagnostics: { rawEvents: 2, coverage: 1, taskProjections: 3, entityProjections: 4, inbox: 0, queue: 1, databaseVersion: 2, projectionVersion: 2 },
  relayHealth: [{ relay: 'wss://relay', phase: 'subscribed' as const, attempt: 0, nextAttemptAt: null, lastMessageAt: 1, lastEOSEAt: 1, activeFilterDigests: ['f'], settledFilterDigests: ['f'], openGapCodes: [], lastErrorCode: null }],
  queue: [{ queueId: 'q', cliOperation: 'task.update', method: 'task/update', resourceId: 't', state: 'signed', attempts: 0, ambiguous: false, error: null, supersededBy: null, rebasedFrom: null, createdAt: 1 }],
  shellState: { lifecycle: 'ready' as const, offline: true, error: null }, status: null,
  onNavigate: vi.fn(), onSave: vi.fn(), onConnectNip07: vi.fn(), onConnectNip46: vi.fn(), onDisconnect: vi.fn(), onExport: vi.fn(), onReset: vi.fn(), onApplyUpdate: vi.fn(), ...overrides,
})
afterEach(cleanup)

describe('complete accessible settings', () => {
  it('supports keyboard section navigation and secret-clearing NIP-46 input', () => {
    const props = base('identity'); const { rerender } = render(<SettingsView {...props} />)
    const tab = screen.getByRole('tab', { name: 'Identity and signer' }); fireEvent.keyDown(tab, { key: 'ArrowRight' })
    expect(props.onNavigate).toHaveBeenCalledWith('connection')
    const input = screen.getByTestId('bunker-input') as HTMLInputElement
    fireEvent.input(input, { target: { value: 'bunker://abc?secret=sentinel' } }); fireEvent.click(screen.getByTestId('connect-nip46'))
    expect(props.onConnectNip46).toHaveBeenCalledWith('bunker://abc?secret=sentinel')
    expect(input.value).toBe('')
    rerender(<SettingsView {...base('connection')} />)
    expect(screen.getByTestId('save-settings')).toBeTruthy()
  })
  it('keeps socket connection wording separate from repository completeness', () => {
    render(<SettingsView {...base('evidence')} />)
    expect(screen.getByText(/Connected describes only the socket/)).toBeTruthy()
    const summary = screen.getAllByText(/wss:\/\/relay/).at(-1) as HTMLElement
    expect(summary.closest('summary')?.tabIndex).toBe(0)
    fireEvent.click(summary)
    expect(screen.getByText('Active filter digests').nextElementSibling?.textContent).toBe('f')
    expect(screen.getByTestId('evidence-panel').getAttribute('data-coverage')).toBe('stale')
  })
  it('uses distinct confirmed reset scopes', () => {
    const props = base('storage'); render(<SettingsView {...props} />)
    fireEvent.click(screen.getByRole('button', { name: 'Reset disposable projections' }))
    expect(screen.getByRole('dialog').textContent).toContain('Signed queue entries are preserved')
    fireEvent.click(screen.getByRole('button', { name: 'Confirm reset' }))
    expect(props.onReset).toHaveBeenCalledWith('projections')
    fireEvent.click(screen.getByRole('button', { name: 'Delete all local data' }))
    expect(screen.getByRole('dialog').textContent).toContain('durable signed queue')
  })
  it.each(['identity','connection','evidence','appearance','storage','service-worker','queue'] as const)('passes axe for %s at desktop and narrow widths', async (section) => {
    for (const width of [1280, 360]) {
      Object.defineProperty(window, 'innerWidth', { value: width, configurable: true })
      const view = render(<SettingsView {...base(section)} />)
      const result = await runAxe(view.container)
      expect(result.violations, formatAxeViolations(result)).toEqual([])
      view.unmount()
    }
  })
})
