import { useState } from 'preact/hooks'
import type { AdminSnapshot } from '../../domain/entities/admin-types'
import type { AdminAction } from '../../domain/mutation/admin-planner'
import type { AppInstallRequest } from '../../domain/mutation/app-install-planner'
import type { FreshnessEvidence } from '../../app/view-models'
import type { PendingIntentOverlay } from '../../app/pending-intents'
import { PendingIntentReceipt } from '../pending-intent'
import { ADMIN_SECTIONS, type AdminSection } from '../../app/routes'
import { QualifiedView, qualifiedEmptyState } from '../components/qualified-view'
import { EvidencePanel } from '../Evidence'
import { AdminConfirmationDialog } from './confirmation-dialog'
import { AppRegistrationPanel } from './app-registration-panel'
import { CustomerOpsPanel } from './customer-ops-panel'
import { GrantPanel } from './grant-panel'
import { HierarchyPanel } from './hierarchy-panel'
import { IdentityPanel } from './identity-panel'
import { PrivateTeamPanel } from './private-team-panel'
import { TemplateEditor } from './template-editor'
import { WorkflowEditor } from './workflow-editor'

const LABELS: Readonly<Record<AdminSection, string>> = { hierarchy: 'Organization and teams', identity: 'Identity', grants: 'Grants', workflows: 'Workflows', templates: 'Templates', apps: 'Applications', 'customer-ops': 'Customer operations' }
const sectionOf = (value: string | undefined): AdminSection => ADMIN_SECTIONS.includes(value as AdminSection) ? value as AdminSection : 'hierarchy'

export function AdminScreen({ snapshot, evidence, section, busy, onNavigate, onAction, onInstall, intents = [] }: {
  snapshot: AdminSnapshot | null
  evidence: FreshnessEvidence
  section?: string
  busy: boolean
  onNavigate: (section: AdminSection) => void
  onAction: (action: AdminAction) => void
  onInstall?: (request: AppInstallRequest) => void
  intents?: readonly PendingIntentOverlay[]
}) {
  const [pending, setPending] = useState<{ action: AdminAction; label: string } | null>(null)
  if (snapshot === null) return <section aria-labelledby="admin-heading"><h2 id="admin-heading" data-route-heading>Administration</h2><QualifiedView state={qualifiedEmptyState(evidence)} /></section>
  if (snapshot.viewer.level === 'none') return <section aria-labelledby="admin-heading"><h2 id="admin-heading" data-route-heading>Administration</h2><EvidencePanel evidence={evidence} subject="signed administrative authority" /><QualifiedView state={{ kind: 'unauthorized', evidence }} /></section>
  const active = sectionOf(section)
  const confirm = (action: AdminAction, label: string) => setPending({ action, label })
  return <section aria-labelledby="admin-heading">
    <header class="view-header"><h2 id="admin-heading" data-route-heading>Administration</h2><p>Authority: <strong>{snapshot.viewer.level}</strong></p></header>
    <EvidencePanel evidence={evidence} subject="signed administrative snapshot" />
    {intents.filter((intent) => intent.kind === 'admin-action').map((intent) => <PendingIntentReceipt key={intent.id} intent={intent} />)}
    <div role="tablist" aria-label="Administration sections" class="filter-bar" onKeyDown={(event) => {
      if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return
      event.preventDefault(); const current = ADMIN_SECTIONS.indexOf(active); const delta = event.key === 'ArrowRight' ? 1 : -1
      const next = ADMIN_SECTIONS[(current + delta + ADMIN_SECTIONS.length) % ADMIN_SECTIONS.length]!
      onNavigate(next); requestAnimationFrame(() => document.querySelector<HTMLElement>(`[data-admin-tab="${next}"]`)?.focus())
    }}>
      {ADMIN_SECTIONS.map((value) => <button type="button" role="tab" data-admin-tab={value} aria-selected={active === value} tabIndex={active === value ? 0 : -1} onClick={() => onNavigate(value)}>{LABELS[value]}</button>)}
    </div>
    <div role="tabpanel" aria-label={LABELS[active]}>
      {active === 'hierarchy' && <HierarchyPanel snapshot={snapshot} />}
      {active === 'identity' && <IdentityPanel snapshot={snapshot} />}
      {active === 'grants' && <><GrantPanel snapshot={snapshot} disabled={busy} onConfirm={confirm} onNavigate={onNavigate} /><PrivateTeamPanel snapshot={snapshot} /></>}
      {active === 'workflows' && <section aria-labelledby="workflows-heading"><h3 id="workflows-heading">Workflow configuration</h3><p><strong>{snapshot.workflows.count}</strong> visible workflows</p>{snapshot.workflows.rows.map((row) => <WorkflowEditor key={row.coordinate} workflow={row} disabled={busy} onConfirm={confirm} />)}</section>}
      {active === 'templates' && <section aria-labelledby="templates-heading"><h3 id="templates-heading">Task templates</h3><p><strong>{snapshot.templates.count}</strong> visible templates</p>{snapshot.templates.rows.map((row) => <TemplateEditor key={row.coordinate} row={row} disabled={busy} onConfirm={confirm} />)}</section>}
      {active === 'apps' && (snapshot.viewer.canManageApps ? <AppRegistrationPanel snapshot={snapshot} disabled={busy} onConfirm={confirm} onInstall={onInstall ?? (() => undefined)} /> : <p>Application registrations require an administrative grant admitting the app/register, app/update, or app/revoke registry methods.</p>)}
      {active === 'customer-ops' && (snapshot.viewer.canConfigureCustomerOps ? <CustomerOpsPanel snapshot={snapshot} disabled={busy} onConfirm={confirm} /> : <p>Customer operations configuration requires an administrative grant admitting the routing, SLA, or origins registry methods.</p>)}
    </div>
    {pending !== null && <AdminConfirmationDialog label={pending.label} onClose={() => setPending(null)} onConfirm={() => { const action = pending.action; setPending(null); onAction(action) }} />}
  </section>
}
