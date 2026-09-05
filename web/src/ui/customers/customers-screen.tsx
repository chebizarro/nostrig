import type { CustomerDirectoryModel, CustomerDirectoryRow } from '../../domain/entities/customer-directory-types'
import type { FreshnessEvidence } from '../../app/view-models'
import { QualifiedView, qualifiedEmptyState } from '../components/qualified-view'
import { EvidencePanel } from '../Evidence'

function clockLabel(outcome: string, deadline: number): string {
  if (outcome === 'no-target') return 'no target'
  if (outcome === 'withdrawn') return 'withdrawn'
  return `${outcome} (deadline ${new Date(deadline * 1000).toISOString()})`
}

export function TierBadge({ tier }: { tier: string }) {
  return <span class="badge" data-tier={tier} aria-label={`Tier ${tier}`}>{tier}</span>
}

function CustomerDetail({ model, row, onOpenIntake }: {
  model: CustomerDirectoryModel
  row: CustomerDirectoryRow
  onOpenIntake: (coordinate: string) => void
}) {
  const requests = model.requests.filter((request) => request.customer === row.customer.id)
  const taskLinks = row.customer.request_links?.filter((link) => link.kind === 'task') ?? []
  return <article aria-labelledby="customer-detail-heading">
    <h3 id="customer-detail-heading">{row.customer.name} <TierBadge tier={row.customer.tier} /></h3>
    {row.customer.archived_at !== undefined && <p class="notice" role="status">Archived at {new Date(row.customer.archived_at * 1000).toISOString()}.</p>}
    <dl class="summary-grid">
      <div><dt>Directory ID</dt><dd><code>{row.customer.id}</code></dd></div>
      <div><dt>Revision</dt><dd><code>{row.sourceEventId}</code></dd></div>
      <div><dt>Linked tasks</dt><dd>{taskLinks.length === 0 ? 'none' : taskLinks.map((link) => <code key={link.ref}>{link.ref} </code>)}</dd></div>
    </dl>
    <section aria-labelledby="customer-requests-heading">
      <h4 id="customer-requests-heading">Linked requests and SLA clocks</h4>
      <p class="notice">
        Clock states are a qualified display reading from this workspace's
        projections at the render cut ({new Date(model.evaluatedAt * 1000).toISOString()}).
        Full attainment reports with relay-coverage evidence come from
        <code> manifest customer report</code>; this browser deliberately does
        not fake one over evidence it cannot see.
      </p>
      {requests.length === 0 ? <p>No linked intake requests are projected.</p> : (
        <table>
          <caption>Requests attributed to {row.customer.name}</caption>
          <thead><tr><th scope="col">Request</th><th scope="col">State</th><th scope="col">Response clock</th><th scope="col">Resolution clock</th></tr></thead>
          <tbody>
            {requests.map((request) => <tr key={request.coordinate}>
              <th scope="row"><button type="button" onClick={() => onOpenIntake(request.coordinate)}>{request.title}</button></th>
              <td>{request.state}</td>
              <td>{clockLabel(request.clocks.response, request.clocks.respondBy)}</td>
              <td>{clockLabel(request.clocks.resolution, request.clocks.resolveBy)}</td>
            </tr>)}
          </tbody>
        </table>
      )}
    </section>
  </article>
}

/**
 * The customer directory: grants-gated with visibility before counts — a
 * viewer without an active grant learns neither the rows nor how many exist.
 */
export function CustomersScreen({ model, evidence, customerId, onOpenCustomer, onOpenIntake }: {
  model: CustomerDirectoryModel | null
  evidence: FreshnessEvidence
  customerId?: string | undefined
  onOpenCustomer: (customerId?: string) => void
  onOpenIntake: (coordinate: string) => void
}) {
  if (model === null) {
    return <section aria-labelledby="customers-heading"><h2 id="customers-heading" data-route-heading>Customers</h2><QualifiedView state={qualifiedEmptyState(evidence)} /></section>
  }
  if (!model.visible) {
    return <section aria-labelledby="customers-heading">
      <h2 id="customers-heading" data-route-heading>Customers</h2>
      <EvidencePanel evidence={evidence} subject="grants-gated customer directory" />
      <p role="status">The customer directory is not visible to this identity: {model.reason}. Neither rows nor counts are disclosed.</p>
    </section>
  }
  const selected = customerId === undefined ? null : model.rows.find((row) => row.customer.id === customerId) ?? null
  return <section aria-labelledby="customers-heading">
    <header class="view-header"><h2 id="customers-heading" data-route-heading>Customers</h2><p><strong>{model.count}</strong> customer{model.count === 1 ? '' : 's'}</p></header>
    <EvidencePanel evidence={evidence} subject="customer directory projection" />
    {model.slaTiers !== null && <p>SLA policy revision <code>{model.slaPolicyEventId?.slice(0, 12)}…</code> declares {model.slaTiers.length} tier target{model.slaTiers.length === 1 ? '' : 's'}.</p>}
    {selected !== null
      ? <>
          <button type="button" onClick={() => onOpenCustomer(undefined)}>Back to directory</button>
          <CustomerDetail model={model} row={selected} onOpenIntake={onOpenIntake} />
        </>
      : model.count === 0
        ? <QualifiedView state={evidence.coverage === 'complete' ? { kind: 'proven-empty', evidence } : { kind: 'bounded-incomplete', evidence, value: null }} />
        : <ul class="card-list" aria-label="Customer directory">
            {model.rows.map((row) => <li key={row.coordinate}>
              <button type="button" class="task-card" onClick={() => onOpenCustomer(row.customer.id)}>
                <strong>{row.customer.name}</strong>
                <TierBadge tier={row.customer.tier} />
                <span>{row.customer.request_links?.length ?? 0} linked request{(row.customer.request_links?.length ?? 0) === 1 ? '' : 's'}{row.customer.archived_at !== undefined ? ' · archived' : ''}</span>
              </button>
            </li>)}
          </ul>}
  </section>
}
