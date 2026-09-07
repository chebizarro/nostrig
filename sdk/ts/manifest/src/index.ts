/**
 * The reference TypeScript client for the Manifest Collaboration API v1.
 *
 * # Audience
 *
 * NON-BROWSER NODE INTEGRATIONS ONLY.
 *
 * The Manifest web client does not use this package and must never use it. It is
 * a certified Nostr peer: it reads relays and signs events directly, and every
 * capability this API exposes is reachable there without a server. A browser
 * bundle depending on this package would be a second, weaker path to data the
 * peer already has, and would violate the Nostr-first directive.
 *
 * # Authority
 *
 * The coordinator is the ONLY authority. This package performs client-side scope
 * validation as a fast-fail convenience -- so a call that cannot succeed fails
 * before it costs a signature and a round trip -- and that check is advisory in
 * exactly one direction: it can refuse a call the coordinator would also refuse,
 * and it can never admit one the coordinator would not.
 *
 * # Publication
 *
 * This package depends on nothing at runtime. Not a Nostr library, not an HTTP
 * client: signing is a caller-supplied function and the transport is the
 * platform's own fetch. Its entire knowledge of the wire contract is generated
 * from the published artifacts under docs/api/v1 into `contract.gen.ts`, so it
 * can be published as its own npm package without moving a file.
 */

export {
  ALL_SCOPE_PROFILES,
  CONTRACT_SCHEMA_ID,
  CONTRACT_VERSION,
  METHOD_INFO,
  METHOD_MANIFEST_VERSION,
  Method,
  SCOPE_PROFILE_METHODS,
  type MethodInfo,
  type MethodName,
  type ScopeProfile,
} from './contract.gen.js'

export {
  AUTHORIZATION_SCHEME,
  GRANT_TAG_NAME,
  KIND_HTTP_AUTH,
  MAX_AUTH_EVENT_AGE_SECONDS,
  authorizationHeader,
  validateCredential,
  validateSignedShape,
  type Credential,
  type SignedEvent,
  type Signer,
  type UnsignedEvent,
} from './auth.js'

export {
  ApiError,
  Code,
  RateLimitError,
  ScopeError,
  UnservedMethodError,
  parseRetryAfterSeconds,
  type ErrorCode,
} from './errors.js'

export {
  admittedMethods,
  checkMethod,
  isScopeProfile,
  methodInfo,
  profileMethods,
  scopeExceededMessage,
  scopeProfileList,
  scopeProfileNames,
  servedByThisApi,
  validateInstallation,
  type Installation,
} from './scope.js'

export { allDocuments, documents } from './documents.js'

export {
  Client,
  DEFAULT_MAX_RESPONSE_BYTES,
  type ClientConfig,
  type GraphQLRequest,
  type GraphQLResponse,
} from './client.js'
