import { useState } from 'preact/hooks'
import type { AdminAction, AppRegistrationDraft } from '../../domain/mutation/admin-planner'
import type { AppInstallRequest } from '../../domain/mutation/app-install-planner'
import { INSTALLABLE_SCOPE_PROFILES } from '../../domain/mutation/app-install-planner'
import type { AdminSnapshot, AppRegistrationAdminRow } from '../../domain/entities/admin-types'

/**
 * The app registrations surface: read every signed registration, open one,
 * revise one, spend one, and consent to an installation of one.
 *
 * Visibility is decided before counts, in the Worker's snapshot rather than
 * here: the number this panel prints is the number of rows it is showing, so it
 * can never tell an operator that registrations exist which they are not being
 * shown.
 *
 * A registration is public signed metadata and carries NO client secret -- there
 * is no field for one, because signed state is readable by everyone the
 * repository reaches. Nothing on this screen grants an app anything either. The
 * install button produces a CONSENT CHALLENGE the installer signs; the authority
 * arrives only when a grant referencing these scope profiles is admitted, and it
 * is bounded by the installer's own.
 */

const EMPTY_DRAFT: AppRegistrationDraft = {
  id: '', name: '', homepageUrl: '', redirectUriPatterns: [], scopeProfiles: [], contactPubkey: '',
}

function toggle(values: readonly string[], value: string): string[] {
  return values.includes(value) ? values.filter((entry) => entry !== value) : [...values, value]
}

function patternLines(value: string): string[] {
  return value.split('\n').map((line) => line.trim()).filter((line) => line.length !== 0)
}

export function AppRegistrationPanel({ snapshot, disabled, onConfirm, onInstall }: {
  snapshot: AdminSnapshot
  disabled: boolean
  onConfirm: (action: AdminAction, label: string) => void
  onInstall: (request: AppInstallRequest) => void
}) {
  const [draft, setDraft] = useState<AppRegistrationDraft>(EMPTY_DRAFT)
  const [patterns, setPatterns] = useState('')
  const owner = snapshot.repository.split(':')[1] ?? ''
  const ownerSigned = snapshot.viewer.level === 'owner'
  return <section aria-labelledby="apps-heading" data-testid="app-registrations">
    <h3 id="apps-heading">Application registrations</h3>
    <p><strong>{snapshot.apps.count}</strong> visible app registrations</p>
    <p>
      A registration is public signed metadata: a display name, an allowlisted
      homepage, the HTTPS return targets an installation may come back to, and
      the closed scope profiles the app may ever ask for. It carries no client
      secret and confers nothing on its own.
    </p>
    {!ownerSigned && <p data-testid="apps-owner-only">
      Publishing a registration is repository-wide state about who may
      integrate, so only the repository owner (<code>{owner.slice(0, 12)}…</code>)
      signs one. Registrations are shown here for review and installation.
    </p>}
    {ownerSigned && <form data-testid="app-register-form" onSubmit={(event) => {
      event.preventDefault()
      onConfirm(
        { type: 'register-app', draft: { ...draft, redirectUriPatterns: patternLines(patterns) } },
        `Register the application ${draft.name || draft.id}`,
      )
    }}>
      <fieldset disabled={disabled}><legend>Register an application</legend>
        <label>App id <input data-testid="app-id" value={draft.id} pattern="[a-z0-9][a-z0-9._-]*[a-z0-9]|[a-z0-9]" onInput={(event) => setDraft({ ...draft, id: event.currentTarget.value })} required /></label>
        <label>Display name <input data-testid="app-name" value={draft.name} onInput={(event) => setDraft({ ...draft, name: event.currentTarget.value })} required /></label>
        <label>Homepage URL <input data-testid="app-homepage" value={draft.homepageUrl} onInput={(event) => setDraft({ ...draft, homepageUrl: event.currentTarget.value })} required /></label>
        <label>Contact public key <input data-testid="app-contact" value={draft.contactPubkey} pattern="[0-9a-f]{64}" onInput={(event) => setDraft({ ...draft, contactPubkey: event.currentTarget.value })} required /></label>
        <label>Redirect URI patterns, one per line
          <textarea data-testid="app-redirect-patterns" rows={3} value={patterns} onInput={(event) => setPatterns(event.currentTarget.value)} required />
        </label>
        <fieldset><legend>Scope profiles this app may ever request</legend>
          {INSTALLABLE_SCOPE_PROFILES.map((profile) => <label key={profile}>
            <input type="checkbox" data-testid={`app-profile-${profile}`} checked={draft.scopeProfiles.includes(profile)}
              onChange={() => setDraft({ ...draft, scopeProfiles: toggle(draft.scopeProfiles, profile) })} />
            {profile}
          </label>)}
        </fieldset>
        <button type="submit">Review registration</button>
      </fieldset>
    </form>}
    {snapshot.apps.rows.length === 0
      ? <p data-testid="apps-empty">No signed app registration has been observed at this evidence frontier. That is not a claim that none exists.</p>
      : <ul data-testid="app-registration-list">
          {snapshot.apps.rows.map((row) => <li key={row.coordinate}>
            <AppRegistrationRow row={row} snapshot={snapshot} disabled={disabled} ownerSigned={ownerSigned} onConfirm={onConfirm} onInstall={onInstall} />
          </li>)}
        </ul>}
  </section>
}

