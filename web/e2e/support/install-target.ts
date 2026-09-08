import { schnorr } from '@noble/curves/secp256k1'
import { sha256 } from '@noble/hashes/sha256'
import { bytesToHex, utf8ToBytes } from '@noble/hashes/utils'
import type { BrowserContext, Page } from '@playwright/test'

/**
 * The hermetic second-origin install target, and the coordinator-side mocks the
 * delegated install journey needs.
 *
 * WHY THIS FIXTURE EXISTS AT ALL, AND WHY IT LIVES HERE
 *
 * `docs/designs/web-semantic-certification.md` admits the redirect hand-off on
 * two conditions that must both keep holding, and this file is written to keep
 * them holding rather than to work around them:
 *
 *   1. The `https?://` ban in application source stands. Every origin literal
 *      below is TEST data. It reaches `src/` only the way a real deployment
 *      would -- through a signed conversation-origins allowlist and a signed app
 *      registration -- so the redirect target stays a runtime value.
 *   2. `relay-only.spec.ts` keeps blocking every non-application origin. This
 *      fixture is the install spec's own and is never installed there. Widening
 *      that spec to accommodate a redirect test would retire its assertion
 *      instead of extending it.
 *
 * WHAT "HERMETIC" MEANS HERE
 *
 * The target service is a real second origin as far as the browser is concerned
 * -- its own document, its own scripts, its own storage partition -- but it
 * binds no socket and resolves no name. Playwright's route seam serves it, and
 * the service's *backend* is this Node object: it holds the consent events it
 * would otherwise have read from a relay, it does the schnorr verification, and
 * it derives the state token independently.
 *
 * That last point is the reason the derivation below is hand-written rather than
 * imported from `src/domain/protocol/app-install.ts`. A test that recomputed the
 * token with the code under test would prove only that a function equals itself.
 * This is a second implementation, and the chain it closes is:
 *
 *     fixture (here)  ==  browser port (certified against the Go corpus)  ==  Go
 *
 * REAL SIGNATURES
 *
 * The mocked NIP-07 provider is a window shim, but the signature behind it is a
 * real schnorr signature over a real NIP-01 event id, produced in this process.
 * A fake signature would let the state token be derived over a challenge no key
 * ever committed to, which is precisely the thing the flow is supposed to bind.
 */

/* -------------------------------------------------------------------------- */
/* Identities and coordinates                                                  */
/* -------------------------------------------------------------------------- */

const INSTALLER_SECRET = new Uint8Array(32).fill(11)

/** The repository owner, who is also the installing principal. */
export const INSTALLER_PUBKEY = bytesToHex(schnorr.getPublicKey(INSTALLER_SECRET))

/** The key the application acts as. It is never the installer's own. */
export const APP_PRINCIPAL = bytesToHex(schnorr.getPublicKey(new Uint8Array(32).fill(22)))

/** A second application key, for the state-token replay attempt. */
export const OTHER_APP_PRINCIPAL = bytesToHex(schnorr.getPublicKey(new Uint8Array(32).fill(33)))

export const CONTACT_PUBKEY = bytesToHex(schnorr.getPublicKey(new Uint8Array(32).fill(44)))

export const REPOSITORY = `30617:${INSTALLER_PUBKEY}:app-install-e2e`
export const ORGANIZATION = `30910:${INSTALLER_PUBKEY}:org:${encodeURIComponent(REPOSITORY)}:org`
export const TEAM = `30910:${INSTALLER_PUBKEY}:team:${encodeURIComponent(ORGANIZATION)}:team`
export const POLICY = `30910:${INSTALLER_PUBKEY}:policy:${encodeURIComponent(REPOSITORY)}:current`

export const APP_ID = 'helpdesk'
export const APP_NAME = 'Helpdesk Bridge'
export const APP_COORDINATE = `30910:${INSTALLER_PUBKEY}:app:${encodeURIComponent(REPOSITORY)}:${APP_ID}`

/* -------------------------------------------------------------------------- */
/* Origins                                                                     */
/* -------------------------------------------------------------------------- */

export const COORDINATOR_ORIGIN = 'http://127.0.0.1:4173'
/** Where the installer's browser comes back to. Any application route will do:
 *  the coordinator has no dedicated return endpoint, because the hand-off
 *  confers nothing that would need one. */
