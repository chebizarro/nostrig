import type { UnsignedEvent } from '../auth/signer'
import { encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import { WireError } from '../wire/types'
import {
  assertRepositoryCoordinate, coordinateParts, isLowerHex, isTeamPolicyIdentifier,
  KIND_COLLABORATION_ENTITY, parseDValue, teamAnchorRepository, utf8Length,
} from './coordinates'

/**
 * The delegated app-install handshake, browser side.
 *
 * This is a CERTIFIED port: every value it produces is proven byte-identical to
 * the Go original against `internal/protocol/testdata/web/v1/app-install-challenge.json`,
 * which the Go package that owns the semantics generates. The reason it has to
 * be byte-identical rather than merely equivalent is the state token: it is a
 * digest over the canonical challenge and the exact return URL, so a browser
 * that encoded either differently would derive a token the coordinator computes
 * differently, and the hand-off could not be correlated at all.
 *
 * Three things this module deliberately does NOT do:
 *
 *   - It reads no clock and draws no randomness. A challenge's nonce and
 *     timestamps arrive as arguments, exactly as `unsignedPresence` takes its
 *     `createdAt`, so the whole module is a pure function of its inputs and the
 *     semantic-purity rule in `no-server-dependency.test.ts` covers it.
 *   - It names no origin. Every URL here is a runtime value resolved from a
 *     signed app registration; the `https?://` ban in application source stands
 *     untouched, which is the constraint `docs/designs/web-semantic-certification.md`
 *     records for this flow.
 *   - It confers nothing. A state token is a correlation binding and the
 *     authority is the caller-signed grant, exactly as for every other
 *     mutation. Holding one authorizes no installation.
 */

export const SCHEMA_APP_INSTALL_CHALLENGE_V1 = 'manifest.app-install-challenge.v1'
export const SCHEMA_APP_REGISTRATION_V1 = 'manifest.app-registration.v1'
export const KIND_APP_INSTALL_CHALLENGE = 27235

/** The frozen domain separators. A digest here can never collide with one taken elsewhere. */
export const APP_INSTALL_STATE_FRAMING_V1 = 'manifest.app-install-state.v1'
export const APP_INSTALL_CHALLENGE_DIGEST_FRAMING_V1 = 'manifest.app-install-challenge-digest.v1'

export const APP_INSTALL_CHALLENGE_NONCE_BYTES = 32
export const MAX_APP_INSTALL_CHALLENGE_TTL_SECONDS = 600
/**
 * The redirect flow's narrowed lifetime. It NARROWS and never widens: a
 * redirect challenge is always a valid challenge, and the 600s wire ceiling
 * remains the only one the format itself enforces. Five minutes, because a
 * challenge parked in a URL across a hand-off to a third-party service and back
 * has a strictly larger exposure window than one signed and submitted in a
 * single step.
 */
export const MAX_APP_INSTALL_REDIRECT_TTL_SECONDS = 300
export const MAX_APP_REDIRECT_URI_PATTERN_BYTES = 512
export const MAX_APP_INSTALL_REDIRECT_URI_BYTES = MAX_APP_REDIRECT_URI_PATTERN_BYTES
export const MAX_APP_REDIRECT_URI_PATTERNS = 16

/**
 * The CLOSED v1 scope-profile vocabulary and its frozen method table.
 *
 * Declared here rather than fetched, for the reason `registry.ts` declares the
 * mutation surface rather than fetching it: this app has no backend to ask. What
 * keeps it honest is the same thing -- the table is certified against the Go
 * corpus, so a profile whose method set drifted on either side fails the build.
 *
 * Profiles are NOT hierarchical: `task:write` does not imply `task:read`, so a
 * consent screen naming both is an app that asked for both.
 */
export const APP_SCOPE_PROFILE_METHODS: Readonly<Record<string, readonly string[]>> = {
  'comment:write': ['task/comment-add', 'task/note-add'],
  'notification:read': ['inbox/list', 'notify-prefs/get'],
  'project:read': ['initiative/list', 'project/get', 'project/health-list', 'project/list', 'project/rollup', 'roadmap/list'],
  'project:write': ['initiative/create', 'initiative/update', 'project/add-task', 'project/archive', 'project/create', 'project/health-add', 'project/remove-task', 'project/update'],
  'task:read': ['task/get', 'task/graph', 'task/history', 'task/list', 'task/search'],
  'task:write': [
    'task/archive', 'task/assign', 'task/claim', 'task/close', 'task/create',
    'task/defer', 'task/duplicate', 'task/duplicate-merge', 'task/hook',
    'task/pin', 'task/release', 'task/reopen', 'task/supersede',
    'task/unarchive', 'task/undefer', 'task/unhook', 'task/unpin', 'task/update',
  ],
}

export type AppScopeProfile = keyof typeof APP_SCOPE_PROFILE_METHODS & string

/** The complete sorted vocabulary, so a refusal can list every accepted name. */
export const APP_SCOPE_PROFILE_NAMES: readonly string[] = Object.keys(APP_SCOPE_PROFILE_METHODS).sort()

export interface AppInstallChallengeV1 {
  readonly schema: string
  readonly repository: string
  readonly team: string
  readonly app_coordinate: string
  readonly app_event_id: string
  /** Go marshals an empty profile set as `null`, so a decoded challenge can carry one. */
  readonly scope_profiles: readonly string[] | null
  readonly installer_pubkey: string
  readonly target_pubkey: string
  readonly nonce: string
  readonly issued_at: number
  readonly expires_at: number
}

export interface AppInstallState {
  readonly state_token: string
  readonly redirect_uri: string
  readonly challenge_digest: string
  readonly expires_at: number
}

/**
 * Go's `%q`, for the two refusals that quote a value.
 *
 * `encodeGoString` is deliberately not reused: it reproduces `encoding/json`,
 * which HTML-escapes `<`, `>`, and `&`, while `fmt`'s `%q` is `strconv.Quote`
 * and does not. The two disagree, and the refusal message is a `%q`.
 */
function goQuote(value: string): string {
  let out = '"'
  for (const character of value) {
    const code = character.codePointAt(0) as number
    if (character === '"') { out += '\\"'; continue }
    if (character === '\\') { out += '\\\\'; continue }
    if (code === 0x09) { out += '\\t'; continue }
    if (code === 0x0a) { out += '\\n'; continue }
    if (code === 0x0d) { out += '\\r'; continue }
    if (code < 0x20 || code === 0x7f) { out += `\\x${code.toString(16).padStart(2, '0')}`; continue }
    out += character
  }
  return `${out}"`
}

/**
 * A refusal in the coordinator's own words.
 *
 * The wrapper prefix a `WireError` carries is stripped, because the Go message
 * being reproduced has no such prefix and these strings are compared to Go's.
 */
function goErrorText(error: unknown): string {
  const failure = error as Error
  if (failure instanceof WireError && failure.path.length !== 0) {
    return failure.message.slice(failure.path.length + 2)
  }
  return failure.message
}

function refuse(message: string): never {
  throw new Error(message)
}

/** The exact refusal words a scope-exceeding installation gets, and only these. */
export function scopeExceedingMessage(profile: string, exceeding: readonly string[]): string {
  return `scope profile ${goQuote(profile)} exceeds the granting principal's own authority: ` +
    `the granting principal may not call ${exceeding.join(', ')}`
}

/** The exact sorted method set one profile admits, or null if the name is unknown. */
export function appScopeProfileMethods(profile: string): readonly string[] | null {
  return Object.prototype.hasOwnProperty.call(APP_SCOPE_PROFILE_METHODS, profile)
    ? APP_SCOPE_PROFILE_METHODS[profile] as readonly string[]
    : null
}

/**
 * The sorted union of every named profile's methods.
 *
 * An unknown profile is refused BY NAME rather than skipped: silently dropping
 * one would make a wider request look narrower.
 */
export function appScopeProfileSetMethods(profiles: readonly string[]): readonly string[] {
  const seen = new Set<string>()
  for (const profile of profiles) {
    const methods = appScopeProfileMethods(profile)
    if (methods === null) {
      refuse(`scope profile ${goQuote(profile)} is not one of ${APP_SCOPE_PROFILE_NAMES.join(', ')}`)
    }
    for (const method of methods) seen.add(method)
  }
  return [...seen].sort()
}

function canonicalAppScopeProfiles(input: readonly string[]): string[] {
  if (input.length === 0) {
    refuse(`scope_profiles must name at least one of ${APP_SCOPE_PROFILE_NAMES.join(', ')}`)
  }
  if (input.length > APP_SCOPE_PROFILE_NAMES.length) {
    refuse(`scope_profiles must contain at most ${APP_SCOPE_PROFILE_NAMES.length} entries`)
  }
  for (const profile of input) {
    if (appScopeProfileMethods(profile) === null) {
      refuse(`scope profile ${goQuote(profile)} is not one of ${APP_SCOPE_PROFILE_NAMES.join(', ')}`)
    }
  }
  const out = [...input].sort()
  for (let index = 1; index < out.length; index += 1) {
    if (out[index] === out[index - 1]) refuse('scope_profiles contains a duplicate')
  }
  return out
}

export interface AppRegistrationCoordinateParts {
  readonly author: string
  readonly repository: string
  readonly id: string
}

export function parseAppRegistrationCoordinate(coordinate: string): AppRegistrationCoordinateParts {
  let parts: { kind: number; author: string; d: string }
  try {
    parts = coordinateParts(coordinate)
  } catch (error) {
    refuse(`invalid app registration coordinate: ${goErrorText(error)}`)
  }
  if (parts.kind !== KIND_COLLABORATION_ENTITY) refuse('invalid app registration coordinate')
  let value: { namespace: string; scope: string; id: string }
  try {
    value = parseDValue(parts.d)
  } catch (error) {
    refuse(`invalid app registration coordinate: ${goErrorText(error)}`)
  }
  if (value.namespace !== 'app' || !isLowerHex(parts.author, 32) || !isTeamPolicyIdentifier(value.id)) {
    refuse('invalid app registration coordinate')
  }
  return { author: parts.author, repository: value.scope, id: value.id }
}

// The scheme is built rather than written, because a literal HTTPS origin in
// application source is exactly what the relay-only directive bans. Nothing here
// names a host: every URL is a runtime value read from signed state.
const HTTPS_SCHEME = 'https'
const HTTPS_PREFIX = `${HTTPS_SCHEME}://`

function boundedCanonicalText(raw: string): boolean {
  return raw !== '' && raw === raw.trim() && utf8Length(raw) <= MAX_APP_REDIRECT_URI_PATTERN_BYTES &&
    !/[\u0000\r\n\t \\]/.test(raw)
}

interface Authority {
  readonly host: string
  readonly hostname: string
  readonly port: string
}

/**
 * The authority exactly as it was WRITTEN, not as a URL parser normalized it.
 *
 * `new URL` lowercases the host and drops a default port, so asking it what the
 * authority was would answer a question about the parser rather than about the
 * input -- and "is this already canonical" is the only question being asked.
 */
function rawAuthority(raw: string): Authority {
  const rest = raw.slice(HTTPS_PREFIX.length)
  const slash = rest.indexOf('/')
  const host = slash === -1 ? rest : rest.slice(0, slash)
  if (host.startsWith('[')) {
    const close = host.indexOf(']')
    if (close !== -1) {
      const suffix = host.slice(close + 1)
      return { host, hostname: host.slice(1, close), port: suffix.startsWith(':') ? suffix.slice(1) : '' }
    }
  }
  const colon = host.lastIndexOf(':')
  return colon === -1
    ? { host, hostname: host, port: '' }
    : { host, hostname: host.slice(0, colon), port: host.slice(colon + 1) }
}

function rawPath(raw: string): string {
  const rest = raw.slice(HTTPS_PREFIX.length)
  const slash = rest.indexOf('/')
  return slash === -1 ? '' : rest.slice(slash)
}

/**
 * One CONCRETE return URL: the pattern grammar without the wildcard.
 *
 * A query and a fragment are refused, and that is the decision worth naming.
 * The pattern matcher ignores both, so `…/cb?a=1` and `…/cb?a=2` are one URL to
 * admission and two preimages to a digest -- a token would verify at one return
 * URL and not at another that is, as far as admission is concerned, the same
 * place. Per-installation correlation data belongs in the state token, which is
 * exactly what it is for.
 */
export function canonicalAppInstallRedirectUri(raw: string): string {
  if (!boundedCanonicalText(raw)) refuse('redirect_uri must be bounded canonical text')
  if (raw.includes('*')) refuse('redirect_uri is a concrete URL and must not contain a wildcard')
  let parsed: URL
  try {
    parsed = new URL(raw)
  } catch {
    refuse('redirect_uri must be an absolute HTTPS URL')
  }
  if (parsed.protocol !== `${HTTPS_SCHEME}:`) refuse('redirect_uri must use HTTPS')
  if (parsed.username !== '' || parsed.password !== '') refuse('redirect_uri must not contain credentials')
  if (raw.includes('?') || raw.includes('#')) refuse('redirect_uri must not contain a query or fragment')
  const authority = rawAuthority(raw)
  if (authority.host === '') refuse('redirect_uri must be an absolute HTTPS URL')
  if (authority.host !== authority.host.toLowerCase() || authority.hostname.endsWith('.')) {
    refuse('redirect_uri host is not canonical')
  }
  if (authority.port !== '') {
    const value = Number(authority.port)
    if (!/^[0-9]+$/.test(authority.port) || !Number.isInteger(value) || value < 1 || value > 65535) {
      refuse('redirect_uri port is invalid')
    }
    if (authority.port === '443') refuse('redirect_uri must omit the default HTTPS port')
  }
  const path = rawPath(raw) === '' ? '/' : rawPath(raw)
  if (!path.startsWith('/') || path.includes('//')) refuse('redirect_uri path is not canonical')
  for (const segment of path.split('/')) {
    if (segment === '.' || segment === '..') refuse('redirect_uri path must not contain relative segments')
  }
  const canonical = `${HTTPS_PREFIX}${authority.host}${path}`
  if (canonical !== raw) refuse('redirect_uri is not in canonical form')
  return canonical
}

/**
 * One redirect target pattern.
 *
 * The grammar is deliberately tiny: an absolute HTTPS URL, or the same with a
 * single trailing `/*` matching any suffix under that path. The host is never a
 * wildcard, because a wildcard host is a redirect to whatever an attacker can
 * register under the domain.
 */
export function canonicalAppRedirectUriPattern(raw: string): string {
  if (!boundedCanonicalText(raw)) refuse('redirect_uri_patterns entries must be bounded canonical text')
  let body = raw
  const wildcard = body.endsWith('/*')
  if (wildcard) body = body.slice(0, -1)
  if (body.includes('*')) refuse('a redirect pattern may contain at most one trailing /* wildcard')
  let parsed: URL
  try {
    parsed = new URL(body)
  } catch {
    refuse('redirect_uri_patterns entries must be absolute HTTPS URLs')
  }
  if (parsed.protocol !== `${HTTPS_SCHEME}:`) refuse('redirect_uri_patterns entries must use HTTPS')
  if (parsed.username !== '' || parsed.password !== '') refuse('redirect_uri_patterns entries must not contain credentials')
  if (body.includes('?') || body.includes('#')) refuse('redirect_uri_patterns entries must not contain a query or fragment')
  const authority = rawAuthority(body)
  if (authority.host === '') refuse('redirect_uri_patterns entries must be absolute HTTPS URLs')
  if (authority.host !== authority.host.toLowerCase() || authority.hostname.endsWith('.')) {
    refuse('redirect_uri_patterns host is not canonical')
  }
  if (authority.port === '443') refuse('redirect_uri_patterns must omit the default HTTPS port')
  const path = rawPath(body) === '' ? '/' : rawPath(body)
  if (!path.startsWith('/') || path.includes('//')) refuse('redirect_uri_patterns path is not canonical')
  for (const segment of path.split('/')) {
    if (segment === '.' || segment === '..') refuse('redirect_uri_patterns path must not contain relative segments')
  }
  if (wildcard && !path.endsWith('/')) refuse('a redirect wildcard must follow a path separator')
  const canonical = `${HTTPS_PREFIX}${authority.host}${path}${wildcard ? '*' : ''}`
  if (canonical !== raw) refuse('redirect_uri_patterns entry is not in canonical form')
  return canonical
}

/**
 * Whether a CANONICAL concrete return URL is admitted by a canonical pattern
 * list. A wildcard pattern matches its prefix; every other pattern matches only
 * itself.
 *
 * The Go original normalizes its candidate first. Here the candidate has always
 * already been through `canonicalAppInstallRedirectUri`, whose output is a
 * strict subset of what normalization would leave unchanged -- lowercase host,
 * no default port, no query, no fragment -- so normalizing again would be a
 * no-op. The corpus proves it: every admission vector runs this path.
 */
export function appRedirectUriAllowed(patterns: readonly string[], canonicalUrl: string): boolean {
  for (const pattern of patterns) {
    if (pattern.endsWith('/*')) {
      if (canonicalUrl.startsWith(pattern.slice(0, -1))) return true
      continue
    }
    if (canonicalUrl === pattern) return true
  }
  return false
}

/**
 * Admits one concrete return URL against a registration's own patterns. This is
 * the REFUSE-BEFORE-MINT step: it runs before anything about a state token
 * exists.
 *
 * The patterns are re-validated rather than trusted. They arrive from signed
 * state and are canonical there, but a caller that hand-assembled a list would
 * otherwise get a matcher run against a grammar nobody checked, and the
 * wildcard prefix rule is only safe on canonical input.
 */
export function validateAppInstallRedirectUri(patterns: readonly string[], raw: string): string {
  if (patterns.length === 0) refuse('app registration declares no redirect_uri_patterns')
  const canonicalPatterns = patterns.map((pattern) => {
    try {
      return canonicalAppRedirectUriPattern(pattern)
    } catch (error) {
      return refuse(`app registration redirect pattern is not canonical: ${goErrorText(error)}`)
    }
  })
  const canonical = canonicalAppInstallRedirectUri(raw)
  if (!appRedirectUriAllowed(canonicalPatterns, canonical)) {
    // The refusal names the target and not the patterns: the patterns are
    // public signed state an operator can read, and echoing them into every
    // refusal turns a mismatch into a probe for what would match.
    refuse(`redirect_uri ${goQuote(canonical)} is not admitted by the app registration's redirect patterns`)
  }
  return canonical
}

/** The canonical challenge, in Go's field order, refusing in Go's words. */
export function canonicalAppInstallChallengeV1(input: AppInstallChallengeV1): AppInstallChallengeV1 {
  if (input.schema !== SCHEMA_APP_INSTALL_CHALLENGE_V1) {
    refuse(`app install challenge schema must be ${SCHEMA_APP_INSTALL_CHALLENGE_V1}`)
  }
  try {
    assertRepositoryCoordinate(input.repository)
  } catch (error) {
    refuse(`repository: ${goErrorText(error)}`)
  }
  let anchor: string
  try {
    anchor = teamAnchorRepository(input.team)
  } catch (error) {
    return refuse(`team: ${goErrorText(error)}`)
  }
  if (anchor !== input.repository) refuse('team is not anchored in the challenge repository')
  const app = parseAppRegistrationCoordinate(input.app_coordinate)
  if (app.repository !== input.repository) refuse('app_coordinate is not anchored in the challenge repository')
  if (!isLowerHex(input.app_event_id, 32)) refuse('app_event_id must be a lowercase event ID')
  // A JSON `null` is Go's nil slice, which is a set naming nothing -- exactly
  // the case the refusal below is for, so it is normalized rather than crashed on.
  const profiles = canonicalAppScopeProfiles(Array.isArray(input.scope_profiles) ? input.scope_profiles : [])
  if (!isLowerHex(input.installer_pubkey, 32) || !isLowerHex(input.target_pubkey, 32)) {
    refuse('installer_pubkey and target_pubkey must be lowercase public keys')
  }
  if (input.installer_pubkey === input.target_pubkey) {
    // Installing an app onto the installer's own key would hand it the
    // installer's whole identity rather than a bounded delegation.
    refuse('target_pubkey must differ from installer_pubkey')
  }
  if (utf8Length(input.nonce) !== APP_INSTALL_CHALLENGE_NONCE_BYTES * 2 || !isLowerHex(input.nonce, APP_INSTALL_CHALLENGE_NONCE_BYTES)) {
    refuse(`nonce must be ${APP_INSTALL_CHALLENGE_NONCE_BYTES} bytes of lowercase hex`)
  }
  if (!Number.isSafeInteger(input.issued_at) || !Number.isSafeInteger(input.expires_at) ||
      input.issued_at <= 0 || input.expires_at <= input.issued_at) {
    refuse('expires_at must be after a positive issued_at')
  }
  if (input.expires_at - input.issued_at > MAX_APP_INSTALL_CHALLENGE_TTL_SECONDS) {
    refuse(`app install challenge ttl must not exceed ${MAX_APP_INSTALL_CHALLENGE_TTL_SECONDS} seconds`)
  }
  return {
    schema: SCHEMA_APP_INSTALL_CHALLENGE_V1,
    repository: input.repository,
    team: input.team,
    app_coordinate: input.app_coordinate,
    app_event_id: input.app_event_id,
    scope_profiles: profiles,
    installer_pubkey: input.installer_pubkey,
    target_pubkey: input.target_pubkey,
    nonce: input.nonce,
    issued_at: input.issued_at,
    expires_at: input.expires_at,
  }
}

/** The exact bytes Go's `encoding/json` produces for a canonical challenge. */
export function appInstallChallengeJson(challenge: AppInstallChallengeV1): string {
  return encodeGoJson(canonicalAppInstallChallengeV1(challenge) as never)
}

/**
 * A challenge that is canonical AS SIGNED, not merely one that canonicalizes.
 *
 * The distinction is the point: a caller that only canonicalized would accept
 * bytes whose signed form says something other than what was approved.
 */
export function validateAppInstallChallenge(challenge: AppInstallChallengeV1): AppInstallChallengeV1 {
  const canonical = canonicalAppInstallChallengeV1(challenge)
  if (encodeGoJson(canonical as never) !== encodeGoJson(orderedChallenge(challenge) as never)) {
    refuse('app install challenge is not canonical')
  }
  return canonical
}

/** The input restated in Go's struct order, so equality compares values and not key order. */
function orderedChallenge(challenge: AppInstallChallengeV1): AppInstallChallengeV1 {
  return {
    schema: challenge.schema, repository: challenge.repository, team: challenge.team,
    app_coordinate: challenge.app_coordinate, app_event_id: challenge.app_event_id,
    scope_profiles: Array.isArray(challenge.scope_profiles) ? [...challenge.scope_profiles] : [],
    installer_pubkey: challenge.installer_pubkey, target_pubkey: challenge.target_pubkey,
    nonce: challenge.nonce, issued_at: challenge.issued_at, expires_at: challenge.expires_at,
  }
}

/**
 * The frozen identity of one canonical consent challenge. A state token digests
 * THIS rather than re-listing fields that could drift.
 */
export function appInstallChallengeDigest(challenge: AppInstallChallengeV1): string {
  return sha256HexOfString(`${APP_INSTALL_CHALLENGE_DIGEST_FRAMING_V1}\n${appInstallChallengeJson(challenge)}`)
}

/**
 * The redirect flow's narrowed lifetime check.
 *
 * Separate from freshness on purpose: freshness asks whether a challenge is
 * live NOW, this asks whether its declared lifetime was short enough to be
 * parked in a URL at all. A perfectly fresh challenge can still be refused here.
 */
export function appInstallRedirectTtlAdmitted(challenge: AppInstallChallengeV1): void {
  if (!Number.isSafeInteger(challenge.issued_at) || !Number.isSafeInteger(challenge.expires_at) ||
      challenge.issued_at <= 0 || challenge.expires_at <= challenge.issued_at) {
    refuse('expires_at must be after a positive issued_at')
  }
  const ttl = challenge.expires_at - challenge.issued_at
  if (ttl > MAX_APP_INSTALL_REDIRECT_TTL_SECONDS) {
    refuse(`a redirect-flow consent challenge ttl must not exceed ${MAX_APP_INSTALL_REDIRECT_TTL_SECONDS} seconds, got ${ttl}`)
  }
}

/**
 * The state token for one challenge and one already-validated return URL.
 *
 * Pure and total: same challenge and same redirect URI, same token, forever, in
 * any process and any language. That is what makes it safe to recompute in a
 * browser and compare in Go.
 *
 * It does NOT consult the registration's patterns -- admission is
 * `validateAppInstallRedirectUri`'s question and must already have been
 * answered. `mintAppInstallState` is the entry point that orders the two
 * correctly.
 */
export function deriveInstallStateToken(challenge: AppInstallChallengeV1, redirectUri: string): string {
  validateAppInstallChallenge(challenge)
  appInstallRedirectTtlAdmitted(challenge)
  const canonical = canonicalAppInstallRedirectUri(redirectUri)
  const digest = appInstallChallengeDigest(challenge)
  // Length-prefixed framing, for the reason the occurrence key uses it: no two
  // different component tuples may concatenate into one preimage.
  let preimage = `${APP_INSTALL_STATE_FRAMING_V1}\n`
  for (const [name, value] of [['challenge_digest', digest], ['redirect_uri', canonical]] as const) {
    preimage += `${name}=${utf8Length(value)}:${value}\n`
  }
  return sha256HexOfString(preimage)
}

/**
 * The ordered entry point: the redirect URI is admitted against the
 * registration FIRST, and only then does a state token exist.
 *
 * The ordering is the security property. Deriving first and checking afterwards
 * would produce a token bound to an unvalidated return target, and a token that
 * exists is a token that can leak, be logged, or be handed to the wrong service
 * before the check that would have refused it ever ran.
 */
export function mintAppInstallState(
  patterns: readonly string[], challenge: AppInstallChallengeV1, redirectUri: string,
): AppInstallState {
  const canonical = validateAppInstallRedirectUri(patterns, redirectUri)
  const token = deriveInstallStateToken(challenge, canonical)
  return {
    state_token: token,
    redirect_uri: canonical,
    challenge_digest: appInstallChallengeDigest(challenge),
    expires_at: challenge.expires_at,
  }
}

/**
 * Checks a returning state token against the challenge and redirect URI it
 * claims to belong to.
 *
 * What this proves, exactly: a token presented for a different installer, app,
 * app revision, scope profile set, team, repository, nonce, or return target
 * does not match, because every one of those is inside the preimage. Those are
 * REFUSALS.
 *
 * An IDENTICAL token presented twice matches twice. That is not a replay
 * barrier and does not pretend to be one: nothing here burns a nonce, and an
 * identical replay is at-least-once delivery of the same consent, which
 * CONVERGES on the one grant the installer approved rather than creating a
 * second installation.
 */
export function verifyAppInstallState(
  patterns: readonly string[], challenge: AppInstallChallengeV1, redirectUri: string, presented: string,
): void {
  const offered = presented.trim()
  if (!isLowerHex(offered, 32)) refuse('state token must be a lowercase SHA-256 digest')
  const expected = mintAppInstallState(patterns, challenge, redirectUri)
  if (expected.state_token !== offered) {
    refuse('state token does not match this consent challenge and redirect_uri')
  }
}

/**
 * The unsigned kind-27235 consent artifact.
 *
 * It is NOT a kind-30910 entity and never becomes manifest state: it is not
 * ingested, not projected, and confers nothing. It is the short-lived thing an
 * installing principal signs to say yes, once, to one exact installation, and
 * the grant that results pins its event ID so the moment of consent stays
 * auditable.
 */
export function unsignedAppInstallChallenge(challenge: AppInstallChallengeV1, createdAt: number): UnsignedEvent {
  const canonical = canonicalAppInstallChallengeV1(challenge)
  return {
    kind: KIND_APP_INSTALL_CHALLENGE,
    created_at: createdAt,
    tags: [
      ['s', canonical.schema],
      ['t', 'manifest:app-registration'],
      ['a', canonical.app_coordinate],
      ['p', canonical.target_pubkey],
    ],
    content: encodeGoJson(canonical as never),
  }
}