function AppRegistrationRow({ row, snapshot, disabled, ownerSigned, onConfirm, onInstall }: {
  row: AppRegistrationAdminRow
  snapshot: AdminSnapshot
  disabled: boolean
  ownerSigned: boolean
  onConfirm: (action: AdminAction, label: string) => void
  onInstall: (request: AppInstallRequest) => void
}) {
  const [team, setTeam] = useState(snapshot.teams.rows[0]?.coordinate ?? '')
  const [target, setTarget] = useState('')
  const [redirect, setRedirect] = useState('')
  const [profiles, setProfiles] = useState<readonly string[]>(row.scopeProfiles)
  return <article aria-label={row.name} data-testid={`app-${row.id}`} data-app-state={row.state}>
    <h4>{row.name}</h4>
    <dl>
      <dt>Coordinate</dt><dd><code>{row.coordinate}</code></dd>
      <dt>State</dt><dd data-testid={`app-state-${row.id}`}>{row.state}</dd>
      <dt>Homepage</dt><dd><code>{row.homepageUrl}</code></dd>
      <dt>Redirect URI patterns</dt>
      <dd><ul data-testid={`app-patterns-${row.id}`}>{row.redirectUriPatterns.map((pattern) => <li key={pattern}><code>{pattern}</code></li>)}</ul></dd>
      <dt>Scope profiles</dt><dd data-testid={`app-profiles-${row.id}`}>{row.scopeProfiles.join(', ')}</dd>
      <dt>Revision</dt><dd><code>{row.sourceEventId.slice(0, 12)}…</code> ({row.action})</dd>
      {row.state === 'revoked' && <>
        <dt>Revoked at</dt>
        <dd data-testid={`app-tombstone-${row.id}`}>
          {row.revokedAt} — the signed tombstone. Nothing is erased: the revision
          history stays readable and the id is spent, so it can never be
          re-registered into a new app that inherits this one’s installations.
        </dd>
      </>}
    </dl>
    {row.state === 'active' && <>
      {ownerSigned && <button type="button" data-testid={`app-revoke-${row.id}`} disabled={disabled}
        onClick={() => onConfirm({ type: 'revoke-app', app: row }, `Revoke the application ${row.name}`)}>Review revocation</button>}
      <form data-testid={`app-install-${row.id}`} onSubmit={(event) => {
        event.preventDefault()
        onInstall({ app: row, team, targetPubkey: target.trim(), scopeProfiles: profiles, redirectUri: redirect.trim() })
      }}>
        <fieldset disabled={disabled}><legend>Install {row.name}</legend>
          <label>Team <select data-testid={`app-install-team-${row.id}`} value={team} onChange={(event) => setTeam(event.currentTarget.value)} required>
            {snapshot.teams.rows.map((candidate) => <option value={candidate.coordinate}>{candidate.displayName}</option>)}
          </select></label>
          <label>Application public key <input data-testid={`app-install-target-${row.id}`} value={target} pattern="[0-9a-f]{64}" onInput={(event) => setTarget(event.currentTarget.value)} required /></label>
          <label>Return URL <input data-testid={`app-install-redirect-${row.id}`} value={redirect} onInput={(event) => setRedirect(event.currentTarget.value)} required /></label>
          <fieldset><legend>Consent to</legend>
            {row.scopeProfiles.map((profile) => <label key={profile}>
              <input type="checkbox" data-testid={`app-install-profile-${row.id}-${profile}`} checked={profiles.includes(profile)}
                onChange={() => setProfiles(toggle(profiles, profile))} />
              {profile}
            </label>)}
          </fieldset>
          <button type="submit" data-testid={`app-install-submit-${row.id}`}>Sign consent and continue</button>
        </fieldset>
      </form>
    </>}
  </article>
}
