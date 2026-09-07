import type { Signer, UnsignedEvent } from '../auth/signer'
import type { AdminSnapshot, AppRegistrationAdminRow } from '../entities/admin-types'
import {
  APP_SCOPE_PROFILE_NAMES, MAX_APP_INSTALL_REDIRECT_TTL_SECONDS,
  appScopeProfileMethods, appScopeProfileSetMethods, mintAppInstallState, scopeExceedingMessage,
  unsignedAppInstallChallenge, type AppInstallChallengeV1, type AppInstallState,
} from '../protocol/app-install'
import { isLowerHex, teamAnchorRepository } from '../protocol/coordinates'
import type { NostrEvent } from '../wire/nostr-event'

/**
 * The browser half of a delegated app installation.
 *
 * The shape is the admin planner's, for the same reason: planning is a pure
 * function of an observed snapshot and an operator's request, so what will be
 * signed is decided before any signer is touched and can be shown to a human
 * first. Nothing here reads a clock or draws randomness -- the consent nonce
 * and the issuing instant arrive as context, because a plan that generated its
 * own would be a different plan every time it was inspected.
 *
 * The ordering is the security property and it is inherited, not re-invented:
 * `mintAppInstallState` admits the return URL against the registration's own
 * signed patterns BEFORE a state token exists, so a token bound to a target no
 * app declared is never constructed and therefore never logged, leaked, or
 * handed to the wrong service.
 *
 * What the browser gains here is nothing it did not have. The state token is a
 * correlation binding; the authority is the caller-signed grant, exactly as for
 * every other mutation.
 */

export interface AppInstallRequest {
  readonly app: AppRegistrationAdminRow
  /** The team the installation is scoped to; a challenge for another team is a widening nobody saw. */
  readonly team: string
  /** The key the app will act as. It is never the installer's own. */
  readonly targetPubkey: string
  readonly scopeProfiles: readonly string[]
  /** A concrete return URL, typed by an operator and admitted against signed patterns. */
  readonly redirectUri: string
}

export interface AppInstallContext {
  readonly online: boolean
  readonly signerPubkey: string | null
  readonly createdAt: number
  /** 32 bytes of lowercase hex. The nonce is what makes one challenge one use. */
  readonly nonce: string
  /** How long consent stays live. Bounded by the redirect flow's narrowed ceiling. */
  readonly ttlSeconds: number
}

export type AppInstallPlan =
  | { readonly kind: 'refused'; readonly reason: string }
  | {
      readonly kind: 'consent'
      readonly app: AppRegistrationAdminRow
      readonly challenge: AppInstallChallengeV1
      readonly unsignedEvent: UnsignedEvent
      readonly state: AppInstallState
      /** Exactly the methods this installation would admit, for the consent screen. */
      readonly admittedMethods: readonly string[]
    }

const refuse = (reason: string): AppInstallPlan => ({ kind: 'refused', reason })

/**
 * The closed v1 scope-profile vocabulary, re-exported for the Preact layer.
 *
 * Views may not import `domain/protocol` directly -- that boundary is enforced
 * in `no-server-dependency.test.ts` and exists so the semantic core stays
 * behind a facade. This is the facade for one frozen list.
 */
export const INSTALLABLE_SCOPE_PROFILES: readonly string[] = APP_SCOPE_PROFILE_NAMES

/**
 * How long a browser-issued consent stays live.
 *
 * It is the narrowed redirect ceiling exactly, not a value of this client's
 * own: the ceiling is the protocol's statement about how long a challenge may
 * be parked in a URL, and picking a different number here would be a second
 * opinion about the same risk.
 */
export const CONSENT_TTL_SECONDS = MAX_APP_INSTALL_REDIRECT_TTL_SECONDS

/**
 * Whether the installing principal could itself call everything a profile
 * admits.
 *
 * This can only ever REFUSE. The coordinator's role gate is not reproduced in
 * the browser -- copying the registry's role table here would be a second
 * source of truth nothing forces to stay honest -- so an unnarrowed authority
 * is passed through to the coordinator rather than admitted by this client. The
 * refusal it does make is in the coordinator's exact words, certified against
 * the Go corpus, so an operator who sees it here can find it in a log.
 */
export function scopeProfileRefusal(
  profiles: readonly string[],
  methodScopes: readonly string[] | null,
): string | null {
  for (const profile of [...profiles].sort()) {
    const methods = appScopeProfileMethods(profile)
    if (methods === null) {
      return `scope profile "${profile}" is not one of ${APP_SCOPE_PROFILE_NAMES.join(', ')}`
    }
    if (methodScopes === null) continue
    const exceeding = methods.filter((method) => !methodScopes.includes(method))
    if (exceeding.length !== 0) return scopeExceedingMessage(profile, exceeding)
  }
  return null
}

