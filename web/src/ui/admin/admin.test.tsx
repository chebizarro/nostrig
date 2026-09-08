/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { AdminSnapshot } from '../../domain/entities/admin-types'
import { runAxe, formatAxeViolations } from '../../test/a11y'
import type { AdminAction } from '../../domain/mutation/admin-planner'
import { planAdminAction } from '../../domain/mutation/admin-planner'
import { AdminScreen } from './admin-screen'

const key = (char: string) => char.repeat(64)
const repository = `30617:${key('a')}:repo`, organization = 'org-coordinate', team = 'team-coordinate', event = key('d')
const snapshot: AdminSnapshot = {
  generationId: 'g', repository,
  organizations: { rows: [{ coordinate: organization, id: 'org', displayName: 'Engineering', visibility: 'private', sourceEventId: event }], count: 1 },
  teams: { rows: [{ coordinate: team, organization, parent: null, id: 'team', displayName: 'Web', visibility: 'public', sourceEventId: event }], count: 1 },
  grants: { rows: [{ coordinate: 'grant', team, principal: key('c'), grantId: key('e'), state: 'active', roles: ['team-member'], repositoryScopes: [repository], methodScopes: [], expiresAt: null, policy: 'policy', policyEventId: event, frontier: [key('e')], sourceEventId: event, appCoordinate: null }], count: 1 },
  workflows: { rows: [{ coordinate: 'workflow', scope: repository, repository, team: null, policy: 'policy', policyEventId: event, sourceEventId: event, initialStateId: 'open', states: [{ id: 'open', name: 'Open', category: 'unstarted', disabled: false }], data: { priorities: [0,1,2,3,4] } }], count: 1 },
  templates: { rows: [{ coordinate: 'template', scope: repository, sourceEventId: event, template: { schema: 'manifest.template.v1', repository, template_id: 'bug', variant: 'issue', policy: 'policy', policy_event_id: event, name: 'Bug', issue: { title_pattern: 'Bug' } } }], count: 1 },
  apps: { rows: [{
    coordinate: `30910:${key('a')}:app`, id: 'helpdesk', repository, name: 'Helpdesk Bridge',
    homepageUrl: `${'http'}s://apps.example.com/helpdesk`,
    redirectUriPatterns: [`${'http'}s://apps.example.com/callback`],
    scopeProfiles: ['comment:write', 'task:read'], contactPubkey: key('c'),
    action: 'register', state: 'active', revokedAt: null, originsEventId: event,
    previousEventId: null, sourceEventId: event,
  }], count: 1 },
  customerOps: { routingRules: null, slaPolicy: null, conversationOrigins: null },
  identity: { authority: { authorityPubkey: key('b'), issuerCount: 1, samlIssuerCount: 0, scimConfigured: true, sourceEventId: key('8') }, bindings: { rows: [{ pubkey: key('c'), issuer: 'https://idp.example', state: 'active', action: 'bind', sourceEventId: key('9') }], count: 1 } },
  viewer: { level: 'owner', canGrant: true, canRevoke: true, canPublishWorkflow: true, canPublishTemplate: true, canConfigureCustomerOps: true, canManageApps: true, canViewIdentity: true, grantId: null, methodScopes: null, policy: 'policy', policyEventId: event, coordinator: key('b'), evidenceEventIds: [event], complete: true, reason: null },
  evidence: { coverage: 'complete', offline: false, reasons: [], relays: ['wss://relay'], relaysAnswering: ['wss://relay'], filterDigests: ['f'], lastSuccessAt: 1, highWaterCreatedAt: 1 },
}

afterEach(cleanup)

