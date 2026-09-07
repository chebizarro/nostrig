import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import {
  APP_SCOPE_PROFILE_METHODS,
  KIND_APP_INSTALL_CHALLENGE,
  MAX_APP_INSTALL_CHALLENGE_TTL_SECONDS,
  MAX_APP_INSTALL_REDIRECT_TTL_SECONDS,
  appInstallChallengeDigest,
  appInstallChallengeJson,
  appInstallRedirectTtlAdmitted,
  canonicalAppInstallChallengeV1,
  canonicalAppInstallRedirectUri,
  canonicalAppRedirectUriPattern,
  deriveInstallStateToken,
  mintAppInstallState,
  scopeExceedingMessage,
  unsignedAppInstallChallenge,
  validateAppInstallChallenge,
  validateAppInstallRedirectUri,
  verifyAppInstallState,
  type AppInstallChallengeV1,
} from './app-install'

/**
 * The delegated app-install handshake, certified against Go.
 *
 * The corpus is read in place from the package that owns the semantics -- never
 * copied under `web/` -- so regenerating it in Go and forgetting to update this
 * port fails the web build. That is the only arrangement in which "certified
 * against Go" means anything.
 *
 * What is being certified is not "the browser agrees roughly". It is that the
 * browser produces the SAME BYTES: the canonical challenge JSON is the preimage
 * of the challenge digest, the challenge digest is inside the state token's
 * preimage, and the state token is the value the coordinator recomputes. One
 * byte of disagreement anywhere in that chain and the hand-off cannot be
 * correlated at all.
 */
interface ChallengeVector {
  name: string
  about: string
  challenge: AppInstallChallengeV1
  accepted: boolean
  canonical?: string
  already_canonical: boolean
  digest?: string
  error?: string
  validate_error?: string
  redirect_ttl_admitted: boolean
  redirect_ttl_error?: string
}
interface UriVector { name: string; about: string; raw: string; accepted: boolean; canonical?: string; error?: string }
interface AdmissionVector { name: string; about: string; patterns: string[] | null; redirect_uri: string; accepted: boolean; canonical?: string; error?: string }
interface StateVector {
  name: string; about: string; patterns: string[] | null; challenge: AppInstallChallengeV1
  redirect_uri: string; accepted: boolean
  state?: { state_token: string; redirect_uri: string; challenge_digest: string; expires_at: number }
  error?: string; presented?: string; verified: boolean; verify_error?: string
}
interface EventVector { name: string; about: string; challenge: AppInstallChallengeV1; created_at: number; kind: number; tags: string[][]; content: string }
interface ScopeMessageVector { name: string; profile: string; exceeding: string[]; message: string }
interface Corpus {
  schema: string
  max_redirect_ttl_seconds: number
  max_challenge_ttl_seconds: number
  challenge_kind: number
  scope_profile_methods: Record<string, string[]>
  challenges: ChallengeVector[]
  redirect_uris: UriVector[]
  redirect_patterns: UriVector[]
  admissions: AdmissionVector[]
  states: StateVector[]
  events: EventVector[]
  scope_messages: ScopeMessageVector[]
}

const path = join(
  resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', '..', '..'),
  'internal', 'protocol', 'testdata/web/v1/app-install-challenge.json',
)
const corpus = JSON.parse(readFileSync(path, 'utf8')) as Corpus

