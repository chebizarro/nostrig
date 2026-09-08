import { useState } from 'preact/hooks'
import type { AdminAction } from '../../domain/mutation/admin-planner'
import type { AdminRole, AdminSnapshot, AppRegistrationAdminRow, GrantAdminRow } from '../../domain/entities/admin-types'
import type { AdminSection } from '../../app/routes'

const ROLE_OPTIONS: readonly AdminRole[] = ['admin', 'operator', 'maintainer', 'dispatcher', 'worker', 'reviewer', 'read-only', 'organization-admin', 'team-lead', 'team-member', 'team-guest', 'triager', 'integration-bot', 'notification-worker']

/**
 * What an installation installs.
 *
 * An installation is an ordinary grant carrying one extra block, so without
 * this column it renders as `integration-bot` and nothing else -- identical to
 * a hand-issued bot grant, with the app it delegates to nowhere on screen.
 *
 * Three states, deliberately distinct:
 *
 *   - not an installation: an em dash, because "no app" is a fact.
 *   - installs an app this client has OBSERVED registered: a control that
 *     navigates to that registration, so the coordinate can be resolved to a
 *     name, a homepage and a scope-profile list rather than read as hex. When
 *     the registration is revoked that is said here, because a revoked
 *     registration renders every installation of it inert -- the grant still
 *     reads `active` and admits nothing, which is precisely the state an
 *     operator must not have to infer.
 *   - installs a coordinate with no observed registration: the coordinate as
 *     plain text. This client cannot prove such an app exists, and a link to a
 *     row that is not there would claim otherwise. It is also the ordinary case
 *     for a viewer who may revoke grants but may not manage apps: it observes
 *     no registrations at all, and must not be told the app is absent.
 */
function GrantApplication({ grant, apps, onNavigate }: { grant: GrantAdminRow; apps: readonly AppRegistrationAdminRow[]; onNavigate?: (section: AdminSection) => void }) {
  // Tested for a coordinate rather than against null. This snapshot arrives
  // over postMessage from a Worker that is not guaranteed to be the same build
  // as this window -- an updated tab beside a service worker still serving the
  // previous bundle is the ordinary case -- so a row from a build that predates
  // this field arrives with it absent rather than null. Absent and null mean
  // the same thing here and must render the same way.
  if (typeof grant.appCoordinate !== 'string' || grant.appCoordinate === '') return <>—</>
  const app = apps.find((row) => row.coordinate === grant.appCoordinate)
  if (app === undefined || onNavigate === undefined) {
    return <code data-testid="grant-app-coordinate">{grant.appCoordinate}</code>
  }
  return <>
    <button type="button" data-testid="grant-app-link" onClick={() => {
      onNavigate('apps')
      requestAnimationFrame(() => document.getElementById(`app-registration-${app.id}`)?.focus())
    }}><code>{grant.appCoordinate}</code></button>
    {app.state === 'revoked' && <p data-testid="grant-app-revoked">The application registration is revoked, so this installation admits nothing.</p>}
  </>
}

export function GrantPanel({ snapshot, disabled, onConfirm, onNavigate }: { snapshot: AdminSnapshot; disabled: boolean; onConfirm: (action: AdminAction, label: string) => void; onNavigate?: (section: AdminSection) => void }) {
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
    <table><caption>Signed grant snapshots</caption><thead><tr><th scope="col">Principal</th><th scope="col">Team</th><th scope="col">Roles</th><th scope="col">Application</th><th scope="col">State</th><th scope="col">Action</th></tr></thead>
      {/*
        The registrations are read defensively for the same reason, and the
        degradation is chosen: a snapshot with no apps collection renders every
        coordinate as plain text, which is exactly what an operator who cannot
        manage apps already sees. Reaching into it unguarded made a missing
        collection throw while RENDERING GRANTS, and the whole panel -- the
        issue form, the table, every revocation control -- vanished over a
        column.
      */}
      <tbody>{snapshot.grants.rows.map((grant) => <GrantRow key={grant.coordinate} grant={grant} apps={snapshot.apps?.rows ?? []} privateTeam={snapshot.teams.rows.find((row) => row.coordinate === grant.team)?.visibility === 'private'} canRevoke={snapshot.viewer.canRevoke} disabled={disabled} onConfirm={onConfirm} onNavigate={onNavigate} />)}</tbody>
    </table>
  </section>
}

function GrantRow({ grant, apps, privateTeam, canRevoke, disabled, onConfirm, onNavigate }: { grant: GrantAdminRow; apps: readonly AppRegistrationAdminRow[]; privateTeam: boolean; canRevoke: boolean; disabled: boolean; onConfirm: (action: AdminAction, label: string) => void; onNavigate?: (section: AdminSection) => void }) {
  return <tr data-testid="grant-row" data-app-coordinate={grant.appCoordinate ?? ''}><th scope="row"><code>{grant.principal.slice(0, 12)}…</code></th><td><code>{grant.team}</code></td><td>{grant.roles.join(', ')}</td><td><GrantApplication grant={grant} apps={apps} onNavigate={onNavigate} /></td><td>{grant.state}</td><td>{canRevoke && !privateTeam && grant.state === 'active' ? <button type="button" disabled={disabled} onClick={() => onConfirm({ type: 'revoke', grant }, `Revoke grant for ${grant.principal}`)}>Review revocation</button> : '—'}</td></tr>
}