describe('accessible administration', () => {
  it('supports arrow-key tabs, confirmation focus restoration, and Escape cancellation', () => {
    const navigate = vi.fn()
    const { rerender } = render(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="hierarchy" busy={false} onNavigate={navigate} onAction={vi.fn()} />)
    const hierarchy = screen.getByRole('tab', { name: 'Organization and teams' }); hierarchy.focus(); fireEvent.keyDown(hierarchy, { key: 'ArrowRight' })
    expect(navigate).toHaveBeenCalledWith('identity')
    rerender(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="grants" busy={false} onNavigate={navigate} onAction={vi.fn()} />)
    const review = screen.getByRole('button', { name: 'Review revocation' }); review.focus(); fireEvent.click(review)
    expect(screen.getByRole('dialog')).toBeInTheDocument(); expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus()
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' })
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument(); expect(review).toHaveFocus()
  })

  it.each([1280, 360])('passes axe at %spx for tabs, tables, editors, and dialog', async (width) => {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: width })
    const { container, rerender } = render(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="workflows" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} />)
    let results = await runAxe(container); expect(results.violations, formatAxeViolations(results)).toEqual([])
    rerender(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="templates" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Review template update' }))
    results = await runAxe(container); expect(results.violations, formatAxeViolations(results)).toEqual([])
  })

  it('renders binding status read-only without PII or authorization ambiguity', () => {
    render(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="identity" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} />)
    expect(screen.getByText(/signed grants alone authorize access/i)).toBeVisible()
    expect(screen.getByText('https://idp.example')).toBeVisible()
    expect(screen.getByText(key('c'))).toBeVisible()
    expect(screen.queryByRole('button', { name: /bind|grant|revoke/i })).not.toBeInTheDocument()
    expect(document.body).not.toHaveTextContent('employee@example.com')
  })

  it('renders a SAML binding and reports the SAML allowlist apart from the OIDC one', () => {
    const samlSnapshot = {
      ...snapshot,
      identity: {
        authority: { ...snapshot.identity.authority!, issuerCount: 0, samlIssuerCount: 1 },
        bindings: { rows: [{ pubkey: key('c'), issuer: 'https://saml.example.com', state: 'active' as const, action: 'bind' as const, sourceEventId: key('9') }], count: 1 },
      },
    }
    render(<AdminScreen snapshot={samlSnapshot} evidence={snapshot.evidence} section="identity" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} />)
    // The row renders rather than the panel blanking, which is the failure the
    // decoder used to produce for any authority carrying saml_issuers.
    expect(screen.getByText('https://saml.example.com')).toBeVisible()
    // The two allowlists are reported separately: an operator reading "1"
    // next to OIDC when the issuer is SAML cannot act on it.
    expect(screen.getByText('Allowed SAML issuers').nextElementSibling).toHaveTextContent('1')
    expect(screen.getByText('Allowed OIDC issuers').nextElementSibling).toHaveTextContent('0')
  })

  it('uses honest private-team language and refuses partial browser membership mutations', () => {
    const privateSnapshot = { ...snapshot, teams: { rows: snapshot.teams.rows.map((team) => ({ ...team, visibility: 'private' })), count: 1 } }
    render(<AdminScreen snapshot={privateSnapshot} evidence={snapshot.evidence} section="grants" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} />)
    expect(screen.getByText(/metadata remains visible on public relays/i)).toHaveTextContent('Phase 2 PARTIAL')
    expect(screen.getByText(/grouped CLI rotation and distribution workflow/i)).toBeVisible()
    expect(screen.getByRole('button', { name: 'Review grant' })).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Review revocation' })).not.toBeInTheDocument()
  })

  // nostrig-ifro. An installation is an ordinary grant carrying one extra
  // block, so on this table it was `integration-bot` and nothing else --
  // identical to a hand-issued bot grant, with the app it delegates to nowhere
  // on screen. WHICH APP is the whole question an operator has here.
  it('names the app an installation installs, and links it only when the registration is observed', () => {
    const installation = {
      ...snapshot.grants.rows[0]!, coordinate: 'install', principal: key('f'), grantId: key('1'),
      roles: ['integration-bot' as const], appCoordinate: snapshot.apps.rows[0]!.coordinate,
    }
    const navigate = vi.fn()
    const installed = { ...snapshot, grants: { count: 2, rows: [...snapshot.grants.rows, installation] } }
    const { rerender } = render(<AdminScreen snapshot={installed} evidence={snapshot.evidence} section="grants" busy={false} onNavigate={navigate} onAction={vi.fn()} />)

    // The observed registration is reachable: the coordinate is a control that
    // takes the operator to the row where it becomes a name and a scope list.
    const link = screen.getByTestId('grant-app-link')
    expect(link).toHaveTextContent(snapshot.apps.rows[0]!.coordinate)
    fireEvent.click(link)
    expect(navigate).toHaveBeenCalledWith('apps')

    // And an ordinary grant claims no app at all, so the column distinguishes
    // rather than decorates.
    const rows = screen.getAllByTestId('grant-row')
    expect(rows.map((row) => row.getAttribute('data-app-coordinate'))).toEqual(['', snapshot.apps.rows[0]!.coordinate])

    // A revoked registration renders every installation of it inert while the
    // grant still reads `active`. That is exactly the state an operator must
    // not have to infer, so it is said rather than left to the apps panel.
    rerender(<AdminScreen snapshot={{ ...installed, apps: { count: 1, rows: [{ ...snapshot.apps.rows[0]!, state: 'revoked' as const, revokedAt: 10 }] } }} evidence={snapshot.evidence} section="grants" busy={false} onNavigate={navigate} onAction={vi.fn()} />)
    expect(screen.getByTestId('grant-app-revoked')).toHaveTextContent('admits nothing')

    // With no observed registration the coordinate is plain text: this client
    // cannot prove the app exists, and a link to a row that is not there would
    // claim otherwise. It is also what a viewer who may revoke grants but may
    // not manage apps sees, because it observes no registrations at all.
    rerender(<AdminScreen snapshot={{ ...installed, apps: { count: 0, rows: [] } }} evidence={snapshot.evidence} section="grants" busy={false} onNavigate={navigate} onAction={vi.fn()} />)
    expect(screen.queryByTestId('grant-app-link')).not.toBeInTheDocument()
    expect(screen.getByTestId('grant-app-coordinate')).toHaveTextContent(snapshot.apps.rows[0]!.coordinate)
  })

  // Found by the e2e suite while adding the column above: reading the apps
  // collection to render GRANTS made a snapshot without one throw, and the
  // whole panel -- issue form, table, every revocation control -- disappeared.
  // The snapshot crosses a postMessage boundary from a Worker that need not be
  // this build, so "the field is not there" is a shape that really arrives.
  it('renders the grants panel from a snapshot that predates the application column', () => {
    const { apps: _apps, ...withoutApps } = snapshot
    const stale = { ...withoutApps, grants: { count: 1, rows: snapshot.grants.rows.map(({ appCoordinate: _drop, ...row }) => row) } }
    render(<AdminScreen snapshot={stale as unknown as AdminSnapshot} evidence={snapshot.evidence} section="grants" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} />)
    expect(screen.getByRole('button', { name: 'Review revocation' })).toBeVisible()
    expect(screen.getByTestId('grant-row')).toHaveAttribute('data-app-coordinate', '')
  })

  it('retains certified administration beside a pending receipt', () => {
    render(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="hierarchy" busy={false} intents={[{ id: 'q1', queueId: 'q1', kind: 'admin-action', subjectId: 'grant', label: 'Administrative grant', phase: 'publishing', createdAt: 1 }]} onNavigate={vi.fn()} onAction={vi.fn()} />)
    expect(screen.getByText('Authority:')).toBeVisible()
    expect(screen.getByTestId('pending-intent')).toHaveTextContent('Certified state is unchanged')
  })

  it('renders no signing controls for an unauthorized snapshot', () => {
    render(<AdminScreen snapshot={{ ...snapshot, organizations: { rows: [], count: 0 }, teams: { rows: [], count: 0 }, grants: { rows: [], count: 0 }, workflows: { rows: [], count: 0 }, templates: { rows: [], count: 0 }, viewer: { ...snapshot.viewer, level: 'none', canGrant: false, canRevoke: false, canPublishWorkflow: false, canPublishTemplate: false } }} evidence={snapshot.evidence} busy={false} onNavigate={vi.fn()} onAction={vi.fn()} />)
    expect(screen.getByText(/not authorized/i)).toBeInTheDocument(); expect(screen.queryByText(/sign and publish/i)).not.toBeInTheDocument()
  })
})