export const COORDINATOR_RETURN_URL = `${COORDINATOR_ORIGIN}/admin/apps`

/** A reserved-TLD origin. Nothing resolves it; the route seam serves it. */
export const TARGET_ORIGIN = 'https://install.target.test'
export const TARGET_HOMEPAGE = `${TARGET_ORIGIN}/home`
/** One wildcard pattern, so BOTH return URLs below are pattern-admitted and the
 *  redirect-mismatch refusal can only come from the state binding. */
export const TARGET_REDIRECT_PATTERN = `${TARGET_ORIGIN}/install/*`
export const TARGET_CALLBACK_URL = `${TARGET_ORIGIN}/install/callback`
export const TARGET_ALTERNATE_URL = `${TARGET_ORIGIN}/install/alternate`

/* -------------------------------------------------------------------------- */
/* Scope profiles, as test data                                                */
/* -------------------------------------------------------------------------- */

/**
 * The methods behind the two profiles this spec uses.
 *
 * Written out rather than imported so the viewer's narrowing is expressed as an
 * operator's grant would express it -- a list of methods somebody was granted --
 * and so the exact-words refusal below names methods this file chose, not
 * methods the code under test chose for it.
 */
export const COMMENT_WRITE_METHODS = ['task/comment-add', 'task/note-add'] as const
export const TASK_READ_METHODS = ['task/get', 'task/graph', 'task/history', 'task/list', 'task/search'] as const

/**
 * A NARROWED grant, which is the only kind that makes the client-side scope
 * check meaningful (zwd4 finding #4): it admits `comment:write` exactly and
 * falls short of `task:read` by four methods. An unnarrowed authority --
 * `methodScopes: null` -- can only ever pass through to the coordinator.
 */
export const NARROWED_METHOD_SCOPES: readonly string[] = [...COMMENT_WRITE_METHODS, 'task/get']

/** The four `task:read` methods the narrowed grant does not carry, sorted. */
export const TASK_READ_EXCEEDING: readonly string[] = TASK_READ_METHODS.filter(
  (method) => !NARROWED_METHOD_SCOPES.includes(method),
)

/**
 * The coordinator's exact words for a scope-exceeding installation, restated
 * here from `internal/taskfabric/app_scope_profile.go` rather than imported, so
 * the assertion is about the sentence and not about the function.
 */
export const SCOPE_EXCEEDING_MESSAGE =
  `scope profile "task:read" exceeds the granting principal's own authority: ` +
  `the granting principal may not call ${TASK_READ_EXCEEDING.join(', ')}`

/* -------------------------------------------------------------------------- */
/* Wire helpers -- a second implementation, deliberately                       */
/* -------------------------------------------------------------------------- */

export interface SignedEvent {
  readonly kind: number
  readonly id: string
  readonly pubkey: string
  readonly created_at: number
  readonly tags: readonly (readonly string[])[]
  readonly content: string
  readonly sig: string
}

const sha256Hex = (text: string): string => bytesToHex(sha256(utf8ToBytes(text)))

/**
 * The NIP-01 id preimage.
 *
 * `JSON.stringify` is used on purpose and is only safe because every value this
 * fixture signs is ASCII with no raw control characters -- over that alphabet it
 * escapes exactly the reference implementation's set (`"`, `\`, and the three
 * whitespace escapes) and nothing else. A non-ASCII fixture value would need the
 * explicit encoder, so none is used.
 */
function eventIdOf(event: Omit<SignedEvent, 'id' | 'sig'>): string {
  return sha256Hex(
    JSON.stringify([0, event.pubkey, event.created_at, event.kind, event.tags, event.content]),
  )
}

const utf8Length = (value: string): number => utf8ToBytes(value).length

/** The frozen domain separators, restated from the protocol. */
const STATE_FRAMING = 'manifest.app-install-state.v1'
const CHALLENGE_DIGEST_FRAMING = 'manifest.app-install-challenge-digest.v1'

/** The redirect flow's narrowed lifetime ceiling (qdnq). */
export const REDIRECT_TTL_CEILING_SECONDS = 300

/**
 * `state = SHA-256(framing || challenge_digest || redirect_uri)`, length-prefixed
 * so no two component tuples concatenate into one preimage.
 *
 * `challengeJson` is the consent event's `content` VERBATIM -- the bytes that
 * were signed. Re-encoding it here would be a third opinion about canonical
 * JSON, and the point of the digest is that there is only one.
 */
