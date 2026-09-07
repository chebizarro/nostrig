import {
  APP_SCOPE_PROFILE_NAMES, MAX_APP_REDIRECT_URI_PATTERNS, SCHEMA_APP_REGISTRATION_V1,
  appScopeProfileMethods, canonicalAppRedirectUriPattern, parseAppRegistrationCoordinate,
} from '../protocol/app-install'
import { assertRepositoryCoordinate, isLowerHex, isTeamPolicyIdentifier, utf8Length } from '../protocol/coordinates'
import { encodeGoJson } from '../wire/canonical-json'
import type { JsonObject } from '../wire/types'

/**
 * One third-party application's signed registration.
 *
 * It carries NO client secret and there is no field one could be smuggled into:
 * signed state is public to everyone who can read the repository, so a secret
 * here would be a secret published to every relay that carries it. Nothing here
 * grants an app anything either -- authority arrives only when a principal signs
 * an installation grant referencing one of these scope profiles.
 *
 * The read path and the write path are deliberately NOT the same strictness,
 * and the asymmetry is the design:
 *
 *   - READING is faithful. A registration this browser cannot fully re-derive
 *     is still a registration the repository owner really signed, and dropping
 *     it would hide an installed app from the operator who has to revoke it.
 *     Everything that decides admission -- the redirect patterns, the scope
 *     profiles, the tombstone -- is validated exactly; only the homepage's
 *     canonical spelling is accepted as-signed (see `homepageForDisplay`).
 *   - WRITING is fail-closed and NARROWER than the coordinator. This client
 *     publishes only homepage URLs whose canonical form it can reproduce with
 *     certainty, so it can never emit a registration the coordinator would
 *     refuse. It refuses a few the CLI would accept, which is the safe
 *     direction for a surface whose refusals a human can read and work around.
 */

export const MAX_APP_REGISTRATION_NAME_BYTES = 128
export const MAX_APP_HOMEPAGE_URL_BYTES = 512

export type AppRegistrationAction = 'register' | 'update' | 'revoke'

export interface AppRegistrationV1 {
  readonly schema: string
  readonly id: string
  readonly app_coordinate: string
  readonly repository: string
  readonly policy: string
  readonly policy_event_id: string
  readonly previous_event_id?: string
  readonly action: AppRegistrationAction
  readonly name: string
  readonly homepage_url: string
  readonly redirect_uri_patterns: readonly string[]
  readonly contact_pubkey: string
  readonly scope_profiles: readonly string[]
  readonly origins_event_id: string
  readonly revoked_at?: number
}

const KNOWN_FIELDS = [
  'schema', 'id', 'app_coordinate', 'repository', 'policy', 'policy_event_id',
  'previous_event_id', 'action', 'name', 'homepage_url', 'redirect_uri_patterns',
  'contact_pubkey', 'scope_profiles', 'origins_event_id', 'revoked_at',
]

const HTTPS_SCHEME = 'https'

function fail(message: string): never {
  throw new Error(message)
}

function text(value: unknown, field: string): string {
  if (typeof value !== 'string') fail(`${field} must be a string`)
  return value
}

function isAction(value: unknown): value is AppRegistrationAction {
  return value === 'register' || value === 'update' || value === 'revoke'
}

/**
 * The homepage a consent screen shows, as signed.
 *
 * Syntax only, and no URL is ever fetched -- the origin allowlist is what
 * decides trust. This is the LENIENT rule the read path uses: absolute HTTPS,
 * bounded, no credentials, no fragment. The strict canonical rule the publisher
 * applies lives in `canonicalPublishableHomepageUrl`.
 */
export function homepageForDisplay(raw: string): string {
  if (raw === '' || raw !== raw.trim() || utf8Length(raw) > MAX_APP_HOMEPAGE_URL_BYTES ||
      /[\u0000\r\n\t \\]/.test(raw)) {
    fail('homepage_url must be a canonical absolute HTTPS URL')
  }
  let parsed: URL
  try {
    parsed = new URL(raw)
  } catch {
    fail('homepage_url must be a canonical absolute HTTPS URL')
  }
  if (parsed.protocol !== `${HTTPS_SCHEME}:` || parsed.username !== '' || parsed.password !== '' ||
      parsed.hash !== '' || parsed.hostname === '' || parsed.hostname.endsWith('.')) {
    fail('homepage_url must be a canonical absolute HTTPS URL')
  }
  return raw
}

/**
 * The homepage this client is willing to PUBLISH.
 *
 * A query string is refused here and only here: the coordinator's canonical
 * form re-encodes a query, and a browser that guessed at that encoding would
 * publish bytes it believed were canonical and the coordinator did not. Nothing
 * is lost -- a consent screen's homepage is a page, not a request.
 */
