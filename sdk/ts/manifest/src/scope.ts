/**
 * Client-side scope validation.
 *
 * THE COORDINATOR IS THE ONLY AUTHORITY. This check exists so a call that
 * cannot possibly succeed fails before it costs a signature and a round trip,
 * and it is deliberately one-directional: it refuses exactly what the
 * coordinator refuses, and it never admits anything. A local "yes" is not a
 * decision -- it is the absence of an obvious no.
 *
 * The wording is the coordinator's, not a paraphrase. A client that explained
 * the rule in its own words would eventually explain it differently from the
 * authority enforcing it, and an integrator would be debugging two rules
 * instead of one.
 */

import {
  ALL_SCOPE_PROFILES,
  METHOD_INFO,
  SCOPE_PROFILE_METHODS,
  type MethodInfo,
  type ScopeProfile,
} from './contract.gen.js'
import { ScopeError, UnservedMethodError } from './errors.js'

/**
 * The coordinator's exact refusal wording for a method an installation's scope
 * profiles do not admit.
 *
 * It is reproduced here rather than imported because this SDK must stay
 * publishable on its own -- there is no way for an npm package to import a Go
 * constant. The duplication is CHECKED rather than trusted: the certified SDK
 * contract corpus carries this message for every non-empty profile subset over
 * a matrix of methods, generated from the coordinator, and
 * `contract-corpus.test.ts` holds this function to it.
 */
export function scopeExceededMessage(
  profiles: readonly ScopeProfile[],
  method: string,
  admitted: readonly string[],
): string {
  return `installed app scope profiles ${scopeProfileList(profiles)} do not admit ${method}; they admit ${admitted.join(', ')}`
}

/** Renders a profile set the way the coordinator renders it. */
export function scopeProfileList(profiles: readonly ScopeProfile[]): string {
  return profiles.join(',')
}

/** Reports whether a profile is in the closed v1 vocabulary. */
export function isScopeProfile(value: string): value is ScopeProfile {
  return (ALL_SCOPE_PROFILES as readonly string[]).includes(value)
}

/** The complete sorted vocabulary, as strings. */
export function scopeProfileNames(): readonly string[] {
  return [...ALL_SCOPE_PROFILES].sort()
}

/**
 * The exact sorted method set one profile admits. The returned array is a copy:
 * a caller that mutated it would change what every later validation means.
 */
export function profileMethods(profile: ScopeProfile): readonly string[] | undefined {
  const methods = SCOPE_PROFILE_METHODS[profile]
  return methods === undefined ? undefined : [...methods]
}

/** Looks one method up in the published contract. */
export function methodInfo(name: string): MethodInfo | undefined {
  return METHOD_INFO[name]
}

/**
 * Reports whether the v1 GraphQL surface offers any way to reach this method.
 *
 * The rule is derived from the published manifest and nothing else: a mutation
 * is reachable through prepareMutation/submitSignedMutation whatever its name,
 * and everything else is reachable only through a root Query field.
 *
 * The manifest's `read` flag is NOT the test. It means "in the coordinator's
 * projected read catalog", which is a different question: being answerable by
 * the coordinator and being reachable through this API are two separate facts,
 * and only the second decides whether sending a request is worth a signature.
 */
export function servedByThisApi(info: MethodInfo): boolean {
  return info.mutation !== '' || info.graphqlFields.length > 0
}

/**
 * The scope an installed app presents.
 *
 * It is what the client validates against, and it is deliberately the caller's
 * statement of what it believes it holds -- not a credential. The credential is
 * the signed grant on Nostr, and the coordinator resolves it on every request.
 */
export interface Installation {
  /** The repository the installation is anchored in. */
  readonly repository: string
  /**
   * The scope profiles the installation grant references. An empty set admits
   * nothing, which is the correct reading: an installation naming no profile
   * could describe no authority.
   */
  readonly profiles: readonly ScopeProfile[]
}

/** The sorted union of every profile's methods. */
export function admittedMethods(installation: Installation): readonly string[] {
  const seen = new Set<string>()
  for (const profile of installation.profiles) {
    const methods = SCOPE_PROFILE_METHODS[profile]
    if (methods === undefined) {
      throw new Error(`scope profile "${profile}" is not one of ${scopeProfileNames().join(', ')}`)
    }
    for (const method of methods) {
      seen.add(method)
    }
  }
  return [...seen].sort()
}

/**
 * Refuses an installation naming an unknown or empty profile set, before it is
 * ever used to decide anything.
 */
export function validateInstallation(installation: Installation): void {
  if (installation.repository.trim() === '') {
    throw new Error('an installation must name the repository it is anchored in')
  }
  if (installation.profiles.length === 0) {
    throw new Error(`an installation must reference at least one of ${scopeProfileNames().join(', ')}`)
  }
  for (const profile of installation.profiles) {
    if (!isScopeProfile(profile)) {
      throw new Error(`scope profile "${profile}" is not one of ${scopeProfileNames().join(', ')}`)
    }
  }
}

/**
 * The fast-fail check. Returns normally when the installation admits the method
 * AND this API exposes a way to reach it.
 *
 * The two failures are separate classes, because "your installation does not
 * allow this" and "this surface does not offer this" send an integrator to
 * different fixes.
 */
export function checkMethod(installation: Installation, method: string): void {
  validateInstallation(installation)
  const info = methodInfo(method)
  if (info === undefined) {
    throw new Error(`method "${method}" is not in the published v1 contract`)
  }
  const admitted = admittedMethods(installation)
  if (!admitted.includes(method)) {
    throw new ScopeError(
      scopeExceededMessage(installation.profiles, method, admitted),
      method,
      installation.profiles,
      admitted,
    )
  }
  if (!servedByThisApi(info)) {
    throw new UnservedMethodError(method)
  }
}
