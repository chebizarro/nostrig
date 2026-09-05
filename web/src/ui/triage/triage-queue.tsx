import { useState } from 'preact/hooks'
import type { TriageQueueModel } from '../../domain/entities/intake-types'
import type { FreshnessEvidence } from '../../app/view-models'
import { QualifiedView, qualifiedEmptyState } from '../components/qualified-view'
import { EvidencePanel } from '../Evidence'

export function TriageQueue({ model, evidence, onOpen }: { model: TriageQueueModel | null; evidence: FreshnessEvidence; onOpen: (id: string) => void }) {
  const [state, setState] = useState('all')
  const [disposition, setDisposition] = useState('all')
  if (model === null) return <QualifiedView state={qualifiedEmptyState(evidence)} />
  const rows = model.rows.filter((row) => (state === 'all' || row.fold.fold.state === state) && (disposition === 'all' || (row.fold.fold.disposition || 'unknown') === disposition))
  return <section aria-labelledby="triage-heading">
    <header class="view-header"><h2 id="triage-heading" data-route-heading>Triage</h2><p><strong>{model.count}</strong> visible request{model.count === 1 ? '' : 's'}</p></header>
    <EvidencePanel evidence={evidence} subject="relay-direct intake fold" />
    <p class="notice">Visibility is an application read rule. Intake events on relays are public, not encrypted.</p>
    {!model.complete && <p class="notice" role="status"><strong>Qualified queue.</strong> Missing facts do not contribute zero: {model.incompleteReasons.join(', ')}</p>}
    <div class="filter-bar" aria-label="Triage filters">
      <label>State <select value={state} onChange={(event) => setState(event.currentTarget.value)}><option value="all">All</option>{['new','accepted','declined','merged','snoozed','routed','withdrawn'].map((value) => <option value={value}>{value}</option>)}</select></label>
      <label>Admission <select value={disposition} onChange={(event) => setDisposition(event.currentTarget.value)}><option value="all">All</option><option value="admitted">Admitted</option><option value="quarantined">Quarantined</option><option value="unknown">Unknown</option></select></label>
    </div>
    {rows.length === 0 ? <QualifiedView state={model.complete ? { kind: 'proven-empty', evidence } : { kind: 'bounded-incomplete', evidence, value: null }} /> : <ul class="card-list" aria-label="Visible intake requests">{rows.map((row) => <li key={row.coordinate}><button type="button" class="task-card" onClick={() => onOpen(row.coordinate)}><strong>{row.title}</strong>{row.sla !== undefined && <span class="badge" aria-label={`Customer ${row.sla.customer}, tier ${row.sla.tier}`}>{row.sla.customer} · {row.sla.tier}</span>}<span>{row.fold.fold.state} · {row.fold.fold.disposition || 'admission unknown'}{row.sla !== undefined ? ` · response ${row.sla.clocks.response} · resolution ${row.sla.clocks.resolution}` : ''}</span><span>submitted by {row.submitter.slice(0, 12)}…</span></button></li>)}</ul>}
  </section>
}
