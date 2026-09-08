import { expect, test, type Page } from '@playwright/test'
import {
  APP_ID, APP_NAME, APP_PRINCIPAL, CONTACT_PUBKEY, COORDINATOR_ORIGIN, COORDINATOR_RETURN_URL,
  InstallTargetService, NARROWED_METHOD_SCOPES, OTHER_APP_PRINCIPAL, SCOPE_EXCEEDING_MESSAGE,
  TARGET_ALTERNATE_URL, TARGET_CALLBACK_URL, TARGET_HOMEPAGE, TARGET_ORIGIN, TARGET_REDIRECT_PATTERN,
  deriveStateToken, installCoordinator, INSTALLER_PUBKEY,
} from './support/install-target'

/**
 * The delegated app installation, end to end and across two origins.
 *
 * This spec owns the redirect hand-off and nothing else owns it. The Go suite
 * owns admission -- `internal/taskfabric/app_install_test.go` decides whether a
 * grant is issued -- and the unit tests own the derivations. What only a browser
 * can prove, and what is proven here, is the JOURNEY: that an owner can register
 * an app on this screen, consent to a narrowed installation, be handed to a
 * different origin, be accepted there against a state token that origin derived
 * for itself, and come back to find the installation observed.
 *
 * The certification hold is asserted rather than assumed. Every request this
 * flow makes to the second origin is checked to be a top-level DOCUMENT
 * navigation, because that is the entire basis on which
 * `docs/designs/web-semantic-certification.md` admits the hand-off: the app makes
 * no request, receives no response, and parses no reply. `relay-only.spec.ts` is
 * untouched and still blocks every non-application origin; this fixture is
 * scoped to this spec, which is the other half of the same decision.
 *
 * Two boundaries from the same family are deliberately NOT re-asserted here,
 * because they already have owners and a second assertion of a rule is a second
 * place to have to change it:
 *
 *   - The app-registration filter family stays its own set (zwdz). That lives in
 *     `src/domain/relay/entity-plan-rule.test.ts`.
 *   - No new backend endpoint exists for this flow (qdnq's derived state). The
 *     journey below proves it by construction: the coordinator has no return
 *     route, and the browser reaches nothing but its own origin and one
 *     navigation.
 */

const TARGET_CALLBACK_PATTERN = /^https:\/\/install\.target\.test\/install\/callback\?/

/** Every origin this journey is allowed to touch, and how. */
function watchOrigins(page: Page): { violations: string[]; sockets: string[] } {
  const violations: string[] = []
  const sockets: string[] = []
  page.on('request', (request) => {
    const origin = new URL(request.url()).origin
    if (origin === COORDINATOR_ORIGIN) return
    // The one permitted crossing, and only as a navigation. An XHR, a fetch, or
    // a subresource here would be the app acting as a client of that origin.
    if (origin === TARGET_ORIGIN && request.resourceType() === 'document') return
    violations.push(`${request.resourceType()} ${request.url()}`)
  })
  page.on('websocket', (socket) => sockets.push(socket.url()))
  return { violations, sockets }
}

async function openAdmin(page: Page, section: 'apps' | 'grants'): Promise<void> {
  await page.evaluate((target) => {
    history.pushState(null, '', `/admin/${target}`)
    dispatchEvent(new PopStateEvent('popstate'))
  }, section)
}

/** Connects the signer and lands on the applications panel. */
async function connectAndOpenApps(page: Page): Promise<void> {
  await page.goto('/settings/identity')
  await page.getByTestId('connect-nip07').click()
  await openAdmin(page, 'apps')
}

