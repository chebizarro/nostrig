import { useState } from 'preact/hooks'
import type { IntakeQueueItem } from '../../domain/entities/intake-types'
import type { TriageChoice } from '../../domain/mutation/triage-planner'
import type { FreshnessEvidence } from '../../app/view-models'
import type { PendingIntentOverlay } from '../../app/pending-intents'
import { PendingIntentReceipt } from '../pending-intent'
import { QualifiedView, qualifiedEmptyState } from '../components/qualified-view'
import { EvidencePanel } from '../Evidence'
import { TriageActionDialog, type TriageAction } from './action-dialog'

export function IntakeDetail({ item, evidence, canTriage, onBack, onAction, intents = [] }: { item: IntakeQueueItem | null; evidence: FreshnessEvidence; canTriage: boolean; onBack: () => void; onAction: (choice: TriageChoice) => void; intents?: readonly PendingIntentOverlay[] }) {
  const [action, setAction] = useState<TriageAction | null>(null)
  if (item === null) return <section aria-labelledby="intake-heading"><h2 id="intake-heading" data-route-heading>Intake request</h2><QualifiedView state={qualifiedEmptyState(evidence)} /></section>
  const fold = item.fold.fold
  const actionNames: TriageAction[] = canTriage ? ['accept','decline','merge','snooze','route'] : []
  if (item.canWithdraw) actionNames.push('withdraw')
  return <section aria-labelledby="intake-heading">
    <header class="view-header"><div><button type="button" onClick={onBack}>Back to triage</button><h2 id="intake-heading" data-route-heading>{item.title}</h2></div><p>{fold.state}</p></header>
    <EvidencePanel evidence={evidence} subject="certified intake projection" />
    <p class="notice">This content is public on its relays. The console applies role visibility before rows and counts.</p>
    {intents.filter((intent) => intent.kind === 'triage-action' && intent.intakeId === item.coordinate).map((intent) => <PendingIntentReceipt key={intent.id} intent={intent} />)}
    <dl class="summary-grid"><div><dt>Admission</dt><dd>{fold.baseline_resolved ? fold.disposition || fold.baseline.disposition : 'unknown — policy evidence incomplete'}</dd></div><div><dt>Submitter</dt><dd><code>{item.submitter}</code></dd></div><div><dt>Revision</dt><dd><code>{item.currentRevision}</code></dd></div></dl>
    {!fold.completeness.decisions_settled && <p class="notice" role="status">Decision history is incomplete; actions are unavailable until evidence settles.</p>}
    {actionNames.length > 0 && <div class="dialog-actions" aria-label="Triage actions">{actionNames.map((name) => <button type="button" onClick={() => setAction(name)}>{name}</button>)}</div>}
    <section aria-labelledby="intake-history-heading"><h3 id="intake-history-heading">Decision history</h3>{(fold.history ?? []).length === 0 ? <p>No decision has been proven.</p> : <ol>{(fold.history ?? []).map((eventId) => <li><code>{eventId}</code> — {item.fold.dispositions[eventId]}{item.fold.reasons[eventId] ? `: ${item.fold.reasons[eventId]}` : ''}</li>)}</ol>}</section>
    {action !== null && <TriageActionDialog action={action} title={item.title} onClose={() => setAction(null)} onConfirm={(choice) => { setAction(null); onAction(choice) }} />}
  </section>
}
