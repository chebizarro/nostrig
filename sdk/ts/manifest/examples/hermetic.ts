import { createHash } from 'node:crypto'
import { createServer, type Server } from 'node:http'
import type { AddressInfo } from 'node:net'

import type { ScopeProfile } from '../src/contract.gen.js'
import { Client, type SignedEvent, type Signer, type UnsignedEvent } from '../src/index.js'

/**
 * The shared plumbing the example programs use.
 *
 * It exists so each example is the handful of lines that matter for its scope
 * profile rather than forty lines of argument parsing repeated four times -- and
 * so the tests run exactly the code the programs run, instead of a parallel copy
 * that could pass while the programs did not.
 */

export interface Options {
  readonly endpoint: string
  readonly repository: string
  readonly grant: string
  readonly task: string
  readonly project: string
}

/**
 * Reads the options from argv, falling back to the environment so an example
 * can run against a local harness with nothing but exports set.
 */
export function parse(name: string, argv: readonly string[]): Options {
  const flags = new Map<string, string>()
  for (let index = 0; index < argv.length; index += 2) {
    const flag = argv[index]
    const value = argv[index + 1]
    if (flag === undefined || value === undefined || !flag.startsWith('--')) {
      continue
    }
    flags.set(flag.slice(2), value)
  }
  const options: Options = {
    endpoint: flags.get('endpoint') ?? process.env['MANIFEST_API_URL'] ?? 'http://127.0.0.1:8090/graphql',
    repository: flags.get('repository') ?? process.env['MANIFEST_REPO_ADDR'] ?? '',
    grant: flags.get('grant') ?? process.env['MANIFEST_INSTALLATION_GRANT'] ?? '',
    task: flags.get('task') ?? '',
    project: flags.get('project') ?? '',
  }
  if (options.repository.trim() === '' || options.grant.trim() === '') {
    throw new Error(
      `${name}: --repository and --grant are required (or MANIFEST_REPO_ADDR and MANIFEST_INSTALLATION_GRANT)`,
    )
  }
  return options
}

/**
 * A signer that shapes a valid event and signs nothing.
 *
 * It is a PLACEHOLDER so an example runs against a hermetic server without
 * carrying a key. A real integration replaces exactly this function with its own
 * keystore, NIP-46 bunker, or hardware signer -- which is the entire reason
 * Signer is a function type and this package has no Nostr dependency.
 */
export function placeholderSigner(): Signer {
  return async (event: UnsignedEvent): Promise<SignedEvent> => ({
    id: createHash('sha256').update(JSON.stringify(event)).digest('hex'),
    pubkey: 'b'.repeat(64),
    kind: event.kind,
    created_at: event.created_at,
    tags: event.tags,
    content: event.content,
    sig: 'c'.repeat(128),
  })
}

export function client(options: Options, ...profiles: ScopeProfile[]): Client {
  return new Client({
    endpoint: options.endpoint,
    credential: {
      signer: placeholderSigner(),
      installationGrantEventId: options.grant,
      installation: { repository: options.repository, profiles },
    },
  })
}

/**
 * Prints one outcome the way an operator wants to read it, including the
 * refusals this SDK is built to make legible.
 *
 * An UnservedMethodError is RE-THROWN rather than printed, so every example
 * fails on one. No v1 profile method is unserved any more (nostrig-rvzz), so an
 * unserved one is a contract defect rather than a fact to report.
 */
export async function report(label: string, run: () => Promise<unknown>): Promise<void> {
  try {
    const result = await run()
    console.log(`${label}: ok ${compact(result)}`)
  } catch (error) {
    const name = error instanceof Error ? error.constructor.name : 'unknown'
    switch (name) {
      case 'ScopeError':
        // Refused locally, before anything was signed or sent.
        console.log(`${label}: refused before the wire: ${(error as Error).message}`)
        return
      case 'RateLimitError': {
        const typed = error as Error & { retryAfterSeconds: number }
        console.log(`${label}: ${typed.message} (retry after ${typed.retryAfterSeconds}s; this SDK does not retry for you)`)
        return
      }
      case 'ApiError':
        console.log(`${label}: the coordinator refused: ${(error as Error).message}`)
        return
      default:
        throw error
    }
  }
}

function compact(value: unknown): string {
  const text = JSON.stringify(value)
  if (text === undefined) return '(no data)'
  return text.length > 200 ? `${text.slice(0, 200)}...` : text
}

/**
 * A stand-in for manifest-api that answers with the shapes the real service
 * answers with.
 *
 * It performs no verification: this is a fixture for demonstrating the CLIENT,
 * and the service's own tests are where its verification is proven.
 */
export async function hermeticService(): Promise<{ url: string; close: () => Promise<void> }> {
  const server: Server = createServer((request, response) => {
    let body = ''
    request.on('data', (chunk) => {
      body += String(chunk)
    })
    request.on('end', () => {
      response.setHeader('Content-Type', 'application/json')
      if (request.headers.authorization === undefined) {
        response.statusCode = 401
        response.end('{"errors":[{"message":"an Authorization header is required","extensions":{"code":"UNAUTHENTICATED"}}]}')
        return
      }
      const query = String((JSON.parse(body) as { query?: string }).query ?? '')
      response.end(JSON.stringify({ data: answerFor(query) }))
    })
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const port = (server.address() as AddressInfo).port
  return {
    url: `http://127.0.0.1:${port}/graphql`,
    close: () => new Promise<void>((resolve) => server.close(() => resolve())),
  }
}

function answerFor(query: string): Record<string, unknown> {
  if (query.includes('prepareMutation')) {
    return { prepareMutation: { preparationToken: 'tok', unsignedEvent: { kind: 1900 }, method: 'm', expiresAt: 1 } }
  }
  if (query.includes('search(')) return { search: { nextCursor: '', hits: [] } }
  if (query.includes('comments(')) return { comments: { comments: [] } }
  if (query.includes('initiatives(')) return { initiatives: { projects: [] } }
  if (query.includes('projectHealth(')) return { projectHealth: { project: 'p', updates: [] } }
  if (query.includes('projectRollup(')) return { projectRollup: { rollup: { coordinate: 'p' } } }
  if (query.includes('roadmap(')) return { roadmap: { repository: 'r', entries: [] } }
  if (query.includes('notificationPreferences(')) {
    return { notificationPreferences: { owner: '', found: false, preferences: null } }
  }
  if (query.includes('inbox(')) return { inbox: { owner: '', evaluatedAt: 1, complete: true, entries: [] } }
  if (query.includes('projects(')) return { projects: { projects: [] } }
  return { tasks: { nextCursor: '', tasks: [] } }
}

/** The arguments an example needs to reach a hermetic service. */
export function exampleArgs(endpoint: string, ...extra: string[]): string[] {
  return [
    '--endpoint', endpoint,
    '--repository', `30617:${'a'.repeat(64)}:manifest`,
    '--grant', '3'.repeat(64),
    ...extra,
  ]
}
