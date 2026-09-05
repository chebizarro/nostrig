import { useState } from 'preact/hooks'
import type { TaskWorkspace } from '../../worker/messages'
import type { PendingIntentOverlay } from '../../app/pending-intents'
import { PendingIntentReceipt } from '../pending-intent'
import { TaskIdentityLabel } from '../TaskIdentityLabel'

export function TaskSummary({ workspace, onBack, intents = [] }: { workspace: TaskWorkspace; onBack: () => void; intents?: readonly PendingIntentOverlay[] }) {
  const task = workspace.task
  const [branchCopied, setBranchCopied] = useState(false)
  const copyBranch = async () => {
    await navigator.clipboard.writeText(workspace.suggestedBranchName)
    setBranchCopied(true)
  }
  return (
    <section aria-labelledby="task-workspace-heading">
      <header class="view-header">
        <button type="button" onClick={onBack}>Back</button>
        <h2 id="task-workspace-heading" data-route-heading>{task.title}</h2>
      </header>
      <TaskIdentityLabel
        taskId={task.taskId}
        displayLabel={task.displayLabel}
        standing={task.aliasStanding}
        otherAliases={task.otherAliases}
      />
      <dl class="task-detail" data-testid="task-summary">
        <dt>Status</dt><dd>{task.status} <small>({task.statusCategory})</small></dd>
        <dt>Assignee</dt><dd>{task.assignee ?? 'unassigned'}</dd>
        <dt>Description</dt><dd>{task.state.description ?? 'none'}</dd>
        <dt>Checkpoint</dt><dd><code>{workspace.checkpointEventId}</code></dd>
        <dt>Frontier</dt><dd>{workspace.frontier.length} operation(s)</dd>
        <dt>Fold state</dt><dd>{workspace.stateInfo.completeness.replace('_', ' ')}</dd>
        <dt>Suggested branch</dt>
        <dd>
          <code>{workspace.suggestedBranchName}</code>{' '}
          <button type="button" aria-label="Copy suggested branch name" onClick={() => void copyBranch()}>Copy</button>
          <span role="status" aria-live="polite">{branchCopied ? 'Branch name copied' : ''}</span>
        </dd>
      </dl>
      {intents.filter((intent) => intent.kind === 'field-change' || intent.kind === 'conflict-resolution').map((intent) => (
        <section key={intent.id} aria-label={`Current and requested ${intent.field}`} data-testid="requested-field-value">
          <dl>
            <dt>Current certified {intent.field}</dt><dd>{currentValue(workspace, intent.field)}</dd>
            <dt>Requested {intent.field}</dt><dd>{intent.requestedValue}</dd>
          </dl>
          <PendingIntentReceipt intent={intent} />
        </section>
      ))}
    </section>
  )
}

function currentValue(workspace: TaskWorkspace, field: string): string {
  if (field === 'title') return workspace.task.title
  if (field === 'status') return workspace.task.status
  const value = (workspace.task.state as unknown as Record<string, unknown>)[field]
  return value === undefined || value === null ? 'none' : String(value)
}