export function deriveStateToken(challengeJson: string, canonicalRedirectUri: string): string {
  const digest = sha256Hex(`${CHALLENGE_DIGEST_FRAMING}\n${challengeJson}`)
  let preimage = `${STATE_FRAMING}\n`
  for (const [name, value] of [['challenge_digest', digest], ['redirect_uri', canonicalRedirectUri]] as const) {
    preimage += `${name}=${utf8Length(value)}:${value}\n`
  }
  return sha256Hex(preimage)
}

/** A wildcard pattern matches its prefix; every other pattern matches itself. */
function redirectAdmitted(patterns: readonly string[], canonicalUrl: string): boolean {
  return patterns.some((pattern) =>
    pattern.endsWith('/*') ? canonicalUrl.startsWith(pattern.slice(0, -1)) : canonicalUrl === pattern)
}

/* -------------------------------------------------------------------------- */
/* Observed rows                                                               */
/* -------------------------------------------------------------------------- */

export interface AppRow {
  coordinate: string
  id: string
  repository: string
  name: string
  homepageUrl: string
  redirectUriPatterns: string[]
  scopeProfiles: string[]
  contactPubkey: string
  action: string
  state: 'active' | 'revoked'
  revokedAt: number | null
  originsEventId: string
  previousEventId: string | null
  sourceEventId: string
}

export interface Installation {
  readonly grantId: string
  readonly consentEventId: string
  readonly principal: string
  readonly team: string
  readonly appCoordinate: string
  readonly scopeProfiles: readonly string[]
  readonly methodScopes: readonly string[]
  readonly redirectUri: string
}

export interface TargetVerdict {
  readonly accepted: boolean
  readonly refusal: string | null
  readonly grantId: string | null
  readonly returnTo: string
}

class Refusal extends Error {}

/**
 * A function declaration rather than a const arrow, so its `never` return
 * narrows the value the caller just checked. A refusal that did not narrow
 * would force a non-null assertion on every guarded read below, which is the
 * habit that hides the next real one.
 */
function refuse(message: string): never {
  throw new Refusal(message)
}

/* -------------------------------------------------------------------------- */
/* The service                                                                 */
/* -------------------------------------------------------------------------- */

export class InstallTargetService {
  /** The consent events the target would have resolved from a relay, by id. */
  readonly consentEvents = new Map<string, SignedEvent>()
  /**
   * Installations keyed by CONSENT EVENT ID.
   *
   * That key is the convergence semantics, not an optimization: the grant pins
   * the consent event id, so at-least-once delivery of one consent converges on
   * the one installation the installer approved. A second, different consent is
   * a different key and therefore a different installation.
   */
  readonly installations = new Map<string, Installation>()
  /** Every verdict this service reached, in order, for assertions. */
  readonly verdicts: TargetVerdict[] = []
  /** Every request the browser made to the target origin, with its type. */
  readonly targetRequests: { url: string; resourceType: string }[] = []
  /** Registrations observed from signed events, as the admin read side would. */
  readonly apps: AppRow[] = []
  /** Every event the mocked NIP-07 provider signed, in order. */
  readonly signed: SignedEvent[] = []
  /**
   * Holds returns without consuming them.
   *
   * This is not a convenience: it is the attacker's position. Somebody who
   * observes a hand-off before the legitimate target has consumed it holds a
   * state token and a consent event id, and the question the replay and
   * redirect-mismatch cases ask is exactly what those two are worth when
   * recombined. Held returns leave no verdict and no installation behind.
   */
  holdReturns = false

  /**
   * The methods a consented profile set admits.
   *
   * FIXTURE DATA, and the boundary is worth stating: the authoritative table is
   * the coordinator's, and the browser's port of it is certified against the Go
   * corpus in the unit tier. This exists only so the installation this fixture
   * materializes carries a method set rather than an empty one, which would say
   * "unscoped" -- wider than the app asked for -- in every other reader of a
   * grant. It refuses a profile it has no entry for instead of guessing, so a
   * spec that reached for a third profile fails here rather than quietly
   * installing an authority nobody wrote down.
   */
  private methodsFor(profiles: readonly string[]): string[] {
    const seen = new Set<string>()
    for (const profile of profiles) {
      const methods = profile === 'comment:write' ? COMMENT_WRITE_METHODS
        : profile === 'task:read' ? TASK_READ_METHODS
          : refuse(`this fixture has no method table for scope profile ${profile}`)
      for (const method of methods) seen.add(method)
    }
    return [...seen].sort()
  }