export function canonicalPublishableHomepageUrl(raw: string): string {
  const shown = homepageForDisplay(raw)
  if (shown.includes('?')) {
    fail('publish a homepage_url without a query string; this client publishes only URLs whose canonical form it can reproduce exactly')
  }
  const parsed = new URL(shown)
  const port = parsed.port === '' || parsed.port === '443' ? '' : `:${parsed.port}`
  const path = parsed.pathname === '/' ? '' : parsed.pathname.replace(/\/+$/, '')
  const canonical = `${HTTPS_SCHEME}://${parsed.hostname.toLowerCase()}${port}${path}`
  if (canonical !== shown) fail('homepage_url is not in canonical form')
  return canonical
}

/** The HTTPS origin one signed URL belongs to, in the allowlist's own spelling. */
export function httpsOriginOf(raw: string): string {
  const parsed = new URL(raw)
  const port = parsed.port === '' || parsed.port === '443' ? '' : `:${parsed.port}`
  return `${HTTPS_SCHEME}://${parsed.hostname.toLowerCase()}${port}`
}

/**
 * Every distinct origin a registration commits to -- the homepage's and each
 * redirect pattern's -- sorted, so one allowlist check covers the whole record
 * and nothing is checked twice or missed.
 */
export function appRegistrationOrigins(payload: {
  readonly homepage_url: string
  readonly redirect_uri_patterns: readonly string[]
}): string[] {
  const seen = new Set<string>([httpsOriginOf(payload.homepage_url)])
  for (const pattern of payload.redirect_uri_patterns) {
    seen.add(httpsOriginOf(pattern.endsWith('*') ? pattern.slice(0, -1) : pattern))
  }
  return [...seen].sort()
}

/**
 * The first origin a registration commits to that the signed allowlist does not
 * carry, or null when every one of them is admitted.
 *
 * A refusal has to name the origin: "an origin is not allowlisted" that does not
 * say which one is an error nobody can act on.
 */
export function firstUnallowlistedOrigin(
  allowlist: readonly string[],
  payload: { readonly homepage_url: string; readonly redirect_uri_patterns: readonly string[] },
): string | null {
  for (const origin of appRegistrationOrigins(payload)) {
    if (!allowlist.includes(origin)) return origin
  }
  return null
}

function canonicalRedirectPatterns(input: readonly string[]): string[] {
  if (input.length === 0) fail('redirect_uri_patterns must contain at least one HTTPS pattern')
  if (input.length > MAX_APP_REDIRECT_URI_PATTERNS) {
    fail(`redirect_uri_patterns must contain at most ${MAX_APP_REDIRECT_URI_PATTERNS} entries`)
  }
  const out = input.map((pattern) => canonicalAppRedirectUriPattern(pattern)).sort()
  for (let index = 1; index < out.length; index += 1) {
    if (out[index] === out[index - 1]) fail('redirect_uri_patterns contains a duplicate')
  }
  return out
}

function canonicalScopeProfiles(input: readonly string[]): string[] {
  if (input.length === 0) fail(`scope_profiles must name at least one of ${APP_SCOPE_PROFILE_NAMES.join(', ')}`)
  for (const profile of input) {
    if (appScopeProfileMethods(profile) === null) {
      fail(`scope profile "${profile}" is not one of ${APP_SCOPE_PROFILE_NAMES.join(', ')}`)
    }
  }
  const out = [...input].sort()
  for (let index = 1; index < out.length; index += 1) {
    if (out[index] === out[index - 1]) fail('scope_profiles contains a duplicate')
  }
  return out
}

function strings(value: unknown, field: string): string[] {
  if (!Array.isArray(value) || !value.every((entry) => typeof entry === 'string')) {
    fail(`${field} must be an array of strings`)
  }
  return [...value] as string[]
}

/**
 * Decodes one projected app registration.
 *
 * Strict about unknown fields, for the reason the Go decoder is: a document
 * carrying `client_secret` names a field this schema does not have, and is
 * refused rather than published and quietly ignored.
 */
