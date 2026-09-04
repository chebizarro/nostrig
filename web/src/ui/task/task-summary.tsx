import type { TaskWorkspace } from '../../worker/messages'
import { TaskIdentityLabel } from '../TaskIdentityLabel'

export function TaskSummary({ workspace, onBack }: { workspace: TaskWorkspace; onBack: () => void }) {
  const task = workspace.task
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
      </dl>
    </section>
  )
}
