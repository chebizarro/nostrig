import { readFileSync, readdirSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { parseJsonPreservingNumbers } from '../domain/wire/canonical-json'
import type { JsonValue } from '../domain/wire/types'

/**
 * The corpora are read straight out of the Go packages that own them.
 *
 * They are deliberately not copied into `web/`. A copy is a second source of
 * truth: it can drift, and the drift would be invisible on both sides. Reading
 * the original files means regenerating a Go corpus and forgetting to update
 * the port fails the web build, which is the only arrangement in which
 * "certified against Go" means anything.
 */
const repositoryRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', '..')

export type CorpusPackage =
  | 'materializer'
  | 'savedview'
  | 'notification'
  | 'tasktemplate'
  | 'taskfabric'
  | 'developmentautomation'
  | 'protocol'

export interface CorpusFile {
  readonly name: string
  readonly path: string
  readonly text: string
  /** The file's own bytes, decoded with number literals preserved. */
  readonly value: JsonValue
}

export function corpusDirectory(pkg: CorpusPackage): string {
  return join(repositoryRoot, 'internal', pkg, 'testdata', 'v1')
}

export function loadCorpus(pkg: CorpusPackage): CorpusFile[] {
  const directory = corpusDirectory(pkg)
  const names = readdirSync(directory)
    .filter((name) => name.endsWith('.json'))
    .sort()
  if (names.length === 0) {
    throw new Error(`the ${pkg} corpus is empty at ${directory}`)
  }
  return names.map((name) => {
    const path = join(directory, name)
    const text = readFileSync(path, 'utf8')
    return { name, path, text, value: parseJsonPreservingNumbers(text) }
  })
}

/**
 * The exported mutation contract.
 *
 * Read from the Go package that owns it, for the same reason the vector corpora
 * are: a copy would drift, and the drift would be a browser signing commands
 * the coordinator refuses.
 */
export function loadMutationContract(): Record<string, unknown> {
  const path = join(corpusDirectory('taskfabric'), 'mutation-contract.json')
  return JSON.parse(readFileSync(path, 'utf8')) as Record<string, unknown>
}
