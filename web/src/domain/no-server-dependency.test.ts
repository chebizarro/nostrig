import { readFileSync, readdirSync, statSync } from 'node:fs'
import { dirname, join, resolve, sep } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'

/**
 * The Nostr-first directive, enforced in source rather than asserted in prose.
 *
 * This app is a relay-only peer. If it could reach the GraphQL API, the CLI, a
 * daemon, or a localhost origin, then "works without a backend" would be a
 * deployment accident rather than a property, and the first outage would prove
 * it. So the ban is a test: any HTTP client, API path, or loopback origin in
 * application source fails the build.
 */
const webRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..')
const sourceRoot = join(webRoot, 'src')

function sourceFiles(directory: string): string[] {
  const found: string[] = []
  for (const entry of readdirSync(directory)) {
    const path = join(directory, entry)
    if (statSync(path).isDirectory()) {
      found.push(...sourceFiles(path))
      continue
    }
    if (/\.(ts|tsx)$/.test(entry)) {
      found.push(path)
    }
  }
  return found
}

interface Rule {
  readonly pattern: RegExp
  readonly why: string
  /**
   * Refusing an HTTP origin requires naming one, so the origin literal is
   * banned from application source but permitted in the tests that prove it is
   * refused. Every other rule applies everywhere: no test needs to call `fetch`
   * or reach a loopback port either.
   */
  readonly applicationSourceOnly?: boolean
}

const forbidden: readonly Rule[] = [
  { pattern: /\bfetch\s*\(/, why: 'an HTTP client would let a view answer from a backend' },
  { pattern: /XMLHttpRequest/, why: 'an HTTP client would let a view answer from a backend' },
  { pattern: /EventSource/, why: 'server-sent events are an API transport, not a relay one' },
  { pattern: /localhost|127\.0\.0\.1/, why: 'a loopback origin is a hidden local daemon dependency' },
  { pattern: /\/graphql/, why: 'the GraphQL integration API is not a foundation dependency' },
  { pattern: /\bhttps?:\/\//, why: 'an HTTP origin is not a relay', applicationSourceOnly: true },
]

function isTestFile(path: string): boolean {
  return /\.test\.tsx?$/.test(path) || path.includes(`${sep}test${sep}`)
}

// NOTE (nostrig-k6d): `tasktemplate` joins this list because its recurrence
// evaluator resolves civil time. Purity is the property that makes a derived
// occurrence key a shared identity, so "the DST logic never reads the ambient
// clock or zone" is enforced here rather than asserted in a comment.
const semanticRoots = ['protocol', 'taskmodel', 'materializer', 'savedview', 'tasktemplate', 'entities']
  .map((name) => join(sourceRoot, 'domain', name))
  .filter((path) => {
    try {
      return statSync(path).isDirectory()
    } catch {
      return false
    }
  })

const impureSemanticRule = /\b(?:window|navigator)\.|\bdocument\.(?:body|head|querySelector|getElementById|createElement|addEventListener|removeEventListener)|\b(?:localStorage|sessionStorage|indexedDB)\b|\b(?:fetch|WebSocket|XMLHttpRequest)\s*\(|\b(?:Date\.now|Math\.random|performance\.now)\s*\(|\bcrypto\.(?:randomUUID|getRandomValues)|from\s+['"]node:/

describe('the semantic fold substrate is pure and deterministic', () => {
  const files = semanticRoots.flatMap(sourceFiles).filter((path) => !isTestFile(path))

  it('finds semantic source to check', () => {
    expect(files.length).toBeGreaterThan(5)
  })

  it.each(files)('%s uses no browser, storage, clock, randomness, or Node API', (path) => {
    expect(impureSemanticRule.exec(readFileSync(path, 'utf8')), path).toBeNull()
  })
})

describe('the web foundation has no backend, API, CLI, or daemon dependency', () => {
  const files = sourceFiles(sourceRoot).filter((path) => !path.endsWith('no-server-dependency.test.ts'))

  it('finds application source to check', () => {
    expect(files.length).toBeGreaterThan(5)
  })

  it.each(files)('%s reaches only relays', (path) => {
    const text = readFileSync(path, 'utf8')
    for (const rule of forbidden) {
      if (rule.applicationSourceOnly === true && isTestFile(path)) {
        continue
      }
      const match = rule.pattern.exec(text)
      const relayPolicyException = rule.why.includes('loopback') && (isTestFile(path) || path.endsWith(`${sep}relay${sep}relays.ts`))
      const blossomTransport =
        (rule.why.includes('HTTP client') || rule.why.includes('HTTP origin')) &&
        path.includes(`${sep}blossom${sep}transport.ts`)
      expect(relayPolicyException || blossomTransport || match === null || match[0] === undefined ? null : `${match[0]}: ${rule.why}`).toBeNull()
    }
  })

  it('covers every realtime production module with the relay-only ban', () => {
    const realtime = [
      'app/presence-client.ts', 'app/pending-intents.ts', 'app/tab-coordinator.ts',
      'domain/protocol/presence.ts', 'domain/relay/presence-registry.ts', 'domain/relay/pool.ts',
      'worker/core.ts', 'worker/semantic.worker.ts',
      'ui/task/task-presence.tsx', 'ui/pending-intent.tsx', 'ui/board/board-column.tsx',
    ].map((path) => join(sourceRoot, path))
    expect(realtime.every((path) => files.includes(path))).toBe(true)
    for (const path of realtime) {
      const text = readFileSync(path, 'utf8')
      for (const rule of forbidden) expect(rule.pattern.exec(text), path).toBeNull()
    }
  })

  it('bans an HTTP origin outright in application source', () => {
    const applicationSource = files.filter((path) => !isTestFile(path))
    expect(applicationSource.length).toBeGreaterThan(5)
    for (const path of applicationSource) {
      expect(/\bhttps?:\/\//.exec(readFileSync(path, 'utf8')), path).toBeNull()
    }
  })

  it('keeps Preact modules behind worker and window facades', () => {
    const preactModules = sourceFiles(sourceRoot).filter((path) => path.endsWith('.tsx') && !isTestFile(path))
    const implementationImport = /^import(?!\s+type\b)[^\n]+from\s+['"][^'"]*\/domain\/(?:relay|store|materializer|protocol|auth\/signer)(?:\/|['"])/gm
    expect(preactModules.length).toBeGreaterThan(5)
    for (const path of preactModules) {
      expect(implementationImport.exec(readFileSync(path, 'utf8')), path).toBeNull()
      implementationImport.lastIndex = 0
    }
  })

  it('keeps service-worker runtime caching empty', () => {
    const config = readFileSync(join(webRoot, 'vite.config.ts'), 'utf8')
    expect(config).toMatch(/runtimeCaching:\s*\[\]/)
  })

  it('forbids production loopback origins in configuration modules', () => {
    for (const name of ['vite.config.ts']) {
      expect(/https?:\/\/(?:localhost|127\.0\.0\.1)/.exec(readFileSync(join(webRoot, name), 'utf8')), name).toBeNull()
    }
  })

  it('declares no HTTP client dependency', () => {
    const manifest = JSON.parse(readFileSync(join(webRoot, 'package.json'), 'utf8')) as {
      dependencies: Record<string, string>
    }
    const banned = ['axios', 'graphql', '@apollo/client', 'urql', 'superagent', 'ky', 'node-fetch']
    for (const name of banned) {
      expect(Object.keys(manifest.dependencies)).not.toContain(name)
    }
  })
})
