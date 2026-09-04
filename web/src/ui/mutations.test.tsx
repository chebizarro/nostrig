/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { CommentForm, CreateTaskForm, QueueView, TransitionControl } from './mutations'
import type { QueueEntrySummary, TaskSummary } from '../worker/messages'

afterEach(cleanup)

const task: TaskSummary = {
  taskId: 'task-1',
  displayLabel: 'task-1',
  aliasStanding: 'certified',
  certifiedAlias: null,
  otherAliases: [],
  title: 'a task',
  status: 'open',
  statusCategory: 'unstarted',
  workflowStateId: null,
  assignee: null,
  cycleId: null,
  projectIds: [],
  updatedAt: null,
  completeness: 'bounded_incomplete',
  completenessReason: 'checkpoint',
  foldSource: 'checkpoint-only',
  conflictCount: 0,
  pendingOperationCount: 0,
}

function entry(overrides: Partial<QueueEntrySummary> = {}): QueueEntrySummary {
  return {
    queueId: 'q-1',
    cliOperation: 'task-comment-add',
    method: 'task/comment-add',
    resourceId: 'task-1',
    state: 'pending',
    attempts: 0,
    ambiguous: false,
    error: null,
    supersededBy: null,
    rebasedFrom: null,
    createdAt: 1,
    ...overrides,
  }
}

describe('the mutation surface', () => {
  it('says a create cannot ask for a display alias', () => {
    render(<CreateTaskForm disabled={false} disabledReason={null} onCreate={vi.fn()} />)
    expect(screen.getByTestId('create-task-form')).toHaveTextContent(
      'scarce name only the coordinator allocates',
    )
  })

  it('submits a create with the canonical id the operator proposed', () => {
    const onCreate = vi.fn()
    render(<CreateTaskForm disabled={false} disabledReason={null} onCreate={onCreate} />)
    fireEvent.input(screen.getByTestId('create-task-id'), { target: { value: 'task-9' } })
    fireEvent.input(screen.getByTestId('create-title'), { target: { value: 'new work' } })
    fireEvent.submit(screen.getByTestId('create-task-form'))
    expect(onCreate).toHaveBeenCalledWith({ taskId: 'task-9', title: 'new work', description: '' })
  })

  it('explains why a transition cannot be queued, rather than hiding the control', () => {
    // Hiding it leaves somebody wondering where it went; enabling it would let
    // them believe an authority decision had been accepted.
    render(
      <TransitionControl task={task} states={[]} online={false} disabled={false} onTransition={vi.fn()} />,
    )
    expect(screen.getByTestId('transition-offline')).toHaveTextContent('authority decision')
    expect(screen.getByTestId('transition-submit')).toBeDisabled()
  })

  it('enables a transition when a coordinator is reachable', () => {
    render(
      <TransitionControl task={task} states={[]} online disabled={false} onTransition={vi.fn()} />,
    )
    expect(screen.getByTestId('transition-submit')).not.toBeDisabled()
    expect(screen.queryByTestId('transition-offline')).toBeNull()
  })

  it('lets a comment be written whether or not a relay is reachable', () => {
    const onComment = vi.fn()
    render(<CommentForm disabled={false} onComment={onComment} />)
    fireEvent.input(screen.getByTestId('comment-body'), { target: { value: 'noted' } })
    fireEvent.submit(screen.getByTestId('comment-form'))
    expect(onComment).toHaveBeenCalledWith('noted')
  })
})

describe('the outbox', () => {
  it('says a queued entry is an intent, not an outcome', () => {
    render(<QueueView entries={[entry()]} onFlush={vi.fn()} onRebase={vi.fn()} busy={false} />)
    expect(screen.getByRole('heading', { name: 'Outbox' }).parentElement?.parentElement).toHaveTextContent(
      'signed intents, not outcomes',
    )
    expect(screen.getByTestId('queue-row')).toHaveTextContent('no authoritative response yet')
  })

  it('distinguishes acknowledged from proven', () => {
    render(
      <QueueView entries={[entry({ state: 'published' })]} onFlush={vi.fn()} onRebase={vi.fn()} busy={false} />,
    )
    expect(screen.getByTestId('queue-row')).toHaveTextContent('not yet proven here')
  })

  it('says an ambiguous entry is not resubmitted on its own', () => {
    render(
      <QueueView
        entries={[entry({ ambiguous: true, error: 'no response before the timeout' })]}
        onFlush={vi.fn()}
        onRebase={vi.fn()}
        busy={false}
      />,
    )
    expect(screen.getByTestId('queue-ambiguous')).toHaveTextContent('not resubmitted')
  })

  it('offers a rebase only for a conflict that has not already been superseded', () => {
    const onRebase = vi.fn()
    const { unmount } = render(
      <QueueView
        entries={[entry({ state: 'conflicted', error: 'stale base revision' })]}
        onFlush={vi.fn()}
        onRebase={onRebase}
        busy={false}
      />,
    )
    fireEvent.click(screen.getByTestId('rebase'))
    expect(onRebase).toHaveBeenCalledWith('q-1')
    unmount()

    render(
      <QueueView
        entries={[entry({ state: 'conflicted', supersededBy: 'q-2' })]}
        onFlush={vi.fn()}
        onRebase={onRebase}
        busy={false}
      />,
    )
    expect(screen.queryByTestId('rebase')).toBeNull()
  })

  it('shows nothing waiting rather than an empty table', () => {
    render(<QueueView entries={[]} onFlush={vi.fn()} onRebase={vi.fn()} busy={false} />)
    expect(screen.getByTestId('queue-empty')).toBeTruthy()
  })
})