  /**
   * The NIP-07 provider's real signature.
   *
   * One identity signs everything here, because one identity is what the journey
   * has: the repository owner is the installing principal. The `pubkey` the
   * provider was handed is ignored rather than trusted -- a signer that signed
   * for whatever key it was asked to would be able to produce a consent the
   * installer never gave, which is the one thing this signature exists to make
   * impossible.
   */
  sign(unsigned: { kind: number; created_at: number; tags: string[][]; content: string; pubkey?: string }): SignedEvent {
    const base = {
      kind: unsigned.kind, pubkey: INSTALLER_PUBKEY, created_at: unsigned.created_at,
      tags: unsigned.tags, content: unsigned.content,
    }
    const id = eventIdOf(base)
    const event: SignedEvent = { ...base, id, sig: bytesToHex(schnorr.sign(id, INSTALLER_SECRET)) }
    this.signed.push(event)
    // A kind-27235 consent is what the target service resolves later. It is not
    // manifest state and is never projected; this map is the relay, not a store.
    if (event.kind === 27235) this.consentEvents.set(event.id, event)
    if (event.kind === 30910 && event.tags.some((tag) => tag[0] === 't' && tag[1] === 'manifest:app-registration')) {
      this.observeAppRegistration(event)
    }
    return event
  }

  private observeAppRegistration(event: SignedEvent): void {
    const data = (JSON.parse(event.content) as { data: Record<string, unknown> }).data
    const row: AppRow = {
      coordinate: String(data['app_coordinate']), id: String(data['id']),
      repository: String(data['repository']), name: String(data['name']),
      homepageUrl: String(data['homepage_url']),
      redirectUriPatterns: (data['redirect_uri_patterns'] as string[]) ?? [],
      scopeProfiles: (data['scope_profiles'] as string[]) ?? [],
      contactPubkey: String(data['contact_pubkey']), action: String(data['action']),
      state: data['action'] === 'revoke' ? 'revoked' : 'active',
      revokedAt: (data['revoked_at'] as number | undefined) ?? null,
      originsEventId: String(data['origins_event_id']),
      previousEventId: (data['previous_event_id'] as string | undefined) ?? null,
      sourceEventId: event.id,
    }
    const index = this.apps.findIndex((candidate) => candidate.coordinate === row.coordinate)
    if (index === -1) this.apps.push(row)
    else this.apps[index] = row
  }

  /**
   * The target service's backend: everything it does with a returning browser.
   *
   * The ORDER is qdnq's and is the security property. The return URL is admitted
   * against the registration's own signed patterns BEFORE the state token is
   * derived, so a token bound to a target no app declared is never constructed
   * here either -- refuse before mint holds on both ends of the hand-off.
   */
  complete(href: string): TargetVerdict {
    if (this.holdReturns) {
      return { accepted: false, refusal: 'held: this return was observed and not consumed', grantId: null, returnTo: COORDINATOR_RETURN_URL }
    }
    let verdict: TargetVerdict
    try {
      verdict = { ...this.evaluate(href), returnTo: COORDINATOR_RETURN_URL }
    } catch (error) {
      if (!(error instanceof Refusal)) throw error
      verdict = { accepted: false, refusal: error.message, grantId: null, returnTo: COORDINATOR_RETURN_URL }
    }
    this.verdicts.push(verdict)
    return verdict
  }