export function planAppInstall(
  snapshot: AdminSnapshot,
  request: AppInstallRequest,
  context: AppInstallContext,
): AppInstallPlan {
  // An installation is a signed grant reaching a coordinator. Queuing one would
  // tell an operator an integration holds authority that nothing has admitted.
  if (!context.online) return refuse('an installation must be signed against a live coordinator')
  if (!snapshot.viewer.complete || snapshot.evidence.coverage !== 'complete') {
    return refuse('complete signed policy and entity evidence is required before signing')
  }
  if (context.signerPubkey === null) return refuse('connect a signer before acting')
  if (!snapshot.viewer.canManageApps) return refuse('this identity is not authorized to install applications')

  const app = snapshot.apps.rows.find(
    (row) => row.coordinate === request.app.coordinate && row.sourceEventId === request.app.sourceEventId,
  )
  if (app === undefined) return refuse('the app registration revision is not in this snapshot')
  // A revoked app admits nothing: its installations are inert, so consenting to
  // one is consenting to an app that is spent.
  if (app.state === 'revoked') return refuse('the app registration is revoked and admits no installation')

  try {
    if (teamAnchorRepository(request.team) !== snapshot.repository) {
      return refuse('the team is not anchored in this repository')
    }
  } catch (error) {
    return refuse((error as Error).message)
  }
  if (!snapshot.teams.rows.some((row) => row.coordinate === request.team)) {
    return refuse('the team is not in this repository snapshot')
  }
  if (!isLowerHex(request.targetPubkey, 32)) return refuse('the app principal must be a lowercase public key')
  if (request.targetPubkey === context.signerPubkey) {
    return refuse('target_pubkey must differ from installer_pubkey')
  }
  if (!isLowerHex(context.nonce, 32)) return refuse('a consent challenge needs 32 bytes of lowercase hex nonce')
  if (!Number.isSafeInteger(context.ttlSeconds) || context.ttlSeconds <= 0 ||
      context.ttlSeconds > MAX_APP_INSTALL_REDIRECT_TTL_SECONDS) {
    return refuse(`a redirect-flow consent challenge ttl must not exceed ${MAX_APP_INSTALL_REDIRECT_TTL_SECONDS} seconds, got ${context.ttlSeconds}`)
  }

  const profiles = [...new Set(request.scopeProfiles)].sort()
  if (profiles.length === 0) {
    return refuse(`scope_profiles must name at least one of ${APP_SCOPE_PROFILE_NAMES.join(', ')}`)
  }
  // The registration is the app's outer ceiling: it may never be asked for a
  // profile it did not register, whatever a consent screen was told.
  for (const profile of profiles) {
    if (!app.scopeProfiles.includes(profile)) {
      return refuse(`scope profile "${profile}" is not one the app registration declares`)
    }
  }
  const exceeding = scopeProfileRefusal(profiles, snapshot.viewer.methodScopes)
  if (exceeding !== null) return refuse(exceeding)

  const challenge: AppInstallChallengeV1 = {
    schema: 'manifest.app-install-challenge.v1',
    repository: snapshot.repository,
    team: request.team,
    app_coordinate: app.coordinate,
    // The revision pin: a later update to the app cannot widen what was already
    // consented to.
    app_event_id: app.sourceEventId,
    scope_profiles: profiles,
    installer_pubkey: context.signerPubkey,
    target_pubkey: request.targetPubkey,
    nonce: context.nonce,
    issued_at: context.createdAt,
    expires_at: context.createdAt + context.ttlSeconds,
  }
  try {
    const state = mintAppInstallState(app.redirectUriPatterns, challenge, request.redirectUri.trim())
    return {
      kind: 'consent', app, challenge,
      unsignedEvent: unsignedAppInstallChallenge(challenge, context.createdAt),
      state, admittedMethods: appScopeProfileSetMethods(profiles),
    }
  } catch (error) {
    return refuse((error as Error).message)
  }
}

export async function signAppInstallChallenge(
  plan: Extract<AppInstallPlan, { kind: 'consent' }>,
  signer: Signer,
): Promise<NostrEvent> {
  return signer.sign(plan.unsignedEvent)
}

/**
 * The URL the installer's browser is handed to.
 *
 * The query is added HERE and never enters the token's preimage: the state
 * token is bound to the bare canonical return URL, precisely so that
 * per-installation correlation data can travel in the query without two
 * spellings of one URL deriving two different tokens.
 *
 * `challenge` carries the signed consent's event ID, which is what the target
 * service resolves to see what the installer approved -- the state token
 * confers nothing and proves nothing on its own.
 */
export function appInstallReturnUrl(
  plan: Extract<AppInstallPlan, { kind: 'consent' }>,
  signed: NostrEvent,
): string {
  const query = new URLSearchParams({ state: plan.state.state_token, challenge: signed.id })
  return `${plan.state.redirect_uri}?${query.toString()}`
}