/** The owner publishes a registration through the panel, and observes it. */
async function registerApp(page: Page): Promise<void> {
  await page.getByTestId('app-id').fill(APP_ID)
  await page.getByTestId('app-name').fill(APP_NAME)
  await page.getByTestId('app-homepage').fill(TARGET_HOMEPAGE)
  await page.getByTestId('app-contact').fill(CONTACT_PUBKEY)
  await page.getByTestId('app-redirect-patterns').fill(TARGET_REDIRECT_PATTERN)
  await page.getByTestId('app-profile-comment:write').check()
  await page.getByTestId('app-profile-task:read').check()
  await expect(page.getByTestId('app-register-submit')).toBeEnabled()
  await page.getByTestId('app-register-submit').click()
  await page.getByRole('button', { name: 'Sign and publish' }).click()

  // Wait for the relay to confirm receipt, then deliver the coordinator
  // response so the mutation is acknowledged and the row becomes visible.
  await expect(page.getByTestId('pending-intent')).toHaveAttribute('data-phase', 'published', { timeout: 2_000 })
  await page.evaluate(() => (window as any).__deliverCoordinatorResponse())
  await expect(page.getByTestId('pending-intent')).toHaveAttribute('data-phase', 'acknowledged', { timeout: 5_000 })

  // The registration is not claimed until it is observed, so the row appearing
  // is the read side catching up rather than the form asserting success.
  await expect(page.getByTestId(`app-${APP_ID}`)).toBeVisible()
}

interface ConsentOptions {
  readonly targetPubkey: string
  readonly redirectUri?: string
  readonly profiles?: readonly string[]
}

/**
 * Consents to one installation and waits for wherever the app puts the browser.
 *
 * The consent checkboxes start at everything the registration declares, so a
 * narrowed consent is expressed by unchecking -- which is what an operator does
 * and therefore what is driven here.
 */
async function consentToInstall(page: Page, options: ConsentOptions): Promise<void> {
  const wanted = options.profiles ?? ['comment:write']
  for (const profile of ['comment:write', 'task:read']) {
    const box = page.getByTestId(`app-install-profile-${APP_ID}-${profile}`)
    if (wanted.includes(profile)) await box.check()
    else await box.uncheck()
  }
  await page.getByTestId(`app-install-target-${APP_ID}`).fill(options.targetPubkey)
  await page.getByTestId(`app-install-redirect-${APP_ID}`).fill(options.redirectUri ?? TARGET_CALLBACK_URL)
  await page.getByTestId(`app-install-submit-${APP_ID}`).click()
}

/**
 * The App id `pattern` is enforced by the browser, not merely present.
 *
 * `pattern` is compiled with the `v` flag, under which a bare `-` after a range
 * in a character class is a SYNTAX ERROR rather than a literal. A pattern that
 * fails to compile is dropped and the field validates nothing -- silently, with
 * the attribute still sitting in the DOM looking like a constraint. So asserting
 * the attribute's presence would prove nothing; what is asserted here is the
 * browser's own verdict, `validity.patternMismatch`, which is only reachable
 * when the pattern actually compiled.
 *
 * The sweep is deliberately over EVERY patterned control on this panel rather
 * than the one field that regressed, so the next `pattern` added here inherits
 * the guard instead of needing a new test.
 */
test('the App id pattern compiles and refuses a non-canonical id client-side', async ({ context, page }) => {
  // Nothing is registered and no origin is crossed here; the service is
  // installed only because the coordinator's read side answers through its
  // bindings, so the panel has rows to render at all.
  await new InstallTargetService().serve(context)
  await installCoordinator(page, { methodScopes: NARROWED_METHOD_SCOPES })
  await connectAndOpenApps(page)

  const appId = page.getByTestId('app-id')
  await expect(appId).toHaveAttribute('pattern', /.+/)

  // The regression itself. `bad--id!!` is refused by the intended pattern and
  // admitted by a dropped one, so this assertion fails on the unescaped form.
  await appId.fill('bad--id!!')
  await expect
    .poll(() => appId.evaluate((node: HTMLInputElement) => node.validity.patternMismatch))
    .toBe(true)

  // ...and the pattern is not simply refusing everything: a canonical id, one
  // that exercises every literal the class is there to admit, is admitted.
  await appId.fill('my.app_1-x')
  await expect
    .poll(() => appId.evaluate((node: HTMLInputElement) => node.validity.patternMismatch))
    .toBe(false)

  // Every patterned control on the panel, compiled the way the browser compiles
  // it. A `v`-flag syntax error is what made the App id pattern dead, and it is
  // invisible to any assertion that only reads the attribute back.
  const uncompilable = await page.evaluate(() =>
    [...document.querySelectorAll<HTMLInputElement>('input[pattern]')]
      .map((node) => ({ testid: node.dataset.testid ?? node.name ?? '(unnamed)', pattern: node.pattern }))
      .filter((entry) => {
        try { new RegExp(`^(?:${entry.pattern})$`, 'v'); return false } catch { return true }
      }),
  )
  expect(uncompilable).toEqual([])
})

