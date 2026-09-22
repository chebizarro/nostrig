import { useState } from 'preact/hooks'
import { appRegistrationDraftRefusal } from '../../domain/mutation/admin-planner'
import type { AdminAction, AppRegistrationDraft } from '../../domain/mutation/admin-planner'
import type { AppInstallRequest } from '../../domain/mutation/app-install-planner'
import { INSTALLABLE_SCOPE_PROFILES } from '../../domain/mutation/app-install-planner'
import type { AdminSnapshot, AppRegistrationAdminRow } from '../../domain/entities/admin-types'
import { repositoryOwner } from '../../app/view-models'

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
 *
 * Revision (nostrig-4smd) is offered on the row rather than in a second
 * top-level form, because a revision is always OF something: the fields are
 * seeded from the observed revision, and the compare-and-swap the planner builds
 * names that revision's event id. The app id is shown and not editable -- an
 * app's id is what its installations point at, so a revision may move every
 * other field and never that one, and the planner refuses in those words if
 * anything gets past this form.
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
  const [touched, setTouched] = useState(false)
  const owner = repositoryOwner(snapshot.repository)
  const ownerSigned = snapshot.viewer.level === 'owner'
  // The registration draft exactly as it would be submitted: the patterns
  // textarea is one field holding many values, and the refusal must be about
  // the lines the planner would receive rather than the text they were typed as.
  const registerDraft: AppRegistrationDraft = { ...draft, redirectUriPatterns: patternLines(patterns) }
  const registerRefusal = appRegistrationDraftRefusal(snapshot, registerDraft, null)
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
    {/*
      Registration is validated by the same `appRegistrationDraftRefusal` the
      revision form uses, passing `null` for the previous revision because there
      is none -- which is also what makes it answer about a spent or live id.
      The refusal is displayed and the submit is disabled while one stands, so
      an operator learns a draft is unpublishable at the field instead of after
      the confirmation dialog.

      The alert waits for the first input. An untouched form is empty, and an
      empty draft always refuses (an empty id is not a canonical identifier), so
      showing it on mount would be an error message about nothing the operator
      did -- while the native `required` attributes already say the fields are
      needed. The submit stays disabled the whole time regardless, because an
      empty draft is genuinely not publishable.
    */}
    {ownerSigned && <form data-testid="app-register-form" onInput={() => setTouched(true)} onSubmit={(event) => {
      event.preventDefault()
      if (registerRefusal !== null) return
      onConfirm(
        { type: 'register-app', draft: registerDraft },
        `Register the application ${draft.name || draft.id}`,
      )
    }}>
      <fieldset disabled={disabled}><legend>Register an application</legend>
        {/*
          The hyphen is escaped deliberately. `pattern` is compiled with the
          `v` flag, where a bare `-` following a range inside a character class
          is a syntax error ("Invalid character in character class") rather than
          a literal. A pattern that fails to compile is DROPPED, not enforced,
          so the unescaped form was a validation attribute that silently
          validated nothing. `[0-9a-f]{64}` elsewhere in this file has no class
          hyphen and is unaffected.
        */}
        <label>App id <input data-testid="app-id" value={draft.id} pattern="[a-z0-9][a-z0-9._\-]*[a-z0-9]|[a-z0-9]" onInput={(event) => setDraft({ ...draft, id: event.currentTarget.value })} required /></label>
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
        {touched && registerRefusal !== null && <p class="error" role="alert" data-testid="app-register-refusal">{registerRefusal}</p>}
        <button type="submit" data-testid="app-register-submit" disabled={registerRefusal !== null}>Review registration</button>
      </fieldset>
    </form>}
    {snapshot.apps.rows.length === 0
      ? <p data-testid="apps-empty">No signed app registration has been observed at this evidence frontier. That is not a claim that none exists.</p>
      : <ul data-testid="app-registration-list">
          {/*
            Keyed by the observed REVISION, not by the coordinate. Both the
            revision form and the consent form are seeded from this row, and
            when a newer revision lands those seeds are stale in a way that
            matters: a narrowed set of scope profiles would otherwise leave a
            half-filled consent form still offering the profiles the app no
            longer declares. Remounting on the new event id is the refresh.
          */}
          {snapshot.apps.rows.map((row) => <li key={`${row.coordinate}@${row.sourceEventId}`}>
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
  // Addressable and focusable so a grant that installs this app can send an
  // operator straight here. Coming from a grant row, the coordinate is all the
  // operator has; this is where it becomes a name, a homepage, and the scope
  // profiles the installation was consented against.
  return <article id={`app-registration-${row.id}`} tabIndex={-1} aria-label={row.name} data-testid={`app-${row.id}`} data-app-state={row.state}>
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
      {ownerSigned && <AppRegistrationEditor row={row} snapshot={snapshot} disabled={disabled} onConfirm={onConfirm} />}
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

/**
 * Revises one active registration.
 *
 * The refusal shown here is not a second opinion about what is publishable: it
 * is `appRegistrationDraftRefusal`, the planner's own draft rules, so an
 * operator reads the exact sentence the plan would have refused with and reads
 * it at the field rather than after confirming. The submit button is disabled
 * while a refusal stands, but the refusal is what is displayed -- a disabled
 * button that does not say why is a refusal nobody can act on.
 *
 * What this form cannot decide is deliberately left to the plan: whether a
 * signer is connected, whether it is the repository owner, and whether the
 * configured coordinator still matches signed policy are properties of the
 * session rather than of what was typed. The form is only offered to an
 * owner-signed viewer, and the planner refuses a non-owner in the protocol's
 * own words regardless of what any surface offers.
 */
function AppRegistrationEditor({ row, snapshot, disabled, onConfirm }: {
  row: AppRegistrationAdminRow
  snapshot: AdminSnapshot
  disabled: boolean
  onConfirm: (action: AdminAction, label: string) => void
}) {
  const [name, setName] = useState(row.name)
  const [homepageUrl, setHomepageUrl] = useState(row.homepageUrl)
  const [contactPubkey, setContactPubkey] = useState(row.contactPubkey)
  const [patterns, setPatterns] = useState(row.redirectUriPatterns.join('\n'))
  const [scopeProfiles, setScopeProfiles] = useState<readonly string[]>(row.scopeProfiles)
  const draft: AppRegistrationDraft = {
    id: row.id, name, homepageUrl, contactPubkey,
    redirectUriPatterns: patternLines(patterns), scopeProfiles,
  }
  const refusal = appRegistrationDraftRefusal(snapshot, draft, row)
  return <form data-testid={`app-update-${row.id}`} onSubmit={(event) => {
    event.preventDefault()
    if (refusal !== null) return
    onConfirm({ type: 'update-app', app: row, draft }, `Publish a revision of the application ${row.name}`)
  }}>
    <fieldset disabled={disabled}><legend>Revise {row.name}</legend>
      <p>
        This revision is compare-and-swapped against the observed revision
        <code> {row.sourceEventId.slice(0, 12)}…</code>. If a newer one lands
        first the coordinator refuses it rather than overwriting.
      </p>
      <p data-testid={`app-update-id-${row.id}`}>
        App id <code>{row.id}</code> — an app's id is what its installations
        point at, so it is not revisable. Spend this registration and register a
        new app instead.
      </p>
      <label>Display name <input data-testid={`app-update-name-${row.id}`} value={name} onInput={(event) => setName(event.currentTarget.value)} required /></label>
      <label>Homepage URL <input data-testid={`app-update-homepage-${row.id}`} value={homepageUrl} onInput={(event) => setHomepageUrl(event.currentTarget.value)} required /></label>
      <label>Contact public key <input data-testid={`app-update-contact-${row.id}`} value={contactPubkey} pattern="[0-9a-f]{64}" onInput={(event) => setContactPubkey(event.currentTarget.value)} required /></label>
      <label>Redirect URI patterns, one per line
        <textarea data-testid={`app-update-patterns-${row.id}`} rows={3} value={patterns} onInput={(event) => setPatterns(event.currentTarget.value)} required />
      </label>
      <fieldset><legend>Scope profiles this app may ever request</legend>
        {INSTALLABLE_SCOPE_PROFILES.map((profile) => <label key={profile}>
          <input type="checkbox" data-testid={`app-update-profile-${row.id}-${profile}`} checked={scopeProfiles.includes(profile)}
            onChange={() => setScopeProfiles(toggle(scopeProfiles, profile))} />
          {profile}
        </label>)}
      </fieldset>
      {refusal !== null && <p class="error" role="alert" data-testid={`app-update-refusal-${row.id}`}>{refusal}</p>}
      <button type="submit" data-testid={`app-update-submit-${row.id}`} disabled={refusal !== null}>Review revision</button>
    </fieldset>
  </form>
}
