import { readFileSync } from 'node:fs'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

/**
 * The certified SDK contract corpus, read straight out of the Go package that
 * owns it.
 *
 * It is deliberately NOT copied into this package. A copy is a second source of
 * truth: it can drift, and the drift would be invisible on both sides. Reading
 * the original file means regenerating the corpus and forgetting to update this
 * client fails the TypeScript gate, which is the only arrangement in which
 * "certified against the coordinator" means anything.
 *
 * This is the ONE module in this package permitted to reach outside it, and the
 * exemption is named explicitly in the Go-side coupling rule
 * (TestTypeScriptSourcesImportNothingOutsideThePackage) so it stays a decision
 * rather than a hole. It is test-only: nothing under src/ that ships imports it.
 */
const repositoryRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..', '..', '..', '..')

export const CORPUS_PATH = join(repositoryRoot, 'test', 'sdkcontract', 'testdata', 'v1', 'sdk-contract.json')

export interface CorpusProfile {
  readonly profile: string
  readonly methods: readonly string[]
}

export interface CorpusRefusal {
  readonly method: string
  readonly message: string
}

export interface CorpusProfileSet {
  readonly profiles: readonly string[]
  readonly rendered: string
  readonly admitted: readonly string[]
  readonly refusals: readonly CorpusRefusal[]
}

export interface CorpusNip98 {
  readonly kind: number
  readonly authorization_scheme: string
  readonly grant_tag_name: string
  readonly max_event_age_seconds: number
}

export interface CorpusRateLimit {
  readonly seconds: number
  readonly message: string
}

export interface CorpusMethod {
  readonly method: string
  readonly mutation: string
  readonly graphql_fields: readonly string[]
  readonly scope_profiles: readonly string[]
  readonly served_by_this_api: boolean
}

export interface CorpusProfileReachability {
  readonly profile: string
  readonly every_method_served: boolean
}

export interface SdkContractCorpus {
  readonly schema: string
  readonly note: string
  readonly contract_version: string
  readonly contract_schema_id: string
  readonly method_manifest_version: string
  readonly scope_profiles: readonly CorpusProfile[]
  readonly profile_sets: readonly CorpusProfileSet[]
  readonly error_codes: Readonly<Record<string, string>>
  readonly nip98: CorpusNip98
  readonly rate_limit_messages: readonly CorpusRateLimit[]
  readonly methods: readonly CorpusMethod[]
  readonly profile_reachability: readonly CorpusProfileReachability[]
  readonly documents: Readonly<Record<string, string>>
}

const EXPECTED_SCHEMA = 'manifest.sdk-contract-corpus.v1'

export function loadCorpus(): SdkContractCorpus {
  let text: string
  try {
    text = readFileSync(CORPUS_PATH, 'utf8')
  } catch (cause) {
    throw new Error(
      `the certified SDK contract corpus is missing at ${CORPUS_PATH}. ` +
        `Generate it with \`make sdk-contract-corpus\`. Cause: ${String(cause)}`,
    )
  }
  const corpus = JSON.parse(text) as SdkContractCorpus
  if (corpus.schema !== EXPECTED_SCHEMA) {
    throw new Error(`the corpus declares schema "${corpus.schema}", this port reads "${EXPECTED_SCHEMA}"`)
  }
  return corpus
}
