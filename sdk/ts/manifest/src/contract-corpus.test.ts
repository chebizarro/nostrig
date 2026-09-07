import { describe, expect, it } from 'vitest'

import {
  ALL_SCOPE_PROFILES,
  CONTRACT_SCHEMA_ID,
  CONTRACT_VERSION,
  METHOD_INFO,
  METHOD_MANIFEST_VERSION,
  type ScopeProfile,
} from './contract.gen.js'
import {
  AUTHORIZATION_SCHEME,
  GRANT_TAG_NAME,
  KIND_HTTP_AUTH,
  MAX_AUTH_EVENT_AGE_SECONDS,
} from './auth.js'
import { Code, parseRetryAfterSeconds } from './errors.js'
import { allDocuments } from './documents.js'
import {
  admittedMethods,
  profileMethods,
  scopeExceededMessage,
  scopeProfileList,
  servedByThisApi,
} from './scope.js'
import { CORPUS_PATH, loadCorpus } from './test/corpus.js'

/**
 * The TypeScript end of the SDK contract certification (nostrig-firt).
 *
 * The Go SDK is certified by comparing its duplicated constants against the
 * coordinator's, directly, in one process -- both ends are Go. This client
 * cannot be checked that way, so it is held to the same arrangement the browser
 * peer's thirteen semantic cores use: the Go package that owns the semantics
 * emits a frozen corpus, and this port reads THAT PATH -- never a copy -- and
 * must reproduce it.
 *
 * Everything below is a fact that, if this client got it wrong, would fail in a
 * way an integrator could not diagnose.
 */
describe('the certified SDK contract corpus', () => {
  const corpus = loadCorpus()

  it('is the corpus this port claims to read', () => {
    // Named explicitly so a failure says WHICH file was read. A port that had
    // silently started reading a copy would otherwise look identical here.
    expect(CORPUS_PATH).toContain('test/sdkcontract/testdata/v1/sdk-contract.json')
    expect(corpus.schema).toBe('manifest.sdk-contract-corpus.v1')
  })

  it('was generated from the contract this client was generated from', () => {
    // If these diverge, the corpus and contract.gen.ts came from different
    // builds and nothing below proves anything about the current contract.
    expect(CONTRACT_SCHEMA_ID).toBe(corpus.contract_schema_id)
    expect(CONTRACT_VERSION).toBe(corpus.contract_version)
    expect(METHOD_MANIFEST_VERSION).toBe(corpus.method_manifest_version)
  })

  it('publishes exactly this scope-profile vocabulary and method sets', () => {
    expect([...ALL_SCOPE_PROFILES]).toEqual(corpus.scope_profiles.map((entry) => entry.profile))
    for (const entry of corpus.scope_profiles) {
      expect(profileMethods(entry.profile as ScopeProfile)).toEqual([...entry.methods])
    }
  })

  it('renders a profile set exactly as the coordinator renders it', () => {
    // Every non-empty subset, so the rendering of a SET is checked rather than
    // only the single-profile case. A client joining with ", " instead of ","
    // would pass a one-profile test and fail every real one.
    expect(corpus.profile_sets.length).toBe(2 ** ALL_SCOPE_PROFILES.length - 1)
    for (const set of corpus.profile_sets) {
      expect(scopeProfileList(set.profiles as readonly ScopeProfile[])).toBe(set.rendered)
    }
  })

  it('computes the same admitted union the coordinator does', () => {
    for (const set of corpus.profile_sets) {
      const installation = {
        repository: `30617:${'a'.repeat(64)}:manifest`,
        profiles: set.profiles as readonly ScopeProfile[],
      }
      expect(admittedMethods(installation)).toEqual([...set.admitted])
    }
  })

  it('refuses in the coordinator’s exact words', () => {
    // The whole point of the duplication being CHECKED rather than trusted. A
    // client that explained the rule in its own words would eventually explain
    // it differently from the authority enforcing it.
    let compared = 0
    for (const set of corpus.profile_sets) {
      const installation = {
        repository: `30617:${'a'.repeat(64)}:manifest`,
        profiles: set.profiles as readonly ScopeProfile[],
      }
      const admitted = admittedMethods(installation)
      for (const refusal of set.refusals) {
        expect(scopeExceededMessage(set.profiles as readonly ScopeProfile[], refusal.method, admitted)).toBe(
          refusal.message,
        )
        compared += 1
      }
    }
    // A matrix that silently shrank to nothing would pass every assertion above.
    expect(compared).toBeGreaterThan(300)
  })

  it('uses the error codes the service actually emits', () => {
    for (const [name, code] of Object.entries(corpus.error_codes)) {
      expect(name).toBe(code)
    }
    const codes = new Set(Object.values(corpus.error_codes))
    for (const code of Object.values(Code)) {
      expect(codes).toContain(code)
    }
    expect(Object.values(Code).length).toBe(Object.keys(corpus.error_codes).length)
  })

  it('signs with the NIP-98 constants the verifier enforces', () => {
    expect(KIND_HTTP_AUTH).toBe(corpus.nip98.kind)
    expect(AUTHORIZATION_SCHEME).toBe(corpus.nip98.authorization_scheme)
    expect(GRANT_TAG_NAME).toBe(corpus.nip98.grant_tag_name)
    expect(MAX_AUTH_EVENT_AGE_SECONDS).toBe(corpus.nip98.max_event_age_seconds)
  })

  it('parses the retry hint out of the service’s exact rate-limit wording', () => {
    expect(corpus.rate_limit_messages.length).toBeGreaterThan(0)
    for (const limit of corpus.rate_limit_messages) {
      expect(parseRetryAfterSeconds(limit.message)).toBe(limit.seconds)
    }
  })

  it('agrees on which methods this API actually serves', () => {
    for (const entry of corpus.methods) {
      const info = METHOD_INFO[entry.method]
      expect(info, `the corpus names ${entry.method}, this client does not`).toBeDefined()
      expect(servedByThisApi(info!)).toBe(entry.served_by_this_api)
      expect([...info!.graphqlFields]).toEqual([...entry.graphql_fields])
      expect(info!.mutation).toBe(entry.mutation)
    }
    expect(Object.keys(METHOD_INFO).length).toBe(corpus.methods.length)
  })

  it('can reach every method every profile admits', () => {
    // The property nostrig-rvzz established, restated on this side: an app
    // installed with any v1 profile finds something to call.
    for (const entry of corpus.profile_reachability) {
      expect(entry.every_method_served, `profile ${entry.profile} has an unreachable method`).toBe(true)
    }
  })

  it('sends the documents the Go SDK sends, byte for byte', () => {
    // This is how this package inherits SDL validation without shipping a
    // GraphQL parser: the Go side parses each of these against the real
    // published schema, so identical bytes are proven-valid bytes.
    expect(Object.keys(allDocuments).sort()).toEqual(Object.keys(corpus.documents).sort())
    for (const [name, document] of Object.entries(corpus.documents)) {
      expect(allDocuments[name], `document ${name} differs from the certified copy`).toBe(document)
    }
  })
})
