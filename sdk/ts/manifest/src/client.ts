/**
 * A thin, typed client for the frozen v1 contract.
 *
 * It is thin on purpose. Everything it knows about the wire is generated from
 * the published contract, and everything it does is one HTTP round trip that a
 * caller could have made by hand. It adds three things worth having: the
 * authorization header, the fast-fail scope check, and typed errors.
 *
 * # NOT a Manifest authority path
 *
 * This SDK is a CONVENIENCE WRAPPER FOR THIRD-PARTY INTEGRATIONS ONLY. It is
 * not, and must never become, a way to change Manifest state. Every mutation
 * flows through the coordinator as a caller-signed Nostr event. The mutation
 * flow here is two steps -- prepareMutation returns an UNSIGNED event, the
 * caller signs it with a key this package never sees, submitSignedMutation
 * forwards those exact bytes -- and there is no one-call write, because a
 * one-call write would mean something other than the caller authored the change.
 *
 * The Manifest web client does NOT use this SDK or this API. It is a first-class
 * Nostr peer that reads relays and signs events directly, per the Nostr-first
 * directive. This package exists for non-browser Node integrations.
 */

import { authorizationHeader, type Credential, validateCredential } from './auth.js'
import { CONTRACT_SCHEMA_ID, Method } from './contract.gen.js'
import { ApiError, Code, RateLimitError } from './errors.js'
import { allDocuments, documents, DOCUMENT_PREPARE_MUTATION, DOCUMENT_SUBMIT_SIGNED_MUTATION, documentCommentsRead } from './documents.js'
import { checkMethod, type Installation } from './scope.js'

/** Bounds a response this client will read. A server that answered without
 * bound could exhaust a client that trusted it. */
export const DEFAULT_MAX_RESPONSE_BYTES = 8 << 20

export interface ClientConfig {
  /**
   * The absolute URL of the GraphQL endpoint. It is used verbatim, both as the
   * request target and as the URL the authorization event commits to, so the
   * two can never disagree.
   */
  readonly endpoint: string
  readonly credential: Credential
  /** Optional. Supplying one is how a caller sets proxies and transport
   * limits; this package sets none of those. Defaults to global fetch. */
  readonly fetch?: typeof globalThis.fetch
  readonly maxResponseBytes?: number
  /** Injectable so a test can pin the instant an authorization event commits
   * to. Returns Unix seconds. */
  readonly now?: () => number
}

export interface GraphQLRequest {
  readonly query: string
  readonly variables?: Readonly<Record<string, unknown>>
  /**
   * The canonical registry method this document exercises. It is required, and
   * it is the caller's declaration rather than something this package infers
   * from the document: parsing GraphQL to guess a method would be a second,
   * weaker copy of the server's own field-to-method map.
   */
  readonly method: string
}

export interface GraphQLResponse {
  readonly data: unknown
  readonly errors?: readonly ResponseError[]
}

interface ResponseError {
  readonly message: string
  readonly path?: readonly unknown[]
  readonly extensions?: Readonly<Record<string, unknown>>
}

export class Client {
  readonly #endpoint: string
  readonly #credential: Credential
  readonly #fetch: typeof globalThis.fetch
  readonly #maxResponseBytes: number
  readonly #now: () => number

  constructor(config: ClientConfig) {
    const endpoint = config.endpoint.trim()
    if (endpoint === '') {
      throw new Error('an endpoint is required')
    }
    validateCredential(config.credential)
    this.#endpoint = endpoint
    this.#credential = config.credential
    this.#fetch = config.fetch ?? globalThis.fetch
    this.#maxResponseBytes = config.maxResponseBytes ?? DEFAULT_MAX_RESPONSE_BYTES
    this.#now = config.now ?? (() => Math.floor(Date.now() / 1000))
  }

  /** The published contract this client was generated against, so a mismatch
   * with a deployment is a fact somebody can see rather than a puzzle. */
  get contractSchemaId(): string {
    return CONTRACT_SCHEMA_ID
  }

  /** The scope this client validates against locally. */
  get installation(): Installation {
    return this.#credential.installation
  }