describe('certified delegated app-install handshake', () => {
  it('uses the frozen corpus', () => {
    expect(corpus.schema).toBe('manifest.web-app-install-corpus.v1')
    expect(corpus.challenge_kind).toBe(KIND_APP_INSTALL_CHALLENGE)
    expect(corpus.max_challenge_ttl_seconds).toBe(MAX_APP_INSTALL_CHALLENGE_TTL_SECONDS)
    // The narrowed ceiling is the one constant no vector could reveal: a
    // lifetime nobody narrowed looks exactly like one that was.
    expect(corpus.max_redirect_ttl_seconds).toBe(MAX_APP_INSTALL_REDIRECT_TTL_SECONDS)
    expect(corpus.max_redirect_ttl_seconds).toBeLessThan(corpus.max_challenge_ttl_seconds)
  })

  it('declares the coordinator’s own scope-profile table and nothing else', () => {
    expect(Object.keys(APP_SCOPE_PROFILE_METHODS).sort()).toEqual(Object.keys(corpus.scope_profile_methods).sort())
    for (const [profile, methods] of Object.entries(corpus.scope_profile_methods)) {
      expect(APP_SCOPE_PROFILE_METHODS[profile], profile).toEqual(methods)
    }
  })

  it.each(corpus.challenges)('challenge $name canonicalizes byte-identically to Go', (vector) => {
    if (!vector.accepted) {
      expect(() => canonicalAppInstallChallengeV1(vector.challenge)).toThrow(vector.error)
      expect(() => validateAppInstallChallenge(vector.challenge)).toThrow(vector.validate_error)
      return
    }
    expect(appInstallChallengeJson(vector.challenge)).toBe(vector.canonical)
    if (vector.already_canonical) {
      expect(validateAppInstallChallenge(vector.challenge)).toBeDefined()
      expect(appInstallChallengeDigest(vector.challenge)).toBe(vector.digest)
      return
    }
    // Canonicalizing is not the same question as being canonical: a challenge
    // whose signed bytes are not the canonical ones says something other than
    // what was approved.
    expect(() => validateAppInstallChallenge(vector.challenge)).toThrow(vector.validate_error)
  })

  it.each(corpus.challenges)('challenge $name reaches Go’s redirect-lifetime verdict', (vector) => {
    if (vector.redirect_ttl_admitted) {
      expect(() => appInstallRedirectTtlAdmitted(vector.challenge)).not.toThrow()
      return
    }
    expect(() => appInstallRedirectTtlAdmitted(vector.challenge)).toThrow(vector.redirect_ttl_error)
  })

  it.each(corpus.redirect_uris)('redirect uri $name is canonical/refused exactly as Go says', (vector) => {
    if (!vector.accepted) {
      expect(() => canonicalAppInstallRedirectUri(vector.raw)).toThrow(vector.error)
      return
    }
    expect(canonicalAppInstallRedirectUri(vector.raw)).toBe(vector.canonical)
  })

  it.each(corpus.redirect_patterns)('redirect pattern $name is canonical/refused exactly as Go says', (vector) => {
    if (!vector.accepted) {
      expect(() => canonicalAppRedirectUriPattern(vector.raw)).toThrow(vector.error)
      return
    }
    expect(canonicalAppRedirectUriPattern(vector.raw)).toBe(vector.canonical)
  })

  it.each(corpus.admissions)('admission $name reaches Go’s verdict in Go’s words', (vector) => {
    const patterns = vector.patterns ?? []
    if (!vector.accepted) {
      expect(() => validateAppInstallRedirectUri(patterns, vector.redirect_uri)).toThrow(vector.error)
      return
    }
    expect(validateAppInstallRedirectUri(patterns, vector.redirect_uri)).toBe(vector.canonical)
  })

  it.each(corpus.states)('state $name derives and verifies exactly as Go does', (vector) => {
    const patterns = vector.patterns ?? []
    if (!vector.accepted) {
      expect(() => mintAppInstallState(patterns, vector.challenge, vector.redirect_uri)).toThrow(vector.error)
    } else {
      const state = mintAppInstallState(patterns, vector.challenge, vector.redirect_uri)
      expect(state.state_token).toBe(vector.state?.state_token)
      expect(state.redirect_uri).toBe(vector.state?.redirect_uri)
      expect(state.challenge_digest).toBe(vector.state?.challenge_digest)
      expect(state.expires_at).toBe(vector.state?.expires_at)
      expect(deriveInstallStateToken(vector.challenge, state.redirect_uri)).toBe(vector.state?.state_token)
    }
    const presented = vector.presented ?? ''
    if (vector.verified) {
      expect(() => verifyAppInstallState(patterns, vector.challenge, vector.redirect_uri, presented)).not.toThrow()
      return
    }
    expect(() => verifyAppInstallState(patterns, vector.challenge, vector.redirect_uri, presented)).toThrow(vector.verify_error)
  })

  it('converges rather than refusing on an identical replay, and says so in the corpus', () => {
    const replay = corpus.states.find((vector) => vector.name === 'identical-replay-converges')
    expect(replay?.verified).toBe(true)
    const first = corpus.states.find((vector) => vector.name === 'derived')
    // The same consent presented twice is the same installation, not two.
    expect(replay?.state?.state_token).toBe(first?.state?.state_token)
    // And a different return target is a REFUSAL, which is what makes the
    // convergence above a property rather than an absence of checking.
    expect(corpus.states.find((vector) => vector.name === 'different-redirect-refuses')?.verified).toBe(false)
  })

  it.each(corpus.events)('event $name is the artifact Go would have signed', (vector) => {
    const event = unsignedAppInstallChallenge(vector.challenge, vector.created_at)
    expect(event.kind).toBe(vector.kind)
    expect(event.created_at).toBe(vector.created_at)
    expect(event.tags.map((tag) => [...tag])).toEqual(vector.tags)
    expect(event.content).toBe(vector.content)
  })

  it.each(corpus.scope_messages)('scope refusal $name uses the coordinator’s exact words', (vector) => {
    expect(scopeExceedingMessage(vector.profile, vector.exceeding)).toBe(vector.message)
  })
})