test('an owner registers an app, consents, is handed to the target origin, and returns to an observed installation', async ({ context, page }) => {
  const service = new InstallTargetService()
  await service.serve(context)
  await installCoordinator(page, { methodScopes: NARROWED_METHOD_SCOPES })
  const watch = watchOrigins(page)

  await connectAndOpenApps(page)
  await registerApp(page)

  // The signed event actually reached the relay, and it is a NIP-59 gift wrap
  // addressed to the coordinator under an ephemeral key (not the inner event).
  await expect.poll(() => page.evaluate(() => (window as any).__relayReceived.length)).toBe(1)
  const [published] = await page.evaluate(() => (window as any).__relayReceived)
  expect(published.kind).toBe(1059)
  expect(published.id).toMatch(/^[0-9a-f]{64}$/)
  expect(published.sig).toMatch(/^[0-9a-f]{128}$/)
  expect(published.pubkey).not.toBe(INSTALLER_PUBKEY)
  expect(published.tags).toContainEqual(['p', INSTALLER_PUBKEY])

  // The registration is the app's outer ceiling, and it is signed state rather
  // than anything this bundle knows: the return target below is only reachable
  // because the owner published a pattern that admits it.
  await expect(page.getByTestId(`app-patterns-${APP_ID}`)).toContainText(TARGET_REDIRECT_PATTERN)
  await expect(page.getByTestId(`app-profiles-${APP_ID}`)).toHaveText('comment:write, task:read')

  await consentToInstall(page, { targetPubkey: APP_PRINCIPAL })

  // A top-level navigation to a different origin, carrying the correlation
  // binding and the signed consent's event id -- and nothing that confers.
  await page.waitForURL(TARGET_CALLBACK_PATTERN)
  const handOff = new URL(page.url())
  expect(handOff.searchParams.get('state')).toMatch(/^[0-9a-f]{64}$/)
  expect(handOff.searchParams.get('challenge')).toMatch(/^[0-9a-f]{64}$/)

  // The target service derived the same state token from the consent it
  // resolved and from its own return URL, with no help from the client that
  // sent the browser. That is the whole content of the derived-state design.
  await expect(page.getByTestId('target-outcome')).toHaveAttribute('data-accepted', 'true')
  const consent = service.consentEvents.get(handOff.searchParams.get('challenge') as string)
  expect(consent, 'the signed consent reached the target service').toBeDefined()
  expect(deriveStateToken(consent!.content, TARGET_CALLBACK_URL)).toBe(handOff.searchParams.get('state'))

  const challenge = JSON.parse(consent!.content) as {
    scope_profiles: string[]; target_pubkey: string; issued_at: number; expires_at: number
  }
  expect(challenge.scope_profiles).toEqual(['comment:write'])
  expect(challenge.target_pubkey).toBe(APP_PRINCIPAL)
  // The redirect flow's narrowed lifetime (qdnq): it narrows the 600s wire
  // ceiling and never widens it.
  expect(challenge.expires_at - challenge.issued_at).toBe(300)

  await page.getByTestId('target-return').click()
  await expect(page).toHaveURL(COORDINATOR_RETURN_URL)

  // One installation, and it is an ordinary grant naming the app's key. There
  // is no separate installation surface, because an installation IS a grant.
  expect([...service.installations.values()]).toHaveLength(1)
  await connectAndOpenApps(page)
  await openAdmin(page, 'grants')
  const installed = page.getByRole('row').filter({ hasText: APP_PRINCIPAL.slice(0, 12) })
  await expect(installed).toHaveCount(1)
  await expect(installed.getByRole('cell', { name: 'integration-bot' })).toBeVisible()
  await expect(installed.getByRole('cell', { name: 'active', exact: true })).toBeVisible()

  // The certification hold: the only thing that ever crossed to the second
  // origin was the navigation itself.
  expect(watch.violations).toEqual([])
  expect(watch.sockets).toEqual([])
  expect(service.targetRequests.map((entry) => entry.resourceType)).toEqual(
    service.targetRequests.map(() => 'document'),
  )
  expect(service.targetRequests.length).toBeGreaterThan(0)
})