describe('the app registrations panel', () => {
  it('shows what an operator must know before installing, and only visible counts', () => {
    render(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="apps" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} onInstall={vi.fn()} />)
    // Visibility decided the rows; the count reports the rows it is showing.
    expect(screen.getByTestId('app-registrations')).toHaveTextContent('1 visible app registrations')
    expect(screen.getByTestId('app-state-helpdesk')).toHaveTextContent('active')
    expect(screen.getByTestId('app-patterns-helpdesk')).toHaveTextContent('/callback')
    expect(screen.getByTestId('app-profiles-helpdesk')).toHaveTextContent('comment:write, task:read')
  })

  it('hands the install request up rather than acting on it, and refuses a spent app', () => {
    const onInstall = vi.fn()
    const { rerender } = render(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="apps" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} onInstall={onInstall} />)
    fireEvent.input(screen.getByTestId('app-install-target-helpdesk'), { target: { value: key('7') } })
    fireEvent.input(screen.getByTestId('app-install-redirect-helpdesk'), { target: { value: `${'http'}s://apps.example.com/callback` } })
    fireEvent.submit(screen.getByTestId('app-install-helpdesk'))
    expect(onInstall).toHaveBeenCalledWith(expect.objectContaining({ targetPubkey: key('7'), scopeProfiles: ['comment:write', 'task:read'] }))

    const spent = { ...snapshot, apps: { rows: [{ ...snapshot.apps.rows[0]!, state: 'revoked' as const, revokedAt: 1700000000, action: 'revoke' as const }], count: 1 } }
    rerender(<AdminScreen snapshot={spent} evidence={snapshot.evidence} section="apps" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} onInstall={onInstall} />)
    expect(screen.getByTestId('app-tombstone-helpdesk')).toHaveTextContent('spent')
    expect(screen.queryByTestId('app-install-submit-helpdesk')).not.toBeInTheDocument()
    expect(screen.queryByTestId('app-revoke-helpdesk')).not.toBeInTheDocument()
  })

  it('shows registrations but no publishing form to a non-owner manager', () => {
    const granted = { ...snapshot, viewer: { ...snapshot.viewer, level: 'grant' as const } }
    render(<AdminScreen snapshot={granted} evidence={snapshot.evidence} section="apps" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} onInstall={vi.fn()} />)
    expect(screen.getByTestId('apps-owner-only')).toBeVisible()
    expect(screen.queryByTestId('app-register-form')).not.toBeInTheDocument()
    expect(screen.queryByTestId('app-revoke-helpdesk')).not.toBeInTheDocument()
    // Installing is still offered: consenting to an installation is a grant the
    // installer signs, not a change to repository-wide registration state.
    expect(screen.getByTestId('app-install-submit-helpdesk')).toBeVisible()
  })

  it('passes axe with the registration and consent forms rendered', async () => {
    const { container } = render(<AdminScreen snapshot={snapshot} evidence={snapshot.evidence} section="apps" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} onInstall={vi.fn()} />)
    const results = await runAxe(container)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
  })
})

