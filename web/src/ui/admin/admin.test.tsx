/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { AdminSnapshot } from '../../domain/entities/admin-types'
import { runAxe, formatAxeViolations } from '../../test/a11y'
import { AdminScreen } from './admin-screen'

const key = (char: string) => char.repeat(64)
const repository = `30617:${key('a')}:repo`, organization = 'org-coordinate', team = 'team-coordinate', event = key('d')
const snapshot: AdminSnapshot = {
  generationId: 'g', repository,
  organizations: { rows: [{ coordinate: organization, id: 'org', displayName: 'Engineering', visibility: 'private', sourceEventId: event }], count: 1 },
  teams: { rows: [{ coordinate: team, organization, parent: null, id: 'team', displayName: 'Web', visibility: 'public', sourceEventId: event }], count: 1 },
  grants: { rows: [{ coordinate: 'grant', team, principal: key('c'), grantId: key('e'), state: 'active', roles: ['team-member'], repositoryScopes: [repository], methodScopes: [], expiresAt: null, policy: 'policy', policyEventId: event, frontier: [key('e')], sourceEventId: event }], count: 1 },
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
