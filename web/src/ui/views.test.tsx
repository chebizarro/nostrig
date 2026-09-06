/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { BoardView, InboxView, ScopeListView, TaskDetailView, TaskListView } from './views'
import type { FreshnessEvidence } from '../domain/store/evidence'
import type { BoardResult, TaskDetail, TaskSummary } from '../worker/messages'

afterEach(cleanup)

function evidence(overrides: Partial<FreshnessEvidence> = {}): FreshnessEvidence {
  return {
    coverage: 'complete',
    reasons: [],
    relays: ['wss://relay.a'],
    relaysAnswering: ['wss://relay.a'],
    filterDigests: ['d'.repeat(64)],
    lastSuccessAt: 1_700_000_000_000,
    highWaterCreatedAt: 100,
    ...overrides,
  }
}

function summary(overrides: Partial<TaskSummary> = {}): TaskSummary {
  return {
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
    completenessReason: 'materialized from a signed checkpoint',
    foldSource: 'checkpoint-only',
    conflictCount: 0,
    pendingOperationCount: 0,
    ...overrides,
  }
}

describe('task list honesty', () => {
  it('qualifies a count that is not proven exhaustive', () => {
    render(
      <TaskListView
        tasks={[summary()]}
        evidence={evidence({ coverage: 'bounded_incomplete', reasons: ['no-eose'] })}
        onOpen={vi.fn()}
      />,
    )
    expect(screen.getByTestId('qualified-count')).toHaveTextContent('1 task so far')
    expect(screen.getByTestId('coverage')).toHaveAttribute('data-coverage', 'bounded_incomplete')
    expect(screen.getByTestId('evidence-gaps')).toHaveTextContent('no-eose')
  })

  it('does not qualify a count that is proven', () => {
    render(<TaskListView tasks={[summary()]} evidence={evidence()} onOpen={vi.fn()} />)
    expect(screen.getByTestId('qualified-count')).toHaveTextContent('1 task')
    expect(screen.getByTestId('qualified-count')).not.toHaveTextContent('so far')
  })

  it('distinguishes nothing found from nothing proven', () => {
    const { unmount } = render(<TaskListView tasks={[]} evidence={evidence()} onOpen={vi.fn()} />)
    expect(screen.getByTestId('empty-state')).toHaveAttribute('data-unproven', 'false')
    expect(screen.getByTestId('empty-state')).toHaveTextContent('hold no task checkpoints')
    unmount()

    render(
      <TaskListView tasks={[]} evidence={evidence({ coverage: 'bounded_incomplete' })} onOpen={vi.fn()} />,
    )
    // An outage must never read as "the repository has no tasks".
    expect(screen.getByTestId('empty-state')).toHaveAttribute('data-unproven', 'true')
    expect(screen.getByTestId('empty-state')).toHaveTextContent('not a claim')
  })

  it('presents bounded_incomplete as the designed state rather than an error', () => {
    render(<TaskListView tasks={[summary()]} evidence={evidence()} onOpen={vi.fn()} />)
    const note = screen.getByTestId('task-completeness')
    expect(note).toHaveAttribute('data-completeness', 'bounded_incomplete')
    expect(note).toHaveTextContent('materialized from a signed checkpoint')
    expect(document.querySelector('.error')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('renders imported aliases as explicitly non-certified badges', () => {
    render(
      <TaskListView
        tasks={[summary({ otherAliases: ['LIN-123'] })]}
        evidence={evidence()}
        onOpen={vi.fn()}
      />,
    )
    expect(screen.getByTestId('imported-alias')).toHaveTextContent('LIN-123 · imported')
    expect(screen.getByTestId('imported-alias')).toHaveAttribute('title', 'imported alias, not a display name')
    expect(screen.queryByTestId('alias-standing')).toBeNull()
  })

  it('opens a task by its canonical id even when it shows an alias', () => {
    const onOpen = vi.fn()
    render(
      <TaskListView
        tasks={[summary({ displayLabel: 'team-a1b2c3d4', aliasStanding: 'certified' })]}
        evidence={evidence()}
        onOpen={onOpen}
      />,
    )
    fireEvent.click(screen.getByTestId('task-row'))
    expect(onOpen).toHaveBeenCalledWith('task-1')
  })

  it('labels a provisional alias as provisional and still shows the canonical id', () => {
    render(
      <TaskListView
        tasks={[summary({ displayLabel: 'team-a1b2c3d4', aliasStanding: 'provisional' })]}
        evidence={evidence()}
        onOpen={vi.fn()}
      />,
    )
    expect(screen.getByTestId('alias-standing')).toHaveTextContent('provisional')
    expect(screen.getByTestId('canonical-id')).toHaveTextContent('task-1')
  })
})

describe('task detail', () => {
  const detail: TaskDetail = {
    ...summary({ displayLabel: 'team-a1b2c3d4', aliasStanding: 'certified', certifiedAlias: 'team-a1b2c3d4' }),
    state: { id: 'task-1', title: 'a task', status: 'open', status_category: 'unstarted' },
    frontier: ['a'.repeat(64)],
    frontierDigest: 'f'.repeat(64),
    compatibilityRevision: 'c'.repeat(64),
    sourceEventId: 'e'.repeat(64),
    sourceCreatedAt: 100,
    conflicts: [],
    pendingOperations: [],
  }

  it('shows the checkpoint it was read from and what that bounds', () => {
    render(<TaskDetailView task={detail} taskId="task-1" evidence={evidence()} onBack={vi.fn()} />)
    expect(screen.getByTestId('task-evidence')).toHaveTextContent('latest signed checkpoint')
    expect(screen.getByTestId('task-detail')).toHaveTextContent('task-1')
  })

  it('surfaces retained conflict losers and pending operations', () => {
    const winner = '1'.repeat(64)
    const loser = '2'.repeat(64)
    const pendingId = '3'.repeat(64)
    const parent = '4'.repeat(64)
    const rich: TaskDetail = {
      ...detail,
      foldSource: 'checkpoint-tail',
      conflictCount: 1,
      pendingOperationCount: 1,
      conflicts: [{ field: 'description', winner_event_id: winner, loser_event_id: loser }],
      pendingOperations: [{
        context: {
          event_id: pendingId,
          signer: '5'.repeat(64),
          created_at: 200,
          operation: {
            schema: 'manifest.operation.v1', domain: 'task', op: 'field/set',
            repository: 'repo', task_id: 'task-1', policy: 'policy', policy_event_id: '6'.repeat(64),
            parents: [parent], field: 'assignee', value: 'alice',
          },
        },
        parents: [parent],
        missing_parents: [parent],
      }],
    }
    render(<TaskDetailView task={rich} taskId="task-1" evidence={evidence()} onBack={vi.fn()} />)
    expect(screen.getByTestId('task-conflicts')).toHaveTextContent(loser)
    expect(screen.getByTestId('task-pending-operations')).toHaveTextContent(parent)
    expect(screen.getByTestId('task-evidence')).toHaveTextContent('operation-stream gap')
  })

  it('says a task was never observed rather than that it does not exist', () => {
    render(<TaskDetailView task={null} taskId="task-9" evidence={evidence()} onBack={vi.fn()} />)
    expect(screen.getByTestId('task-unobserved')).toHaveTextContent('not the same as the task not existing')
  })
})

describe('board', () => {
  const board: BoardResult = {
    columnSource: 'workflow-configuration',
    columns: [
      { id: 'todo', name: 'Todo', category: 'unstarted', disabled: false, taskIds: ['task-1'] },
      { id: 'doing', name: 'Doing', category: 'started', disabled: false, taskIds: [] },
    ],
    unmapped: ['task-2'],
    tasks: [summary(), summary({ taskId: 'task-2', displayLabel: 'task-2' })],
  }

  it('renders the signed pipeline in its own order', () => {
    render(<BoardView board={board} evidence={evidence()} onOpen={vi.fn()} />)
    const columns = screen.getAllByTestId('board-column')
    expect(columns.map((column) => column.querySelector('h3')?.textContent)).toEqual(['Todo', 'Doing'])
  })

  it('lists an unplaceable task instead of dropping it', () => {
    render(<BoardView board={board} evidence={evidence()} onOpen={vi.fn()} />)
    expect(screen.getByTestId('board-unmapped')).toHaveTextContent('task-2')
  })

  it('admits when the columns are a fallback rather than the repository pipeline', () => {
    render(
      <BoardView
        board={{ ...board, columnSource: 'status-category-fallback' }}
        evidence={evidence()}
        onOpen={vi.fn()}
      />,
    )
    expect(screen.getByTestId('board-fallback')).toHaveTextContent('No signed workflow configuration')
  })
})

describe('scope views', () => {
  it('admits when an entity payload was not fully read', () => {
    render(
      <ScopeListView
        heading="Projects"
        noun="project"
        scopes={[
          {
            coordinate: '30910:x:project:y:z',
            entityId: 'roadmap',
            name: null,
            description: null,
            payloadComplete: false,
            taskCount: 0,
            extra: { status: null },
          },
        ]}
        evidence={evidence()}
      />,
    )
    expect(screen.getByTestId('scope-partial')).toBeTruthy()
    expect(screen.getByTestId('scope-row')).toHaveTextContent('roadmap')
  })
})

describe('inbox', () => {
  it('asks for a signer instead of silently fetching nothing', () => {
    render(<InboxView entries={[]} evidence={evidence()} authenticated={false} />)
    expect(screen.getByTestId('inbox-unauthenticated')).toHaveTextContent('no relay has been told who you are')
    expect(screen.queryByTestId('evidence-panel')).toBeNull()
  })

  it('says these are received deliveries and that derivation will coalesce', () => {
    render(
      <InboxView
        entries={[{ idempotencyKey: 'k'.repeat(64), source: 'received', createdAt: 1, opened: false }]}
        evidence={evidence()}
        authenticated
      />,
    )
    expect(screen.getByTestId('inbox-derivation')).toHaveTextContent('same idempotency key')
    expect(screen.getAllByTestId('inbox-row')).toHaveLength(1)
  })
})