// Shared by the register and revise describes below.
const appRow = snapshot.apps.rows[0]!
const originsRow = {
  sourceEventId: key('9'),
  data: {
    schema: 'manifest.conversation-origins.v1', repository, policy: 'policy',
    policy_event_id: event, origins: [`${'http'}s://apps.example.com`],
  },
}
// The panel's own fixture pins no allowlist, and a registration may not commit
// to an origin nobody has signed. A revision therefore needs one observed,
// exactly as a registration does -- which is why the register and revise
// describes below share this snapshot rather than each building their own.
const withOrigins: AdminSnapshot = {
  ...snapshot,
  customerOps: { ...snapshot.customerOps, conversationOrigins: originsRow },
}
const ownerContext = { online: true, signerPubkey: key('a'), configuredCoordinator: key('b'), createdAt: 100 }
const renderApps = (model: AdminSnapshot, onAction = vi.fn()) => {
  const result = render(<AdminScreen snapshot={model} evidence={model.evidence} section="apps" busy={false} onNavigate={vi.fn()} onAction={onAction} onInstall={vi.fn()} />)
  return { ...result, onAction }
}

/**
 * The revision surface (nostrig-4smd).
 *
 * `update-app` was planned and tested with no way to reach it. These hold the
 * form to the planner: what it offers is what a revision may move, what it
 * refuses is what the planner refuses and in the planner's words, and the CAS
 * it plans names the revision the operator was actually looking at.
 */