  private evaluate(href: string): Omit<TargetVerdict, 'returnTo'> {
    const url = new URL(href)
    const presentedState = (url.searchParams.get('state') ?? '').trim()
    const consentEventId = url.searchParams.get('challenge') ?? ''
    // The bare return URL. The query is correlation data and is deliberately
    // outside the token's preimage, so two spellings of one URL cannot derive
    // two tokens.
    const returnUri = `${url.origin}${url.pathname}`

    if (!/^[0-9a-f]{64}$/.test(presentedState)) refuse('state token must be a lowercase SHA-256 digest')

    const event = this.consentEvents.get(consentEventId)
    if (event === undefined) refuse('the consent challenge event is not resolvable')
    if (eventIdOf(event) !== event.id || !schnorr.verify(event.sig, event.id, event.pubkey)) {
      refuse('app install challenge has an invalid NIP-01 identity or signature')
    }

    const challenge = JSON.parse(event.content) as {
      app_coordinate: string; app_event_id: string; installer_pubkey: string; target_pubkey: string
      team: string; scope_profiles: string[]; issued_at: number; expires_at: number
    }
    if (challenge.installer_pubkey !== event.pubkey) {
      refuse('app install challenge must be signed by the installing principal')
    }

    const app = this.apps.find((row) => row.coordinate === challenge.app_coordinate)
    if (app === undefined) refuse('the app registration is not observable')
    if (app.state === 'revoked') refuse('the app registration is revoked and admits no installation')
    if (app.sourceEventId !== challenge.app_event_id) {
      refuse('the consent challenge pins an app revision this service does not observe')
    }

    // Refuse before mint.
    if (!redirectAdmitted(app.redirectUriPatterns, returnUri)) {
      refuse(`redirect_uri "${returnUri}" is not admitted by the app registration's redirect patterns`)
    }

    const ttl = challenge.expires_at - challenge.issued_at
    if (ttl > REDIRECT_TTL_CEILING_SECONDS) {
      refuse(`a redirect-flow consent challenge ttl must not exceed ${REDIRECT_TTL_CEILING_SECONDS} seconds, got ${ttl}`)
    }
    if (Math.floor(Date.now() / 1000) > challenge.expires_at) refuse('the consent challenge has expired')

    if (deriveStateToken(event.content, returnUri) !== presentedState) {
      refuse('state token does not match this consent challenge and redirect_uri')
    }

    // Convergence: the same consent delivered twice is the same installation.
    const existing = this.installations.get(event.id)
    if (existing !== undefined) return { accepted: true, refusal: null, grantId: existing.grantId }

    const installation: Installation = {
      grantId: sha256Hex(`manifest.fixture-install-grant\n${event.id}`),
      consentEventId: event.id, principal: challenge.target_pubkey, team: challenge.team,
      appCoordinate: challenge.app_coordinate, scopeProfiles: [...challenge.scope_profiles],
      methodScopes: this.methodsFor(challenge.scope_profiles), redirectUri: returnUri,
    }
    this.installations.set(event.id, installation)
    return { accepted: true, refusal: null, grantId: installation.grantId }
  }

  /** Installations as the admin read side would present them: ordinary grants. */
  grantRows(): unknown[] {
    return [...this.installations.values()].map((installation) => ({
      coordinate: `30910:${INSTALLER_PUBKEY}:grant:${encodeURIComponent(installation.team)}:${installation.grantId.slice(0, 8)}`,
      team: installation.team, principal: installation.principal, grantId: installation.grantId,
      state: 'active', roles: ['integration-bot'], repositoryScopes: [REPOSITORY],
      methodScopes: [...installation.methodScopes], expiresAt: null, policy: POLICY,
      policyEventId: 'd'.repeat(64), frontier: [installation.grantId], sourceEventId: installation.consentEventId,
    }))
  }

  /**
   * Serves the target origin and wires the two bindings the flow needs.
   *
   * The route is scoped to the target origin ONLY. Everything else -- including
   * the coordinator's own origin -- is left to Playwright, because a fixture
   * that intercepted the application's own requests would be testing itself.
   */
  async serve(context: BrowserContext): Promise<void> {
    await context.exposeFunction('__manifestTargetComplete', (href: string) => this.complete(href))
    await context.exposeFunction('__manifestSign', (raw: string) =>
      JSON.stringify(this.sign(JSON.parse(raw) as Parameters<InstallTargetService['sign']>[0])))
    await context.exposeFunction('__manifestObserved', () =>
      JSON.stringify({ apps: this.apps, grants: this.grantRows() }))

    await context.route(`${TARGET_ORIGIN}/**`, async (route) => {
      const request = route.request()
      this.targetRequests.push({ url: request.url(), resourceType: request.resourceType() })
      await route.fulfill({ status: 200, contentType: 'text/html; charset=utf-8', body: TARGET_PAGE })
    })
  }
}

/**
 * The target service's front end.
 *
 * It shows what it was handed, asks its own backend for a verdict, and offers
 * the way back. It does not navigate on its own, so a refusal can be read at the
 * origin that refused it rather than inferred from where the browser ended up.
 */