test('a scope-exceeding consent is refused in the coordinator’s exact words, and nothing is handed to another origin', async ({ context, page }) => {
  const service = new InstallTargetService()
  await service.serve(context)
  // A NARROWED grant. This is the condition zwd4's finding #4 names: without it
  // the client-side check can only ever refuse, never admit, so admitting
  // `comment:write` above and refusing `task:read` here are the same assertion
  // taken from both sides.
  await installCoordinator(page, { methodScopes: NARROWED_METHOD_SCOPES })

  await connectAndOpenApps(page)
  await registerApp(page)
  await consentToInstall(page, { targetPubkey: APP_PRINCIPAL, profiles: ['comment:write', 'task:read'] })

  await expect(page.getByTestId('mutation-outcome')).toHaveText(SCOPE_EXCEEDING_MESSAGE)
  // A refusal ends in this app. No consent was signed, so nothing exists that
  // another origin could have been handed.
  expect(new URL(page.url()).origin).toBe(COORDINATOR_ORIGIN)
  expect(service.targetRequests).toEqual([])
  expect(service.consentEvents.size).toBe(0)
})

/**
 * FAIL-IF-FIXED.
 *
 * An unnarrowed authority is passed THROUGH to the coordinator rather than
 * admitted by this client: the registry's role gate is not reproduced in the
 * browser, because a copy of the role table here would be a second source of
 * truth nothing forces to stay honest.
 *
 * So a consent that would exceed a narrowed grant is signed and handed off when
 * the viewer's grant narrows nothing. If this test ever fails, the browser has
 * started deciding authority for itself and that decision needs to be made
 * deliberately -- update this test only alongside that decision.
 */
test('an unnarrowed authority passes through to the coordinator instead of being admitted here', async ({ context, page }) => {
  const service = new InstallTargetService()
  await service.serve(context)
  await installCoordinator(page, { methodScopes: null })

  await connectAndOpenApps(page)
  await registerApp(page)
  await consentToInstall(page, { targetPubkey: APP_PRINCIPAL, profiles: ['comment:write', 'task:read'] })

  await page.waitForURL(TARGET_CALLBACK_PATTERN)
  const challenge = JSON.parse([...service.consentEvents.values()][0]!.content) as { scope_profiles: string[] }
  expect(challenge.scope_profiles).toEqual(['comment:write', 'task:read'])
})

test('a state token replayed onto a different application key is refused', async ({ context, page }) => {
  const service = new InstallTargetService()
  await service.serve(context)
  await installCoordinator(page, { methodScopes: NARROWED_METHOD_SCOPES })

  await connectAndOpenApps(page)
  await registerApp(page)

  // Observed but not consumed: this is the position somebody who can watch the
  // hand-off is in, and it is the only position from which a replay is even
  // attemptable.
  service.holdReturns = true

  await consentToInstall(page, { targetPubkey: APP_PRINCIPAL })
  await page.waitForURL(TARGET_CALLBACK_PATTERN)
  const first = new URL(page.url())

  await connectAndOpenApps(page)
  await consentToInstall(page, { targetPubkey: OTHER_APP_PRINCIPAL })
  await page.waitForURL(TARGET_CALLBACK_PATTERN)
  const second = new URL(page.url())

  service.holdReturns = false

  // Two consents, two tokens: the target key is inside the challenge and
  // therefore inside the token's preimage.
  expect(second.searchParams.get('state')).not.toBe(first.searchParams.get('state'))

  // The attack: present the first installation's state token alongside the
  // second installation's consent, to authorize a key the first consent never
  // named.
  const forged = new URL(TARGET_CALLBACK_URL)
  forged.searchParams.set('state', first.searchParams.get('state') as string)
  forged.searchParams.set('challenge', second.searchParams.get('challenge') as string)
  await page.goto(forged.toString())

  await expect(page.getByTestId('target-outcome')).toHaveAttribute('data-accepted', 'false')
  await expect(page.getByTestId('target-outcome')).toHaveText(
    'state token does not match this consent challenge and redirect_uri',
  )
  expect([...service.installations.values()]).toEqual([])

  // The second consent, presented with its OWN token, is accepted -- so what
  // the refusal above rejected is the recombination and not the consent.
  await page.goto(second.toString())
  await expect(page.getByTestId('target-outcome')).toHaveAttribute('data-accepted', 'true')
  expect([...service.installations.values()].map((entry) => entry.principal)).toEqual([OTHER_APP_PRINCIPAL])
})

