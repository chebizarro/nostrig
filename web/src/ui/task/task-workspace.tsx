import { useState } from 'preact/hooks'
import type { FreshnessEvidence } from '../../app/view-models'
import type { PendingIntentOverlay } from '../../app/pending-intents'
import type { TaskWorkspace } from '../../worker/messages'
import { EvidencePanel } from '../Evidence'
import { QualifiedView, qualifiedEmptyState } from '../components/qualified-view'
import { ConflictPanel } from './conflict-panel'
import type { ResolutionAvailability, WorkspaceConflict } from './conflict-resolution-dialog'
import { Relationships } from './relationships'
import { TaskSummary } from './task-summary'
import { ActivityTimeline } from './timeline'

type WorkspaceTab = 'summary' | 'activity' | 'conflicts'
const tabs: readonly WorkspaceTab[] = ['summary', 'activity', 'conflicts']

export function TaskWorkspaceView({
  workspace,
  taskId,
  evidence,
  onBack,
  availabilityFor,
  onResolve,
  intents = [],
}: {
  workspace: TaskWorkspace | null
  taskId: string
  evidence: FreshnessEvidence
  onBack: () => void
  availabilityFor: (conflict: WorkspaceConflict) => ResolutionAvailability
  onResolve: (conflict: WorkspaceConflict, side: 'winner' | 'loser') => void
  intents?: readonly PendingIntentOverlay[]
}) {
  const [active, setActive] = useState<WorkspaceTab>('summary')
  if (workspace === null) {
    const state = evidence.coverage === 'complete' ? { kind: 'not-found' as const, evidence } : qualifiedEmptyState(evidence)
    return (
      <section aria-labelledby="task-workspace-heading">
        <header class="view-header"><button type="button" onClick={onBack}>Back</button><h2 id="task-workspace-heading" data-route-heading>{taskId}</h2></header>
        <QualifiedView state={state}><p>No Worker-qualified task workspace is available.</p></QualifiedView>
      </section>
    )
  }
  const move = (event: KeyboardEvent, index: number) => {
    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return
    event.preventDefault()
    const offset = event.key === 'ArrowRight' ? 1 : -1
    const next = tabs[(index + offset + tabs.length) % tabs.length] as WorkspaceTab
    setActive(next)
    document.getElementById(`task-tab-${next}`)?.focus()
  }
  return (
    <div class="task-workspace" data-testid="task-workspace">
      <TaskSummary workspace={workspace} onBack={onBack} intents={intents} />
      <EvidencePanel evidence={workspace.evidence} subject="task workspace generation" />
      <div role="tablist" aria-label="Task workspace">
        {tabs.map((tab, index) => (
          <button
            id={`task-tab-${tab}`}
            key={tab}
            type="button"
            role="tab"
            aria-selected={active === tab}
            aria-controls={`task-panel-${tab}`}
            tabIndex={active === tab ? 0 : -1}
            onClick={() => setActive(tab)}
            onKeyDown={(event) => move(event, index)}
          >
            {tab[0]?.toUpperCase()}{tab.slice(1)}
          </button>
        ))}
      </div>
      <section id={`task-panel-${active}`} role="tabpanel" aria-labelledby={`task-tab-${active}`} tabIndex={0}>
        {active === 'summary' && <Relationships relationships={workspace.relationships} />}
        {active === 'activity' && <ActivityTimeline entries={workspace.timeline} historyBeforeCheckpointAvailable={workspace.historyBeforeCheckpointAvailable} />}
        {active === 'conflicts' && <ConflictPanel workspace={workspace} intents={intents} availabilityFor={availabilityFor} onResolve={onResolve} />}
      </section>
    </div>
  )
}