  /**
   * Runs one request: fast-fail scope check, sign, send, classify.
   *
   * The order matters. The scope check runs FIRST, before a signature is
   * produced and before a byte is sent, because a call the installation cannot
   * make is a call that should cost nothing.
   */
  async do(request: GraphQLRequest): Promise<GraphQLResponse> {
    if (request.method.trim() === '') {
      throw new Error('a request must declare the registry method it exercises')
    }
    checkMethod(this.#credential.installation, request.method)

    const body = JSON.stringify(
      request.variables === undefined
        ? { query: request.query }
        : { query: request.query, variables: request.variables },
    )
    const header = await authorizationHeader(this.#credential, 'POST', this.#endpoint, body, this.#now())

    const response = await this.#fetch(this.#endpoint, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: header },
      body,
    })
    const text = await readBounded(response, this.#maxResponseBytes)
    let decoded: GraphQLResponse
    try {
      decoded = JSON.parse(text) as GraphQLResponse
    } catch (cause) {
      throw new Error(`decode response (HTTP ${response.status}): ${String(cause)}`)
    }
    const classified = classify(decoded.errors)
    if (classified !== undefined) {
      throw classified
    }
    if (response.status >= 400 && (decoded.errors ?? []).length === 0) {
      throw new ApiError(Code.Internal, `the service returned HTTP ${response.status} with no classified error`)
    }
    return decoded
  }

  // --- Typed read helpers ---------------------------------------------------
  //
  // One helper per GraphQL field the v1 profiles can reach. Each names its own
  // registry method, so a caller cannot address a capability it did not intend.

  async tasks(input: { repository: string; limit?: number; cursor?: string; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.TaskList,
      query: documents[Method.TaskList] as string,
      variables: {
        repository: input.repository,
        limit: defaultLimit(input.limit),
        cursor: input.cursor ?? '',
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  async task(input: { repository: string; task: string; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.TaskGet,
      query: documents[Method.TaskGet] as string,
      variables: {
        repository: input.repository,
        task: input.task,
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  async search(input: { repository: string; text: string; limit?: number; cursor?: string; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.TaskSearch,
      query: documents[Method.TaskSearch] as string,
      variables: {
        repository: input.repository,
        text: input.text,
        limit: defaultLimit(input.limit),
        cursor: input.cursor ?? '',
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  /** Reads one task's comments. Method: task/get -- reading a task's comments
   * is reading the task, and the contract says so. */
  async comments(input: { repository: string; task: string; limit?: number; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.TaskGet,
      query: documentCommentsRead,
      variables: {
        repository: input.repository,
        task: input.task,
        limit: defaultLimit(input.limit),
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  async projects(input: { repository: string; limit?: number; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.ProjectList,
      query: documents[Method.ProjectList] as string,
      variables: {
        repository: input.repository,
        limit: defaultLimit(input.limit),
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  async initiatives(input: { repository: string; team?: string; limit?: number; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.InitiativeList,
      query: documents[Method.InitiativeList] as string,
      variables: {
        repository: input.repository,
        team: input.team ?? '',
        limit: defaultLimit(input.limit),
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  async projectHealth(input: { repository: string; project: string; limit?: number; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.ProjectHealthList,
      query: documents[Method.ProjectHealthList] as string,
      variables: {
        repository: input.repository,
        project: input.project,
        limit: defaultLimit(input.limit),
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  async projectRollup(input: { repository: string; project: string; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.ProjectRollup,
      query: documents[Method.ProjectRollup] as string,
      variables: {
        repository: input.repository,
        project: input.project,
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  /**
   * Lists a repository's projects in roadmap order.
   *
   * `team` is worth setting. An unscoped roadmap asks about the repository as a
   * whole, so the coordinator requires repository-wide authority for it; a team
   * grant answers a team-scoped one.
   */
  async roadmap(input: {
    repository: string
    team?: string
    includeRollup?: boolean
    limit?: number
    allowIncomplete?: boolean
  }) {
    return this.do({
      method: Method.RoadmapList,
      query: documents[Method.RoadmapList] as string,
      variables: {
        repository: input.repository,
        team: input.team ?? '',
        includeRollup: input.includeRollup ?? false,
        limit: defaultLimit(input.limit),
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  /**
   * Lists the authenticated principal's notifications.
   *
   * There is deliberately no owner option. The owner is the principal this
   * client authenticates as, resolved by the coordinator from the grant chain;
   * an option here could only name the same principal or be refused, and
   * offering it would suggest otherwise.
   */
  async inbox(input: { repository: string; afterCursor?: string; includeRead?: boolean; limit?: number; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.InboxList,
      query: documents[Method.InboxList] as string,
      variables: {
        repository: input.repository,
        afterCursor: input.afterCursor ?? '',
        includeRead: input.includeRead ?? false,
        limit: defaultLimit(input.limit),
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  async notificationPreferences(input: { repository: string; allowIncomplete?: boolean }) {
    return this.do({
      method: Method.NotifyPrefsGet,
      query: documents[Method.NotifyPrefsGet] as string,
      variables: {
        repository: input.repository,
        allowIncomplete: input.allowIncomplete ?? false,
      },
    })
  }

  // --- Mutation flow --------------------------------------------------------

  /**
   * Asks the coordinator for the unsigned event one write needs.
   *
   * The method is validated against the installation first, so a write outside
   * the installed profiles never reaches the wire.
   */
  async prepareMutation(repository: string, method: string, params: Readonly<Record<string, unknown>>) {
    return this.do({
      method,
      query: DOCUMENT_PREPARE_MUTATION,
      variables: { repository, method, params },
    })
  }

  /**
   * Forwards the caller's signed bytes unchanged.
   *
   * It declares the same method the preparation did, so the fast-fail check
   * binds the whole two-step flow rather than only its first half.
   */
  async submitSignedMutation(
    repository: string,
    method: string,
    preparationToken: string,
    signedEvent: unknown,
  ) {
    return this.do({
      method,
      query: DOCUMENT_SUBMIT_SIGNED_MUTATION,
      variables: { repository, preparationToken, signedEvent },
    })
  }
}

/**
 * Turns the first GraphQL error into a typed error.
 *
 * The first is used rather than a joined summary because the codes are what a
 * caller branches on, and a joined error has no single code. Every error is
 * still available on the response for a caller that wants them all.
 */
function classify(errors: readonly ResponseError[] | undefined): Error | undefined {
  if (errors === undefined || errors.length === 0) {
    return undefined
  }
  const first = errors[0] as ResponseError
  const code = typeof first.extensions?.['code'] === 'string' ? (first.extensions['code'] as string) : ''
  const remediation =
    typeof first.extensions?.['remediation'] === 'string' ? (first.extensions['remediation'] as string) : ''
  const path = (first.path ?? []).map((element) => String(element))
  if (code === Code.RateLimited) {
    return new RateLimitError(code, first.message, remediation, path)
  }
  return new ApiError(code, first.message, remediation, path)
}

async function readBounded(response: Response, maxBytes: number): Promise<string> {
  const text = await response.text()
  if (text.length > maxBytes) {
    throw new Error(`the service returned more than the ${maxBytes}-byte response ceiling`)
  }
  return text
}

function defaultLimit(limit: number | undefined): number {
  return limit === undefined || limit <= 0 ? 25 : limit
}

export { allDocuments }