test('a return to a different admitted redirect URI is refused', async ({ context, page }) => {
  const service = new InstallTargetService()
  await service.serve(context)
  await installCoordinator(page, { methodScopes: NARROWED_METHOD_SCOPES })

  await connectAndOpenApps(page)
  await registerApp(page)
  service.holdReturns = true
  await consentToInstall(page, { targetPubkey: APP_PRINCIPAL })
  await page.waitForURL(TARGET_CALLBACK_PATTERN)
  const handOff = new URL(page.url())
  service.holdReturns = false

  // Both URLs are admitted by the registration's wildcard pattern, so pattern
  // admission cannot be what refuses this -- only the state binding can. That
  // is the point of the case: admission answers "may the browser go there",
  // and the token answers "is this the place consent was given for".
  const moved = new URL(TARGET_ALTERNATE_URL)
  moved.searchParams.set('state', handOff.searchParams.get('state') as string)
  moved.searchParams.set('challenge', handOff.searchParams.get('challenge') as string)
  await page.goto(moved.toString())

  await expect(page.getByTestId('target-outcome')).toHaveText(
    'state token does not match this consent challenge and redirect_uri',
  )
  expect(service.installations.size).toBe(0)

  // And the same consent, returned where it was minted for, is accepted -- so
  // the refusal above is about the binding and not about the alternate path.
  await page.goto(handOff.toString())
  await expect(page.getByTestId('target-outcome')).toHaveAttribute('data-accepted', 'true')
  expect(service.installations.size).toBe(1)
})

test('an identical return delivered twice converges on one installation', async ({ context, page }) => {
  const service = new InstallTargetService()
  await service.serve(context)
  await installCoordinator(page, { methodScopes: NARROWED_METHOD_SCOPES })

  await connectAndOpenApps(page)
  await registerApp(page)
  await consentToInstall(page, { targetPubkey: APP_PRINCIPAL })
  await page.waitForURL(TARGET_CALLBACK_PATTERN)
  const handOff = page.url()

  await expect(page.getByTestId('target-outcome')).toHaveAttribute('data-accepted', 'true')
  const first = [...service.installations.values()][0]!

  // At-least-once delivery of one consent. An identical token presented twice
  // matches twice, and that is not a hole: nothing here burns a nonce, because
  // the same consent is the same installation. A replay barrier would turn a
  // retried hand-off into a failed one.
  //
  // Be exact about what this proves and what it does not. The browser-side fact
  // is that an identical return re-presents the identical (state token, consent
  // event id) pair -- convergence is possible because the correlation identity
  // is stable, which is a property of the derivation and is checked here. That
  // the coordinator's grant issue is itself idempotent over that pair is Go's,
  // and `internal/taskfabric/app_install_test.go` owns it; the fixture converges
  // by keying on the consent event id, which is the same thing the real grant
  // pins, so this test would notice a client that stopped re-deriving stably but
  // would not notice a coordinator that stopped converging.
  await page.goto(handOff)
  await expect(page.getByTestId('target-outcome')).toHaveAttribute('data-accepted', 'true')

  expect(service.installations.size).toBe(1)
  expect([...service.installations.values()][0]!.grantId).toBe(first.grantId)
  expect(service.verdicts.filter((verdict) => verdict.accepted).map((verdict) => verdict.grantId))
    .toEqual([first.grantId, first.grantId])

  // And the panel still shows one installation, not two.
  await connectAndOpenApps(page)
  await openAdmin(page, 'grants')
  await expect(page.getByRole('row').filter({ hasText: APP_PRINCIPAL.slice(0, 12) })).toHaveCount(1)
})