export function decodeAppRegistration(data: string, scope: string, entityId: string): AppRegistrationV1 {
  let decoded: unknown
  try {
    decoded = JSON.parse(data) as unknown
  } catch (error) {
    fail(`decode app registration: ${(error as Error).message}`)
  }
  if (typeof decoded !== 'object' || decoded === null || Array.isArray(decoded)) {
    fail('decode app registration: not an object')
  }
  const raw = decoded as Record<string, unknown>
  for (const key of Object.keys(raw)) {
    if (!KNOWN_FIELDS.includes(key)) fail(`decode app registration: json: unknown field "${key}"`)
  }
  if (raw['schema'] !== SCHEMA_APP_REGISTRATION_V1) {
    fail(`app registration schema must be ${SCHEMA_APP_REGISTRATION_V1}`)
  }
  const id = text(raw['id'], 'id')
  if (!isTeamPolicyIdentifier(id)) fail('id must be a canonical lowercase identifier')
  const repository = assertRepositoryCoordinate(text(raw['repository'], 'repository'))
  const coordinate = text(raw['app_coordinate'], 'app_coordinate')
  const parsed = parseAppRegistrationCoordinate(coordinate)
  if (parsed.repository !== repository || parsed.id !== id) {
    fail('app_coordinate does not match the app repository and id')
  }
  const action = raw['action']
  if (!isAction(action)) fail('action must be register, update, or revoke')
  const previous = raw['previous_event_id'] === undefined ? '' : text(raw['previous_event_id'], 'previous_event_id')
  if (previous !== '' && !isLowerHex(previous, 32)) fail('previous_event_id must be a lowercase event ID')
  if ((previous === '') !== (action === 'register')) fail('only a root revision may use action register')
  const name = text(raw['name'], 'name')
  if (name === '' || name !== name.trim() || utf8Length(name) > MAX_APP_REGISTRATION_NAME_BYTES) {
    fail(`name must be canonical non-empty UTF-8 no longer than ${MAX_APP_REGISTRATION_NAME_BYTES} bytes`)
  }
  const homepage = homepageForDisplay(text(raw['homepage_url'], 'homepage_url'))
  const contact = text(raw['contact_pubkey'], 'contact_pubkey')
  if (!isLowerHex(contact, 32)) fail('contact_pubkey must be a lowercase public key')
  const policy = text(raw['policy'], 'policy')
  const policyEventId = text(raw['policy_event_id'], 'policy_event_id')
  if (!isLowerHex(policyEventId, 32)) fail('policy_event_id must be a lowercase event ID')
  const originsEventId = text(raw['origins_event_id'], 'origins_event_id')
  if (!isLowerHex(originsEventId, 32)) fail('origins_event_id must be a lowercase event ID')
  const patterns = canonicalRedirectPatterns(strings(raw['redirect_uri_patterns'], 'redirect_uri_patterns'))
  const profiles = canonicalScopeProfiles(strings(raw['scope_profiles'], 'scope_profiles'))
  const revokedAt = raw['revoked_at']
  if (revokedAt !== undefined && (!Number.isSafeInteger(revokedAt) || Number(revokedAt) <= 0)) {
    fail('revoked_at must be a positive Unix timestamp')
  }
  // A tombstone states one fact. Letting revocation also carry a live payload
  // would make it a way to publish a final unreviewed registration.
  if ((action === 'revoke') !== (revokedAt !== undefined)) {
    fail('revoked_at is set exactly on an action revoke revision')
  }
  if (scope !== repository || entityId !== id) {
    fail('app registration entity identity does not match data')
  }
  return {
    schema: SCHEMA_APP_REGISTRATION_V1, id, app_coordinate: coordinate, repository, policy,
    policy_event_id: policyEventId, ...(previous === '' ? {} : { previous_event_id: previous }),
    action, name, homepage_url: homepage, redirect_uri_patterns: patterns,
    contact_pubkey: contact, scope_profiles: profiles, origins_event_id: originsEventId,
    ...(revokedAt === undefined ? {} : { revoked_at: revokedAt as number }),
  }
}

/**
 * The canonical entity body to publish, in Go's struct field order.
 *
 * Field order is the contract: `encodeGoJson` reproduces `encoding/json`
 * marshalling a struct, whose order has no rule other than the declaration's.
 */
export function appRegistrationEntityData(payload: AppRegistrationV1): JsonObject {
  return {
    schema: SCHEMA_APP_REGISTRATION_V1,
    id: payload.id,
    app_coordinate: payload.app_coordinate,
    repository: payload.repository,
    policy: payload.policy,
    policy_event_id: payload.policy_event_id,
    ...(payload.previous_event_id === undefined || payload.previous_event_id === ''
      ? {}
      : { previous_event_id: payload.previous_event_id }),
    action: payload.action,
    name: payload.name,
    homepage_url: payload.homepage_url,
    redirect_uri_patterns: [...payload.redirect_uri_patterns],
    contact_pubkey: payload.contact_pubkey,
    scope_profiles: [...payload.scope_profiles],
    origins_event_id: payload.origins_event_id,
    ...(payload.revoked_at === undefined ? {} : { revoked_at: payload.revoked_at }),
  }
}

/**
 * Canonicalizes a registration this client is about to sign, refusing anything
 * it cannot reproduce exactly. Publishing is the fail-closed direction.
 */
export function canonicalPublishableAppRegistration(payload: AppRegistrationV1): AppRegistrationV1 {
  const canonical: AppRegistrationV1 = {
    ...payload,
    schema: SCHEMA_APP_REGISTRATION_V1,
    homepage_url: canonicalPublishableHomepageUrl(payload.homepage_url),
    redirect_uri_patterns: canonicalRedirectPatterns(payload.redirect_uri_patterns),
    scope_profiles: canonicalScopeProfiles(payload.scope_profiles),
  }
  // Round-tripping the decoder is what proves the bytes about to be signed are
  // the bytes a reader will accept, rather than something only the writer likes.
  return decodeAppRegistration(
    encodeGoJson(appRegistrationEntityData(canonical)),
    canonical.repository,
    canonical.id,
  )
}
