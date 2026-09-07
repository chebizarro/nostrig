/**
 * Typed refusals.
 *
 * Every failure this SDK can produce is one of these classes, and they are kept
 * apart on purpose: an integrator branching on "the installation does not allow
 * this" must never silently catch "this surface does not offer this", because
 * the two send them to different fixes.
 */

import type { ScopeProfile } from './contract.gen.js'

/**
 * Stable API error codes, as the published v1 contract states them. A client
 * matches on these rather than on message text.
 *
 * They are certified byte-for-byte against the coordinator's own constants by
 * the SDK contract corpus, so a code renamed on the service fails this package's
 * build rather than being discovered by a caller whose branch stopped firing.
 */
export const Code = {
  BadUserInput: 'BAD_USER_INPUT',
  NotFound: 'NOT_FOUND',
  Unauthenticated: 'UNAUTHENTICATED',
  Forbidden: 'FORBIDDEN',
  IncompleteAuthorization: 'INCOMPLETE_AUTHORIZATION',
  IncompleteEvidence: 'INCOMPLETE_EVIDENCE',
  StaleIndexSnapshot: 'STALE_INDEX_SNAPSHOT',
  IntegrityViolation: 'INTEGRITY_VIOLATION',
  QueryCostExceeded: 'QUERY_COST_EXCEEDED',
  RateLimited: 'RATE_LIMITED',
  Unavailable: 'UNAVAILABLE',
  Conflict: 'CONFLICT',
  Canceled: 'CANCELED',
  Internal: 'INTERNAL',
} as const

export type ErrorCode = (typeof Code)[keyof typeof Code]

/** One classified refusal from the service. */
export class ApiError extends Error {
  readonly code: string
  readonly remediation: string
  readonly path: readonly string[]

  constructor(code: string, message: string, remediation = '', path: readonly string[] = []) {
    super(code === '' ? message : `${code}: ${message}`)
    this.name = 'ApiError'
    this.code = code
    this.remediation = remediation
    this.path = path
    // The service's own wording, unprefixed, for a caller that wants to show it.
    this.detail = message
  }

  readonly detail: string
}

/**
 * A RATE_LIMITED refusal with its retry hint parsed out.
 *
 * This SDK deliberately does NOT retry automatically. Two reasons, both about
 * honesty:
 *
 *  - A silent retry hides latency. A call that took four seconds because it was
 *    refused and retried twice looks to the caller like a call that took four
 *    seconds, and the caller then tunes timeouts against a number that has
 *    nothing to do with the service.
 *  - A silent retry amplifies overload. A rate limit is the service saying it
 *    has less capacity than the caller wants; answering that by sending the same
 *    request again, from every client at once, is what turns a busy service into
 *    an unavailable one.
 *
 * The retry decision belongs to the caller, who alone knows whether this work is
 * worth waiting for. `retryAfterSeconds` is what the service said to wait.
 */
export class RateLimitError extends ApiError {
  readonly retryAfterSeconds: number

  constructor(code: string, message: string, remediation = '', path: readonly string[] = []) {
    super(code, message, remediation, path)
    this.name = 'RateLimitError'
    this.retryAfterSeconds = parseRetryAfterSeconds(message)
  }
}

/**
 * A client-side refusal: the requested method is not admitted by the
 * installation this client presents.
 *
 * It is raised BEFORE the request is sent. The message is byte-identical to the
 * coordinator's own refusal, so a caller reads one wording whether the refusal
 * came from here or from the wire -- and so this package cannot drift into
 * explaining the rule differently from the authority that enforces it.
 */
export class ScopeError extends Error {
  readonly method: string
  readonly profiles: readonly ScopeProfile[]
  readonly admitted: readonly string[]

  constructor(message: string, method: string, profiles: readonly ScopeProfile[], admitted: readonly string[]) {
    super(message)
    this.name = 'ScopeError'
    this.method = method
    this.profiles = profiles
    this.admitted = admitted
  }
}

/**
 * A method the installation admits and this API exposes no field for.
 *
 * Distinct from ScopeError on purpose: widening a scope profile would never fix
 * it. As of nostrig-rvzz no v1 profile can reach this state, and the SDK asserts
 * that; the class remains as the guard for the next profile that outruns the
 * surface.
 */
export class UnservedMethodError extends Error {
  readonly method: string

  constructor(method: string) {
    super(`method ${method} is admitted by this installation but the v1 GraphQL API exposes no field for it`)
    this.name = 'UnservedMethodError'
    this.method = method
  }
}

/**
 * Reads the retry hint out of the coordinator's exact rate-limit wording,
 * "rate-limited, retry after Ns".
 *
 * A message this client cannot parse yields zero rather than a guess: reporting
 * a made-up interval would be worse than reporting none. The wording is
 * certified against the service, so a reword fails the build rather than
 * silently turning every hint into zero.
 */
export function parseRetryAfterSeconds(message: string): number {
  const marker = 'retry after '
  const start = message.indexOf(marker)
  if (start < 0) {
    return 0
  }
  const rest = message.slice(start + marker.length)
  const end = rest.indexOf('s')
  if (end <= 0) {
    return 0
  }
  const digits = rest.slice(0, end)
  if (!/^[0-9]+$/.test(digits)) {
    return 0
  }
  return Number.parseInt(digits, 10)
}
