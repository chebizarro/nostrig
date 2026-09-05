/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { runAxe, formatAxeViolations } from '../../test/a11y'
import type { BoardModel, BoardTask } from '../../worker/messages'
import { Board } from './board'

const evidence = { coverage: 'complete' as const, reasons: [], relays: [], relaysAnswering: [], filterDigests: [], lastSuccessAt: 1, highWaterCreatedAt: 1 }
const task = {
  taskId: 'task-1', displayLabel: 'task-1', title: 'Task one', checkpointEventId: 'c'.repeat(64), workflowStateId: 'todo',
} as BoardTask
const model: BoardModel = {
  kind: 'workflow', name: 'Workflow board', sourceRevision: 'e'.repeat(64), tasks: [task], unknownTaskIds: [], truncated: false,
  count: { value: 1, qualification: 'proven', reasons: [] }, evidence,
  workflowStates: [
    { id: 'todo', name: 'Todo', category: 'unstarted', disabled: false },
    { id: 'doing', name: 'Doing', category: 'started', disabled: false },
  ],
  columns: [
    { id: 'todo', name: 'Todo', category: 'unstarted', disabled: false, unresolved: false, taskIds: ['task-1'], count: { value: 1, qualification: 'proven', reasons: [] } },
    { id: 'doing', name: 'Doing', category: 'started', disabled: false, unresolved: false, taskIds: [], count: { value: 0, qualification: 'proven', reasons: [] } },
  ],
}

afterEach(cleanup)

describe('accessible board movement', () => {
  it('uses the same task and target for keyboard and pointer movement', async () => {
    const keyboard = vi.fn()
    const first = render(<Board model={model} evidence={evidence} intents={[]} onOpen={vi.fn()} onPlanMove={keyboard} />)
    fireEvent.click(screen.getByRole('button', { name: 'Move task-1' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus())
    fireEvent.click(screen.getByRole('button', { name: 'Sign move' }))
    expect(keyboard).toHaveBeenCalledWith(task, 'doing')
    first.unmount()

    const pointer = vi.fn()
    render(<Board model={model} evidence={evidence} intents={[]} onOpen={vi.fn()} onPlanMove={pointer} />)
    const target = screen.getByRole('heading', { name: 'Doing' }).closest('section') as HTMLElement
    fireEvent.drop(target, { dataTransfer: { getData: () => 'task-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Sign move' }))
    expect(pointer).toHaveBeenCalledWith(task, 'doing')
    expect(pointer.mock.calls[0]).toEqual(keyboard.mock.calls[0])
  })

  it('keeps a pending move visibly on the original card and passes axe for board and dialog', async () => {
    render(<main><Board model={model} evidence={evidence} intents={[{ id: 'q1', queueId: 'q1', kind: 'board-move', taskId: 'task-1', targetStateId: 'doing', targetStateName: 'Doing', label: 'Move task-1 to Doing', phase: 'acknowledged', createdAt: 1 }]} onOpen={vi.fn()} onPlanMove={vi.fn()} /></main>)
    expect(screen.getByTestId('task-card')).toHaveTextContent('still shown in its observed column')
    expect(screen.getByTestId('board-move-ghost')).toHaveTextContent('NON-COUNTING')
    expect(screen.getAllByTestId('board-count').map((node) => node.textContent)).toEqual(['1 task', '0 tasks'])
    expect(screen.getByTestId('board-move-ghost')).toHaveAttribute('tabindex', '0')
    let results = await runAxe(document.body)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
    fireEvent.click(screen.getByRole('button', { name: 'Move task-1' }))
    results = await runAxe(document.body)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})