describe('revising an app registration', () => {

  it('seeds the form from the observed revision and does not offer the identity', () => {
    renderApps(withOrigins)
    expect(screen.getByTestId('app-update-name-helpdesk')).toHaveValue('Helpdesk Bridge')
    expect(screen.getByTestId('app-update-homepage-helpdesk')).toHaveValue(appRow.homepageUrl)
    expect(screen.getByTestId('app-update-contact-helpdesk')).toHaveValue(key('c'))
    expect(screen.getByTestId('app-update-patterns-helpdesk')).toHaveValue(appRow.redirectUriPatterns.join('\n'))
    expect(screen.getByTestId('app-update-profile-helpdesk-task:read')).toBeChecked()
    expect(screen.getByTestId('app-update-profile-helpdesk-task:write')).not.toBeChecked()
    // The id is stated and unreachable: an app's id is what its installations
    // point at, so a form that let it be typed would be offering a change the
    // planner exists to refuse.
    expect(screen.getByTestId('app-update-id-helpdesk')).toHaveTextContent('helpdesk')
    expect(screen.queryByTestId('app-update-id-input-helpdesk')).not.toBeInTheDocument()
    // The CAS base is named, not implied.
    expect(screen.getByTestId('app-update-helpdesk')).toHaveTextContent(appRow.sourceEventId.slice(0, 12))
  })

  it('plans a confirmed revision through the admin planner under compare-and-set', () => {
    const { onAction } = renderApps(withOrigins)
    fireEvent.input(screen.getByTestId('app-update-name-helpdesk'), { target: { value: 'Helpdesk Bridge II' } })
    fireEvent.click(screen.getByTestId('app-update-profile-helpdesk-comment:write'))
    fireEvent.submit(screen.getByTestId('app-update-helpdesk'))
    // Nothing is published from a form. The confirmation is the seam.
    expect(onAction).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Sign and publish' }))
    expect(onAction).toHaveBeenCalledTimes(1)
    const action = onAction.mock.calls[0]![0] as AdminAction
    expect(action).toMatchObject({
      type: 'update-app', app: appRow,
      draft: { id: 'helpdesk', name: 'Helpdesk Bridge II', scopeProfiles: ['task:read'] },
    })
    // And it is a real plan, not a shape that merely type-checks.
    const plan = planAdminAction(withOrigins, action, ownerContext)
    expect(plan.kind).toBe('mutation'); if (plan.kind !== 'mutation') return
    expect(plan.cliOperation).toBe('app-update')
    expect(plan.expectedEventId).toBe(appRow.sourceEventId)
    const body = JSON.parse(plan.unsignedEvent.content) as { data: Record<string, unknown> }
    expect(body.data['action']).toBe('update')
    expect(body.data['name']).toBe('Helpdesk Bridge II')
    expect(body.data['scope_profiles']).toEqual(['task:read'])
  })

  it('shows the planner\'s own refusal at the field and publishes nothing', () => {
    const { onAction } = renderApps(withOrigins)
    fireEvent.input(screen.getByTestId('app-update-patterns-helpdesk'), { target: { value: `${'http'}s://*.example.com/callback` } })
    const refusal = screen.getByTestId('app-update-refusal-helpdesk')
    expect(refusal).toHaveTextContent('trailing /* wildcard')
    expect(screen.getByTestId('app-update-submit-helpdesk')).toBeDisabled()
    fireEvent.submit(screen.getByTestId('app-update-helpdesk'))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(onAction).not.toHaveBeenCalled()
    // The same sentence the plan would have refused with, so the two cannot
    // teach an operator different vocabularies for one rule.
    const planned = planAdminAction(withOrigins, {
      type: 'update-app', app: appRow,
      draft: { id: 'helpdesk', name: appRow.name, homepageUrl: appRow.homepageUrl, contactPubkey: appRow.contactPubkey, redirectUriPatterns: [`${'http'}s://*.example.com/callback`], scopeProfiles: appRow.scopeProfiles },
    }, ownerContext)
    expect(planned).toEqual({ kind: 'refused', reason: refusal.textContent })
  })

  it('says why a revision cannot be drafted before an allowlist is observed', () => {
    renderApps(snapshot)
    expect(screen.getByTestId('app-update-refusal-helpdesk')).toHaveTextContent('conversation-origins allowlist')
    expect(screen.getByTestId('app-update-submit-helpdesk')).toBeDisabled()
  })

  it('reseeds onto a newer revision rather than editing against a stale one', () => {
    const { rerender } = renderApps(withOrigins)
    fireEvent.input(screen.getByTestId('app-update-name-helpdesk'), { target: { value: 'Half-typed' } })
    const next = {
      ...withOrigins,
      apps: { rows: [{ ...appRow, name: 'Helpdesk Bridge II', scopeProfiles: ['task:read'], action: 'update' as const, previousEventId: appRow.sourceEventId, sourceEventId: key('5') }], count: 1 },
    }
    rerender(<AdminScreen snapshot={next} evidence={next.evidence} section="apps" busy={false} onNavigate={vi.fn()} onAction={vi.fn()} onInstall={vi.fn()} />)
    // A newer signed revision replaces what the form was editing. Keeping the
    // half-typed draft would let an operator publish a CAS against a revision
    // that is no longer the observed one, and would leave the consent form
    // still offering a profile this revision no longer declares.
    expect(screen.getByTestId('app-update-name-helpdesk')).toHaveValue('Helpdesk Bridge II')
    expect(screen.getByTestId('app-update-profile-helpdesk-comment:write')).not.toBeChecked()
    expect(screen.getByTestId('app-update-helpdesk')).toHaveTextContent(key('5').slice(0, 12))
    expect(screen.queryByTestId(`app-install-profile-helpdesk-comment:write`)).not.toBeInTheDocument()
  })

  it('offers no revision form for a spent registration or to a non-owner manager', () => {
    const spent = { ...withOrigins, apps: { rows: [{ ...appRow, state: 'revoked' as const, revokedAt: 1, action: 'revoke' as const }], count: 1 } }
    const { unmount } = renderApps(spent)
    expect(screen.queryByTestId('app-update-helpdesk')).not.toBeInTheDocument()
    unmount()
    renderApps({ ...withOrigins, viewer: { ...withOrigins.viewer, level: 'grant' as const } })
    expect(screen.queryByTestId('app-update-helpdesk')).not.toBeInTheDocument()
    expect(screen.getByTestId('apps-owner-only')).toBeVisible()
  })

  it('passes axe with the revision form and its refusal rendered', async () => {
    const { container, unmount } = renderApps(withOrigins)
    let results = await runAxe(container)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
    unmount()
    const refused = renderApps(snapshot)
    results = await runAxe(refused.container)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
  })
})

