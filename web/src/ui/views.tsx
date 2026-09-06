import { CoverageBadge, EmptyState, EvidencePanel, QualifiedCount } from './Evidence'
import { TaskIdentityLabel } from './TaskIdentityLabel'
import { QualifiedView, qualifiedEmptyState } from './components/qualified-view'
import type { FreshnessEvidence } from '../app/view-models'
import type {
  BoardResult,
  InboxEntry,
  ScopeSummary,
  TaskDetail,
  TaskSummary,
} from '../worker/messages'

/**
 * The foundation read views.
 *
 * They are function over polish on purpose -- Phase 3 owns the product surface.
 * What is not deferred is honesty: every list carries its verdict, every count
 * says whether it is exhaustive, every task shows how far its own state can be
 * relied on, and no empty state claims absence when it only has silence.
 */

function TaskCompletenessNote({ task }: { task: TaskSummary }) {
  return (
    <span class="task-completeness" data-testid="task-completeness" data-completeness={task.completeness}>
      {task.completeness === 'complete' ? 'complete' : task.completeness.replace('_', ' ')}
      <span class="task-completeness-why"> — {task.completenessReason}</span>
    </span>
  )
}

export function TaskListView({
  tasks,
  evidence,
  onOpen,
}: {
  tasks: readonly TaskSummary[]
  evidence: FreshnessEvidence
  onOpen: (taskId: string) => void
}) {
  return (
    <section aria-labelledby="tasks-heading">
      <header class="view-header">
        <h2 data-route-heading id="tasks-heading">Tasks</h2>
        <QualifiedCount count={tasks.length} noun="task" coverage={evidence.coverage} />
      </header>
      <EvidencePanel evidence={evidence} subject="task checkpoints and operations" />
      {tasks.length === 0 ? (
        <EmptyState
          evidence={evidence}
          nothingObserved="No task checkpoint has been proven yet. This is not a claim that the repository has no tasks."
          nothingMatched="The relays hold no task checkpoints for this repository."
        />
      ) : (
        <ul class="task-list" data-testid="task-list">
          {tasks.map((task) => (
            <li key={task.taskId}>
              <button type="button" onClick={() => onOpen(task.taskId)} data-testid="task-row">
                <TaskIdentityLabel
                  taskId={task.taskId}
                  displayLabel={task.displayLabel}
                  standing={task.aliasStanding}
                  otherAliases={task.otherAliases}
                />
                <span class="task-title">{task.title}</span>
                <span class="task-status">{task.status}</span>
                <TaskCompletenessNote task={task} />
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

export function TaskDetailView({
  task,
  taskId,
  evidence,
  onBack,
}: {
  task: TaskDetail | null
  taskId: string
  evidence: FreshnessEvidence
  onBack: () => void
}) {
  return (
    <section aria-labelledby="task-heading">
      <header class="view-header">
        <button type="button" onClick={onBack}>
          back
        </button>
        <h2 data-route-heading id="task-heading">{task === null ? taskId : task.title}</h2>
      </header>
      <EvidencePanel evidence={evidence} subject="task checkpoints and operations" />
      {task === null ? (
        <QualifiedView state={evidence.coverage === 'complete' ? { kind: 'not-found', evidence } : qualifiedEmptyState(evidence)}>
          <p data-testid="task-unobserved">
            No checkpoint for <code>{taskId}</code> has been observed. That is not the same as the task
            not existing unless the exact relay query is complete.
          </p>
        </QualifiedView>
      ) : (
        <>
          {task.completeness === 'pending_parents' && (
            <QualifiedView state={{ kind: 'pending-parent', evidence, value: task }} />
          )}
          {task.completeness === 'bounded_incomplete' && (
            <QualifiedView state={{ kind: 'bounded-incomplete', evidence, value: task }} />
          )}
          <TaskIdentityLabel
            taskId={task.taskId}
            displayLabel={task.displayLabel}
            standing={task.aliasStanding}
            otherAliases={task.otherAliases}
          />
          <dl class="task-detail" data-testid="task-detail">
            <dt>canonical id</dt>
            <dd>
              <code>{task.taskId}</code>
            </dd>
            <dt>status</dt>
            <dd>
              {task.status} <small>({task.statusCategory})</small>
            </dd>
            <dt>workflow state</dt>
            <dd>{task.workflowStateId ?? 'none'}</dd>
            <dt>assignee</dt>
            <dd>{task.assignee ?? 'unassigned'}</dd>
            <dt>projects</dt>
            <dd>{task.projectIds.length === 0 ? 'none' : task.projectIds.join(', ')}</dd>
            <dt>cycle</dt>
            <dd>{task.cycleId ?? 'none'}</dd>
            <dt>description</dt>
            <dd>{task.state.description ?? 'none'}</dd>
          </dl>
          <details class="evidence" data-testid="task-evidence">
            <summary>
              <TaskCompletenessNote task={task} />
            </summary>
            <p>
              {task.foldSource === 'full-history'
                ? 'The complete retained operation history was reduced by the certified task fold.'
                : task.foldSource === 'checkpoint-tail'
                  ? 'The latest signed checkpoint was restored and retained operations beyond it were folded; an operation-stream gap keeps the result bounded.'
                  : 'This state was restored from the latest signed checkpoint; operation history is not yet proven complete.'}
            </p>
            <dl>
              <dt>checkpoint event</dt>
              <dd>
                <code>{task.sourceEventId}</code>
              </dd>
              <dt>frontier digest</dt>
              <dd>
                <code>{task.frontierDigest}</code>
              </dd>
              <dt>frontier</dt>
              <dd>{task.frontier.length === 0 ? 'empty' : `${task.frontier.length} operation(s)`}</dd>
              <dt>V2 compatibility revision</dt>
              <dd>
                <code>{task.compatibilityRevision}</code>
              </dd>
              <dt>conflicts</dt>
              <dd>{task.conflictCount}</dd>
              <dt>pending operations</dt>
              <dd>{task.pendingOperationCount}</dd>
            </dl>
            {task.conflicts.length !== 0 && (
              <ul data-testid="task-conflicts">
                {task.conflicts.map((conflict) => (
                  <li key={`${conflict.field}:${conflict.loser_event_id}`}>
                    <code>{conflict.field}</code>: winner <code>{conflict.winner_event_id}</code>, retained loser{' '}
                    <code>{conflict.loser_event_id}</code>
                  </li>
                ))}
              </ul>
            )}
            {task.pendingOperations.length !== 0 && (
              <ul data-testid="task-pending-operations">
                {task.pendingOperations.map((pending) => (
                  <li key={pending.context.event_id}>
                    <code>{pending.context.event_id}</code> missing{' '}
                    {pending.missing_parents.map((parent) => <code key={parent}>{parent}</code>)}
                  </li>
                ))}
              </ul>
            )}
          </details>
        </>
      )}
    </section>
  )
}

export function BoardView({
  board,
  evidence,
  onOpen,
}: {
  board: BoardResult | null
  evidence: FreshnessEvidence
  onOpen: (taskId: string) => void
}) {
  const titles = new Map((board?.tasks ?? []).map((task) => [task.taskId, task]))
  return (
    <section aria-labelledby="board-heading">
      <header class="view-header">
        <h2 data-route-heading id="board-heading">Board</h2>
        <CoverageBadge coverage={evidence.coverage} />
      </header>
      <EvidencePanel evidence={evidence} subject="task checkpoints, operations, and the workflow configuration" />
      {board === null ? (
        <EmptyState
          evidence={evidence}
          nothingObserved="Nothing has been proven yet, so there is no board to draw."
          nothingMatched="The relays hold nothing to place on a board."
        />
      ) : (
        <>
          {board.columnSource === 'status-category-fallback' && (
            <p class="notice" data-testid="board-fallback">
              No signed workflow configuration has been observed, so these columns are the protocol&apos;s
              status categories rather than this repository&apos;s pipeline.
            </p>
          )}
          <div class="board" data-testid="board" data-column-source={board.columnSource}>
            {board.columns.map((column) => (
              <div class="board-column" key={column.id} data-testid="board-column">
                <h3>
                  {column.name}
                  {column.disabled && <small> (disabled)</small>}
                </h3>
                <QualifiedCount count={column.taskIds.length} noun="task" coverage={evidence.coverage} />
                <ul>
                  {column.taskIds.map((taskId) => (
                    <li key={taskId}>
                      <button type="button" onClick={() => onOpen(taskId)}>
                        {titles.get(taskId)?.displayLabel ?? taskId}
                      </button>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </div>
          {board.unmapped.length !== 0 && (
            <div class="board-unmapped" data-testid="board-unmapped">
              <h3>Not placed</h3>
              <p>
                No observed workflow state defines where these belong. They are listed rather than
                hidden.
              </p>
              <ul>
                {board.unmapped.map((taskId) => (
                  <li key={taskId}>
                    <button type="button" onClick={() => onOpen(taskId)}>
                      {titles.get(taskId)?.displayLabel ?? taskId}
                    </button>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </>
      )}
    </section>
  )
}

export function ScopeListView({
  heading,
  noun,
  scopes,
  evidence,
  onOpen,
}: {
  heading: string
  noun: string
  scopes: readonly ScopeSummary[]
  evidence: FreshnessEvidence
  onOpen?: (id: string) => void
}) {
  return (
    <section aria-labelledby="scope-heading">
      <header class="view-header">
        <h2 data-route-heading id="scope-heading">{heading}</h2>
        <QualifiedCount count={scopes.length} noun={noun} coverage={evidence.coverage} />
      </header>
      <EvidencePanel evidence={evidence} subject={`${noun} entities, task checkpoints, and operations`} />
      {scopes.length === 0 ? (
        <EmptyState
          evidence={evidence}
          nothingObserved={`No ${noun} entity has been proven yet. This is not a claim that there are none.`}
          nothingMatched={`The relays hold no ${noun} entities for this repository.`}
        />
      ) : (
        <ul class="scope-list" data-testid="scope-list">
          {scopes.map((scope) => (
            <li key={scope.coordinate} data-testid="scope-row">
                {onOpen === undefined
                  ? <strong>{scope.name ?? scope.entityId}</strong>
                  : <button type="button" onClick={() => onOpen(scope.entityId)}>{scope.name ?? scope.entityId}</button>}
              {!scope.payloadComplete && (
                <span class="notice" data-testid="scope-partial">
                  {' '}
                  payload not fully read
                </span>
              )}
              <QualifiedCount count={scope.taskCount} noun="task" coverage={evidence.coverage} />
              <dl>
                {Object.entries(scope.extra).map(([key, value]) => (
                  <div key={key}>
                    <dt>{key.replace(/_/g, ' ')}</dt>
                    <dd>{value ?? 'unknown'}</dd>
                  </div>
                ))}
              </dl>
              <code>{scope.coordinate}</code>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

export function InboxView({
  entries,
  evidence,
  authenticated,
}: {
  entries: readonly InboxEntry[]
  evidence: FreshnessEvidence
  authenticated: boolean
}) {
  return (
    <section aria-labelledby="inbox-heading">
      <header class="view-header">
        <h2 data-route-heading id="inbox-heading">Inbox</h2>
        <QualifiedCount count={entries.length} noun="delivery" coverage={evidence.coverage} />
      </header>
      {!authenticated ? (
        <QualifiedView state={{ kind: 'unauthorized', evidence }}>
          <p data-testid="inbox-unauthenticated">
            The inbox is addressed to a recipient, so it needs a connected signer. Nothing has been
            fetched, and no relay has been told who you are.
          </p>
        </QualifiedView>
      ) : (
        <>
          <EvidencePanel evidence={evidence} subject="private deliveries" />
          <p class="notice" data-testid="inbox-derivation">
            These are deliveries received from a worker. Local derivation from the same signed facts
            arrives separately and will coalesce with them on the same idempotency key, so nothing
            here will be counted twice.
          </p>
          {entries.length === 0 ? (
            <EmptyState
              evidence={evidence}
              nothingObserved="No delivery has been proven yet. This is not a claim that nobody notified you."
              nothingMatched="The relays hold no deliveries addressed to you."
            />
          ) : (
            <ul class="inbox" data-testid="inbox-list">
              {entries.map((entry) => (
                <li key={entry.idempotencyKey} data-testid="inbox-row">
                  <code>{entry.idempotencyKey.slice(0, 12)}</code>
                  <span> {new Date(entry.createdAt * 1000).toISOString()}</span>
                  <span class="notice"> {entry.source}</span>
                  <span> {entry.opened ? 'opened' : 'sealed'}</span>
                </li>
              ))}
            </ul>
          )}
        </>
      )}
    </section>
  )
}
