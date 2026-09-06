import { useState } from 'preact/hooks'
import type { AdminAction } from '../../domain/mutation/admin-planner'
import type { AdminRole, AdminSnapshot, GrantAdminRow } from '../../domain/entities/admin-types'

const ROLE_OPTIONS: readonly AdminRole[] = ['admin', 'operator', 'maintainer', 'dispatcher', 'worker', 'reviewer', 'read-only', 'organization-admin', 'team-lead', 'team-member', 'team-guest', 'triager', 'integration-bot', 'notification-worker']

export function GrantPanel({ snapshot, disabled, onConfirm }: { snapshot: AdminSnapshot; disabled: boolean; onConfirm: (action: AdminAction, label: string) => void }) {
  const [team, setTeam] = useState(snapshot.teams.rows[0]?.coordinate ?? '')
  const [principal, setPrincipal] = useState('')
  const [role, setRole] = useState<AdminRole>('team-member')
  const [method, setMethod] = useState('')
  const privateTeam = snapshot.teams.rows.find((row) => row.coordinate === team)?.visibility === 'private'
  return <section aria-labelledby="grants-heading">
    <h3 id="grants-heading">Grants and revocations</h3><p><strong>{snapshot.grants.count}</strong> visible grants</p>
    {snapshot.viewer.canGrant && <form onSubmit={(event) => { event.preventDefault(); onConfirm({ type: 'grant', team, principal, roles: [role], methodScopes: method.trim() ? [method.trim()] : [] }, `Issue ${role} grant to ${principal}`) }}>
      <fieldset disabled={disabled}><legend>Issue a typed grant</legend>
        <label>Team <select value={team} onChange={(event) => setTeam(event.currentTarget.value)} required>{snapshot.teams.rows.map((row) => <option value={row.coordinate}>{row.displayName}</option>)}</select></label>
        <label>Principal public key <input value={principal} pattern="[0-9a-f]{64}" onInput={(event) => setPrincipal(event.currentTarget.value)} required /></label>
        <label>Role <select value={role} onChange={(event) => setRole(event.currentTarget.value as AdminRole)}>{ROLE_OPTIONS.map((value) => <option value={value}>{value}</option>)}</select></label>
        <label>Method scope <select value={method} onChange={(event) => setMethod(event.currentTarget.value)}><option value="">All methods allowed by the selected role</option>{['grant/issue','grant/revoke','workflow/publish','template/publish'].map((value) => <option value={value}>{value}</option>)}</select></label>
        <button type="submit" disabled={privateTeam}>Review grant</button>
        {privateTeam && <p>Private-team membership changes require the grouped CLI rotation and distribution workflow.</p>}
      </fieldset>
    </form>}
    <table><caption>Signed grant snapshots</caption><thead><tr><th scope="col">Principal</th><th scope="col">Team</th><th scope="col">Roles</th><th scope="col">State</th><th scope="col">Action</th></tr></thead>
      <tbody>{snapshot.grants.rows.map((grant) => <GrantRow key={grant.coordinate} grant={grant} privateTeam={snapshot.teams.rows.find((row) => row.coordinate === grant.team)?.visibility === 'private'} canRevoke={snapshot.viewer.canRevoke} disabled={disabled} onConfirm={onConfirm} />)}</tbody>
    </table>
  </section>
}

function GrantRow({ grant, privateTeam, canRevoke, disabled, onConfirm }: { grant: GrantAdminRow; privateTeam: boolean; canRevoke: boolean; disabled: boolean; onConfirm: (action: AdminAction, label: string) => void }) {
  return <tr><th scope="row"><code>{grant.principal.slice(0, 12)}…</code></th><td><code>{grant.team}</code></td><td>{grant.roles.join(', ')}</td><td>{grant.state}</td><td>{canRevoke && !privateTeam && grant.state === 'active' ? <button type="button" disabled={disabled} onClick={() => onConfirm({ type: 'revoke', grant }, `Revoke grant for ${grant.principal}`)}>Review revocation</button> : '—'}</td></tr>
}