/**
 * The registration surface (nostrig-jarj).
 *
 * The register form planned unconditionally: a draft the planner would refuse
 * was carried all the way into the confirmation dialog, and the operator was
 * told only after agreeing to sign. It now shares the revision form's
 * `appRegistrationDraftRefusal`, so both surfaces refuse the same drafts, in
 * the planner's own words, at the field.
 *
 * `null` for the previous revision is what makes the helper answer as a
 * REGISTRATION rather than a revision, which is the only way the spent-or-live
 * id rule is reachable at all.
 */
describe('registering an app registration', () => {
  const publishable = {
    id: 'reporting', name: 'Reporting Bridge',
    homepageUrl: `${'http'}s://apps.example.com/reporting`,
    contactPubkey: key('c'),
    redirectUriPatterns: [`${'http'}s://apps.example.com/callback`],
    scopeProfiles: ['task:read'],
  }
  const fill = (draft: typeof publishable) => {
    fireEvent.input(screen.getByTestId('app-id'), { target: { value: draft.id } })
    fireEvent.input(screen.getByTestId('app-name'), { target: { value: draft.name } })
    fireEvent.input(screen.getByTestId('app-homepage'), { target: { value: draft.homepageUrl } })
    fireEvent.input(screen.getByTestId('app-contact'), { target: { value: draft.contactPubkey } })
    fireEvent.input(screen.getByTestId('app-redirect-patterns'), { target: { value: draft.redirectUriPatterns.join('\n') } })
    for (const profile of draft.scopeProfiles) fireEvent.click(screen.getByTestId(`app-profile-${profile}`))
  }

  it('refuses a bad draft at the field, before submit, and publishes nothing', () => {
    const { onAction } = renderApps(withOrigins)
    fireEvent.input(screen.getByTestId('app-id'), { target: { value: 'Helpdesk' } })
    // Shown while typing, not after confirming.
    const refusal = screen.getByTestId('app-register-refusal')
    expect(refusal).toHaveTextContent('app id must be a canonical lowercase identifier')
    expect(refusal).toHaveAttribute('role', 'alert')
    expect(screen.getByTestId('app-register-submit')).toBeDisabled()
    fireEvent.submit(screen.getByTestId('app-register-form'))
    // The confirmation dialog is where this used to be caught. It never opens.
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(onAction).not.toHaveBeenCalled()
  })

  it('refuses a claimed app id in the exact words the plan would refuse with', () => {
    const { onAction } = renderApps(withOrigins)
    // `helpdesk` is the registration already in the snapshot. Re-registering a
    // live or spent id would create a new app inheriting the old one's
    // installations, and this rule is register-only: a revision keeps its id.
    const claimed = { ...publishable, id: appRow.id }
    fill(claimed)
    const refusal = screen.getByTestId('app-register-refusal')
    expect(refusal).toHaveTextContent('that app id is already registered in this repository')
    expect(screen.getByTestId('app-register-submit')).toBeDisabled()
    fireEvent.submit(screen.getByTestId('app-register-form'))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(onAction).not.toHaveBeenCalled()
    // The same sentence, so the field and the plan cannot teach an operator two
    // vocabularies for one rule.
    expect(planAdminAction(withOrigins, { type: 'register-app', draft: claimed }, ownerContext))
      .toEqual({ kind: 'refused', reason: refusal.textContent })
  })

  it('says why nothing can be registered before an allowlist is observed', () => {
    // `snapshot` pins no conversation-origins allowlist. The refusal is about
    // signed state rather than about what was typed, but it still has to be
    // typed at before an alert about it is honest.
    renderApps(snapshot)
    fireEvent.input(screen.getByTestId('app-id'), { target: { value: publishable.id } })
    expect(screen.getByTestId('app-register-refusal')).toHaveTextContent('conversation-origins allowlist')
    expect(screen.getByTestId('app-register-submit')).toBeDisabled()
  })

  it('does not accuse an untouched form, and offers it no submit either', () => {
    renderApps(withOrigins)
    // An empty draft always refuses, so wiring the alert to the refusal alone
    // would open this screen with an error about nothing the operator did.
    expect(screen.queryByTestId('app-register-refusal')).not.toBeInTheDocument()
    // The button is still disabled: an empty draft is genuinely unpublishable.
    expect(screen.getByTestId('app-register-submit')).toBeDisabled()
  })

  it('still carries a publishable draft to the confirmation it always required', () => {
    const { onAction } = renderApps(withOrigins)
    fill(publishable)
    expect(screen.queryByTestId('app-register-refusal')).not.toBeInTheDocument()
    expect(screen.getByTestId('app-register-submit')).toBeEnabled()
    fireEvent.submit(screen.getByTestId('app-register-form'))
    // Nothing is published from a form; the confirmation is still the seam.
    expect(onAction).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Sign and publish' }))
    expect(onAction).toHaveBeenCalledTimes(1)
    expect(onAction.mock.calls[0]![0]).toMatchObject({ type: 'register-app', draft: publishable })
  })

  it('passes axe with the registration refusal rendered', async () => {
    const { container } = renderApps(withOrigins)
    fireEvent.input(screen.getByTestId('app-id'), { target: { value: 'Helpdesk' } })
    expect(screen.getByTestId('app-register-refusal')).toBeVisible()
    const results = await runAxe(container)
    expect(results.violations, formatAxeViolations(results)).toEqual([])
  })
})
