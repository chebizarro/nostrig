/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { TaskWorkspace } from '../../worker/messages'
import { formatAxeViolations, runAxe } from '../../test/a11y'
import { TaskWorkspaceView } from './task-workspace'

const evidence = {
  coverage: 'complete' as const, reasons: [], relays: [], relaysAnswering: [], filterDigests: [],
  lastSuccessAt: 1, highWaterCreatedAt: 1,
}

function workspace(overrides: Partial<TaskWorkspace> = {}): TaskWorkspace {
  return {
    generationId: 'generation',
    checkpointEventId: 'c'.repeat(64),
    suggestedBranchName: 'manifest/task-task-one-0123abcd',
    stateInfo: { completeness: 'bounded_incomplete', applied_count: 1, pending_count: 0, rejected_count: 0 },
    frontier: ['1'.repeat(64)],
    conflicts: [],
    timeline: [{
      eventId: '1'.repeat(64), createdAt: 10, signer: 'a'.repeat(64), actorRoot: 'a'.repeat(64),
      operation: { op: 'field/set' }, outcome: 'applied', parents: [], summary: 'field/set title — applied',
    }],
    historyBeforeCheckpointAvailable: false,
    relationships: { parentId: null, projectIds: [], cycleId: null, dependsOn: [], dependencies: [], duplicateOf: null, supersededBy: null },
    evidence,
    task: {
      taskId: 'task-1', title: 'Task one', displayLabel: 'task-1', aliasStanding: 'canonical', otherAliases: [],
      status: 'open', statusCategory: 'unstarted', assignee: null, state: {},
    },
    ...overrides,
  } as TaskWorkspace
}

const conflict = {
  kind: 'scalar' as const,
  field: 'title',
  winner: { event_id: '1'.repeat(64), signer: 'a'.repeat(64), created_at: 10, operation: 'field/set' as const },
  loser: { event_id: '2'.repeat(64), signer: 'b'.repeat(64), created_at: 10, operation: 'field/set' as const },
  winner_value: 'winner', loser_value: 'loser',
}

const automatic = () => ({
  winner: { automatic: true, reason: null }, loser: { automatic: true, reason: null },
})

afterEach(cleanup)

describe('TaskWorkspaceView accessibility', () => {
  it('uses arrow keys to move tabs and exposes the checkpoint history boundary', () => {
    render(<TaskWorkspaceView workspace={workspace()} taskId="task-1" evidence={evidence} onBack={vi.fn()} availabilityFor={automatic} onResolve={vi.fn()} />)
    const summary = screen.getByRole('tab', { name: 'Summary' })
    summary.focus()
    fireEvent.keyDown(summary, { key: 'ArrowRight' })
    expect(screen.getByRole('tab', { name: 'Activity' })).toHaveFocus()
    expect(screen.getByTestId('timeline-boundary')).toHaveTextContent('not a complete timeline')
  })

  it('offers the Worker-derived branch suggestion as a copy-only control', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    render(<TaskWorkspaceView workspace={workspace()} taskId="task-1" evidence={evidence} onBack={vi.fn()} availabilityFor={automatic} onResolve={vi.fn()} />)
    expect(screen.queryByRole('textbox', { name: /branch/i })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Copy suggested branch name' }))
    await waitFor(() => expect(writeText).toHaveBeenCalledWith('manifest/task-task-one-0123abcd'))
    expect(screen.getByRole('status')).toHaveTextContent('Branch name copied')
  })

  it('shows winner and loser provenance and hides automatic actions for unsupported conflicts', () => {
    render(<TaskWorkspaceView workspace={workspace({ conflicts: [{ ...conflict, kind: 'dependency-edge' }] })} taskId="task-1" evidence={evidence} onBack={vi.fn()} availabilityFor={() => ({ winner: { automatic: false, reason: 'no registry operation' }, loser: { automatic: false, reason: 'no registry operation' } })} onResolve={vi.fn()} />)
    fireEvent.click(screen.getByRole('tab', { name: 'Conflicts' }))
    expect(screen.getByTestId('conflict-list')).toHaveTextContent('Certified winner')
    expect(screen.getByTestId('conflict-list')).toHaveTextContent('Retained loser')
    expect(screen.queryByRole('button', { name: 'Plan resolution' })).toBeNull()
    expect(screen.getByTestId('manual-conflict')).toBeVisible()
  })

  it('labels current and requested values while retaining certified conflicts', () => {
    const intents = [
      { id: 'q1', queueId: 'q1', kind: 'field-change' as const, taskId: 'task-1', field: 'title', requestedValue: 'Requested title', label: 'Change title', phase: 'acknowledged' as const, createdAt: 1 },
      { id: 'q2', queueId: 'q2', kind: 'conflict-resolution' as const, taskId: 'task-1', field: 'title', requestedValue: 'loser', label: 'Resolve title conflict', phase: 'publishing' as const, createdAt: 2 },
    ]
    render(<TaskWorkspaceView workspace={workspace({ conflicts: [conflict] })} taskId="task-1" evidence={evidence} intents={intents} onBack={vi.fn()} availabilityFor={automatic} onResolve={vi.fn()} />)
    expect(screen.getAllByText('Current certified title')[0]).toBeVisible()
    expect(screen.getAllByTestId('requested-field-value')[0]).toHaveTextContent('Requested title')
    fireEvent.click(screen.getByRole('tab', { name: 'Conflicts' }))
    expect(screen.getByTestId('conflict-list')).toHaveTextContent('Certified winner')
    expect(screen.getByTestId('conflict-list')).toHaveTextContent('Pending receipt')
  })

  it('focuses the conflict dialog, closes with Escape, and passes axe', async () => {
    render(<main><TaskWorkspaceView workspace={workspace({ conflicts: [conflict] })} taskId="task-1" evidence={evidence} onBack={vi.fn()} availabilityFor={automatic} onResolve={vi.fn()} /></main>)
    fireEvent.click(screen.getByRole('tab', { name: 'Conflicts' }))
    const opener = screen.getByRole('button', { name: 'Plan resolution' })
    opener.focus()
    fireEvent.click(opener)
    const dialog = screen.getByRole('dialog')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus())
    const results = await runAxe(document.body)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
    const submit = screen.getByRole('button', { name: 'Sign resolution' })
    submit.focus()
    fireEvent.keyDown(submit, { key: 'Tab' })
    expect(screen.getByRole('radio', { name: /winner:/ })).toHaveFocus()
    fireEvent.keyDown(dialog, { key: 'Escape' })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(opener).toHaveFocus()
  })
})