const TARGET_PAGE = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>${APP_NAME} installation</title></head>
<body>
<h1 data-testid="target-heading">${APP_NAME} installation</h1>
<p>state <code data-testid="target-state"></code></p>
<p>consent <code data-testid="target-consent"></code></p>
<p data-testid="target-outcome" data-accepted="pending">verifying the consent challenge…</p>
<button type="button" data-testid="target-return" hidden>Return to the coordinator</button>
<script>
const parameters = new URLSearchParams(location.search)
document.querySelector('[data-testid=target-state]').textContent = parameters.get('state') || ''
document.querySelector('[data-testid=target-consent]').textContent = parameters.get('challenge') || ''
window.__manifestTargetComplete(location.href).then(function (verdict) {
  const outcome = document.querySelector('[data-testid=target-outcome]')
  outcome.textContent = verdict.accepted ? 'installation accepted: ' + verdict.grantId : verdict.refusal
  outcome.setAttribute('data-accepted', String(verdict.accepted))
  const back = document.querySelector('[data-testid=target-return]')
  back.hidden = false
  back.addEventListener('click', function () { location.assign(verdict.returnTo) })
})
</script>
</body></html>`

/* -------------------------------------------------------------------------- */
/* The coordinator page                                                        */
/* -------------------------------------------------------------------------- */

export interface CoordinatorOptions {
  /**
   * The viewer's own method narrowing. `null` is an unscoped grant -- which
   * everywhere in this registry means "not narrowed by method", emphatically not
   * "no methods" -- and is what the fail-if-fixed guard uses.
   */
  readonly methodScopes: readonly string[] | null
}

/**
 * Installs the coordinator-side mocks: a Worker that answers from the fixture's
 * observed rows, a relay socket, and a NIP-07 provider whose signatures are real.
 *
 * The admin snapshot is rebuilt on every query rather than frozen at install
 * time, so an app registered through the panel and an installation accepted at
 * the other origin both show up the way they would show up in production: as
 * rows the read side started observing.
 */
export async function installCoordinator(page: Page, options: CoordinatorOptions): Promise<void> {
  await page.addInitScript((context) => {
    localStorage.setItem('manifest.web.settings.v2', JSON.stringify(context.settings))

    const evidence = {
      coverage: 'complete', offline: false, reasons: [], relays: context.settings.relays,
      relaysAnswering: context.settings.relays, filterDigests: ['f'.repeat(64)],
      lastSuccessAt: 1, highWaterCreatedAt: 1,
    }
    const snapshot = (observed: { apps: unknown[]; grants: unknown[] }) => ({
      generationId: 'd'.repeat(64), repository: context.repository,
      organizations: { rows: [context.organization], count: 1 },
      teams: { rows: [context.team], count: 1 },
      grants: { rows: [context.ownerGrant, ...observed.grants], count: 1 + observed.grants.length },
      workflows: { rows: [], count: 0 },
      templates: { rows: [], count: 0 },
      apps: { rows: observed.apps, count: observed.apps.length },
      customerOps: { routingRules: null, slaPolicy: null, conversationOrigins: context.conversationOrigins },
      identity: { authority: null, bindings: { rows: [], count: 0 } },
      viewer: context.viewer,
      evidence,
    })
    const emptyRoadmap = { rows: [], rollups: [], unscheduled_task_ids: [], complete: true, incomplete_reasons: [] }
    const emptyTriage = { rows: [], count: 0, complete: true, incompleteReasons: [], canTriage: false }

    class WorkerMock {
      listeners: Array<(event: MessageEvent) => void> = []
      addEventListener(_type: string, listener: (event: MessageEvent) => void) { this.listeners.push(listener) }
      postMessage(request: { type: string; requestId: string; query?: string }) {
        const emit = (response: unknown) =>
          queueMicrotask(() => this.listeners.forEach((listener) => listener({ data: response } as MessageEvent)))
        const result = (payload: unknown) => emit({
          type: 'query-result', requestId: request.requestId, query: request.query,
          payload, coverage: 'complete', evidence,
        })
        if (request.type !== 'query') {
          emit({
            type: 'ready', requestId: request.requestId, semanticVersion: 'install-e2e',
            repository: context.repository, relays: context.settings.relays, rebuilt: false,
          })
          return
        }
        if (request.query === 'admin-snapshot') {
          void (window as unknown as { __manifestObserved(): Promise<string> })
            .__manifestObserved()
            .then((raw) => result(snapshot(JSON.parse(raw) as { apps: unknown[]; grants: unknown[] })))
          return
        }
        result(request.query === 'roadmap' ? emptyRoadmap : request.query === 'triage' ? emptyTriage : [])
      }
      terminate() {}
    }
    ;(window as unknown as { Worker: unknown }).Worker = WorkerMock

    /**
     * The coordinator's half of the exchange.
     *
     * `submitMutation` does not finish when a relay says OK. The OK means one
     * relay stored the envelope; the *outcome* is a second NIP-59 wrap the
     * coordinator sends back, correlated to this command, and the client waits
     * 30s for it. Until this fixture produced one, every install-target
     * mutation stopped at the OK and the whole response leg -- correlation,
     * unwrapping, the acknowledged disposition -- was unexercised (nostrig-2jra).
     *
     * The response is built the way a coordinator builds it: a kind-25910 rumor
     * carrying a JSON-RPC result and naming the command in an `e` tag, sealed
     * into a kind-13 and wrapped in a kind-1059 addressed to the caller. The
     * NIP-44 layers are the identity functions the signer mock provides, so the
     * envelope's *structure* is real and only its cryptography is stubbed.
     */
    ;(window as any).__relayReceived = []
    const hex = (bytes: ArrayBuffer) => [...new Uint8Array(bytes)].map((byte) => byte.toString(16).padStart(2, '0')).join('')
    const quote = (value: string) => {
      let out = '"'
      for (const char of value) {
        out += char === '"' ? '\\"' : char === '\\' ? '\\\\' : char === '\n' ? '\\n' : char === '\r' ? '\\r' : char === '\t' ? '\\t' : char
      }
      return `${out}"`
    }
    const eventId = async (event: any) => hex(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(
      `[0,"${event.pubkey}",${event.created_at},${event.kind},[${event.tags.map((tag: string[]) => `[${tag.map(quote).join(',')}]`).join(',')}],${quote(event.content)}]`,
    )))
    const queuedCommand = (wrapEventId: string) => new Promise<any>((resolve, reject) => {
      const request = indexedDB.open('manifest-web')
      request.onerror = () => reject(request.error)
      request.onsuccess = () => {
        const db = request.result
        const rows = db.transaction('mutation_queue', 'readonly').objectStore('mutation_queue').getAll()
        rows.onerror = () => { db.close(); reject(rows.error) }
        rows.onsuccess = () => { db.close(); resolve(rows.result.find((entry: any) => entry.wrapEventId === wrapEventId) ?? null) }
      }
    })
    const responseWrap = async (caller: string, coordinator: string, tags: string[][], body: unknown) => {
      const rumor: any = { kind: 25910, pubkey: coordinator, created_at: Math.floor(Date.now() / 1000), tags, content: JSON.stringify(body) }
      const sealed = { ...rumor, id: await eventId(rumor) }
      const seal = { kind: 13, id: 'c'.repeat(64), pubkey: coordinator, created_at: rumor.created_at, tags: [], content: JSON.stringify(sealed), sig: '3'.repeat(128) }
      const wrap: any = { kind: 1059, pubkey: 'b'.repeat(64), created_at: rumor.created_at, tags: [['p', caller]], content: JSON.stringify(seal) }
      return { ...wrap, id: await eventId(wrap), sig: '4'.repeat(128) }
    }

    class SocketMock {
      static OPEN = 1
      readyState = 1
      listeners = new Map<string, Array<(event: unknown) => void>>()
      responseSubscriptions: string[] = []
      constructor() { queueMicrotask(() => this.emit('open', new Event('open'))) }
      addEventListener(type: string, listener: (event: unknown) => void) {
        this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener])
      }
      send(raw: string) {
        const message = JSON.parse(raw) as any[]
        if (message[0] === 'REQ') {
          if (message.slice(2).some((filter: any) => Array.isArray(filter?.kinds) && filter.kinds.includes(21059))) {
            this.responseSubscriptions.push(message[1])
          }
          return
        }
        if (message[0] !== 'EVENT') return
        ;(window as any).__relayReceived.push(message[1])
        // Answered on a later turn, never inside `send`. The publisher registers
        // the waiter for an event id only AFTER `publishToAll` returns, so a
        // socket that replied synchronously would answer before anyone was
        // listening and the publish would sit out its whole timeout.
        queueMicrotask(() => {
          this.emit('message', new MessageEvent('message', {
            data: JSON.stringify(['OK', message[1].id, true, 'saved']),
          }))
        })
        ;(window as any).__coordinatorAnswer = (async () => {
          const entry = await queuedCommand(message[1].id)
          if (entry === null) throw new Error('the fixture found no queued command for the published wrap')
          const wraps = [
            await responseWrap(entry.signerPubkey, entry.recipient, [['p', entry.signerPubkey], ['e', 'f'.repeat(64)]], {
              jsonrpc: '2.0', id: '1', error: { code: 403, message: 'refused: a command this caller never sent' },
            }),
            await responseWrap(entry.signerPubkey, entry.recipient, [['p', entry.signerPubkey], ['e', entry.requestEventId]], {
              jsonrpc: '2.0', id: entry.correlationId, result: { accepted: true, request_event_id: entry.requestEventId },
            }),
          ]
          return () => {
            for (const subscription of this.responseSubscriptions) {
              for (const wrap of wraps) {
                this.emit('message', new MessageEvent('message', { data: JSON.stringify(['EVENT', subscription, wrap]) }))
              }
            }
          }
        })()
      }
      close() {}
      emit(type: string, event: unknown) { for (const listener of this.listeners.get(type) ?? []) listener(event) }
    }
    ;(window as unknown as { WebSocket: unknown }).WebSocket = SocketMock
    ;(window as any).__deliverCoordinatorResponse = async () => {
      const answer = (window as any).__coordinatorAnswer
      if (answer === undefined) throw new Error('no command was published for the coordinator to answer')
      ;(await answer)()
    }

    const bridge = window as unknown as { __manifestSign(raw: string): Promise<string> }
    ;(window as unknown as { nostr: unknown }).nostr = {
      async getPublicKey() { return context.installerPubkey },
      async signEvent(event: unknown) { return JSON.parse(await bridge.__manifestSign(JSON.stringify(event))) },
      nip44: {
        async encrypt(_peer: string, value: string) { return value },
        async decrypt(_peer: string, value: string) { return value },
      },
    }
  }, {
    settings: {
      repository: REPOSITORY, relays: ['wss://relay.invalid'], coordinator: INSTALLER_PUBKEY,
      signerMode: 'nip07', staleAfterSeconds: 300, theme: 'system', reducedMotion: false, nip46BunkerUrl: null,
    },
    repository: REPOSITORY,
    installerPubkey: INSTALLER_PUBKEY,
    organization: {
      coordinate: ORGANIZATION, id: 'org', displayName: 'Engineering',
      visibility: 'private', sourceEventId: 'd'.repeat(64),
    },
    team: {
      coordinate: TEAM, organization: ORGANIZATION, parent: null, id: 'team',
      displayName: 'Web', visibility: 'public', sourceEventId: 'd'.repeat(64),
    },
    ownerGrant: {
      coordinate: `30910:${INSTALLER_PUBKEY}:grant:${encodeURIComponent(TEAM)}:owner`, team: TEAM,
      principal: INSTALLER_PUBKEY, grantId: 'e'.repeat(64), state: 'active', roles: ['admin'],
      repositoryScopes: [REPOSITORY], methodScopes: options.methodScopes ?? [], expiresAt: null,
      policy: POLICY, policyEventId: 'd'.repeat(64), frontier: ['e'.repeat(64)], sourceEventId: 'd'.repeat(64),
    },
    // The signed allowlist is how an origin reaches this application at all.
    conversationOrigins: {
      sourceEventId: 'c'.repeat(64),
      data: {
        schema: 'manifest.conversation-origins.v1', repository: REPOSITORY, policy: POLICY,
        policy_event_id: 'd'.repeat(64), origins: [TARGET_ORIGIN],
      },
    },
    viewer: {
      level: 'owner', canGrant: true, canRevoke: true, canPublishWorkflow: true, canPublishTemplate: true,
      canConfigureCustomerOps: true, canManageApps: true, canViewIdentity: false, grantId: null,
      methodScopes: options.methodScopes === null ? null : [...options.methodScopes],
      policy: POLICY, policyEventId: 'd'.repeat(64), coordinator: INSTALLER_PUBKEY,
      evidenceEventIds: ['d'.repeat(64)], complete: true, reason: null,
    },
  })
}
