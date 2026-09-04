import { utf8Length } from '../protocol/coordinates'
import type { TaskStateV3 } from '../protocol/task-state'

/**
 * Canonical IDs and display aliases.
 *
 * The canonical task ID never changes. A display alias is a *presentation*
 * fact, and only the coordinator can make one final: it certifies an alias by
 * adding it to the task's `aliases` set and naming it in the reserved
 * `manifest.display_alias` metadata marker. Everything else -- an imported
 * alias, a provisional one an offline create invented -- is a useful lookup
 * value and nothing more.
 *
 * Presenting an uncertified alias as though it were final is the failure this
 * module exists to prevent: two people would refer to the same task by a name
 * only one of them can resolve, and neither would know.
 */

export const DISPLAY_ALIAS_METADATA_KEY = 'manifest.display_alias'
export const DISPLAY_ALIAS_MAX_DEPTH = 16
export const DISPLAY_ALIAS_MAX_LENGTH = 256
const BEADS_PREFIX_MAX_TOTAL = 8

/** The beads prefix normalization, byte for byte as the reference implements it. */
export function normalizeBeadsPrefix(raw: string): string {
  const trimmed = raw.trim().toLowerCase()
  if (trimmed.length === 0) {
    return ''
  }
  let built = ''
  let lastWasDash = false
  for (const char of trimmed) {
    const allowed = /[a-z0-9-]/.test(char)
    if (!allowed) {
      continue
    }
    if (char === '-') {
      if (lastWasDash) {
        continue
      }
      lastWasDash = true
      built += '-'
      continue
    }
    lastWasDash = false
    built += char
  }
  let core = built.replace(/^-+|-+$/g, '')
  if (core.length === 0) {
    return ''
  }
  if (!/^[a-z]/.test(core)) {
    core = `r${core}`.replace(/^-+|-+$/g, '')
    if (core.length === 0) {
      return ''
    }
  }
  const maxCore = BEADS_PREFIX_MAX_TOTAL - 1
  if (core.length > maxCore) {
    core = core.slice(0, maxCore).replace(/^-+|-+$/g, '')
    if (core.length === 0) {
      return ''
    }
  }
  if (!/^[a-z]/.test(core)) {
    core = `r${core}`
    if (core.length > maxCore) {
      core = core.slice(0, maxCore)
    }
    core = core.replace(/^-+|-+$/g, '')
    if (core.length === 0) {
      return ''
    }
  }
  return `${core}-`
}

export interface DisplayAlias {
  readonly value: string
  readonly root: string
  readonly prefix: string
  readonly suffix: string
  readonly ordinals: readonly number[]
}

export function parseDisplayAlias(value: string): DisplayAlias | null {
  if (value.length === 0 || value.trim() !== value || utf8Length(value) > DISPLAY_ALIAS_MAX_LENGTH) {
    return null
  }
  const parts = value.split('.')
  if (parts.length - 1 > DISPLAY_ALIAS_MAX_DEPTH) {
    return null
  }
  const root = parts[0] as string
  const dash = root.lastIndexOf('-')
  if (dash < 1 || dash === root.length - 1) {
    return null
  }
  const prefix = root.slice(0, dash + 1)
  const suffix = root.slice(dash + 1)
  if (normalizeBeadsPrefix(prefix) !== prefix || suffix.length < 4 || suffix.length > 16) {
    return null
  }
  if (!/^[a-z0-9]+$/.test(suffix)) {
    return null
  }
  const ordinals: number[] = []
  for (const part of parts.slice(1)) {
    // A leading zero would make two spellings of one ordinal, so the canonical
    // form is the only accepted one.
    if (part.length === 0 || part.startsWith('0') || !/^\d+$/.test(part)) {
      return null
    }
    const ordinal = Number(part)
    if (!Number.isSafeInteger(ordinal) || ordinal === 0) {
      return null
    }
    ordinals.push(ordinal)
  }
  return { value, root, prefix, suffix, ordinals }
}

/** The lexical parent of a nested alias. Never structural authority. */
export function displayAliasParent(alias: DisplayAlias): string | null {
  if (alias.ordinals.length === 0) {
    return null
  }
  return [alias.root, ...alias.ordinals.slice(0, -1).map(String)].join('.')
}

export type AliasStanding = 'certified' | 'provisional' | 'imported'

export interface TaskIdentity {
  /** Immutable, repository-scoped, and never derived from an alias. */
  readonly canonicalId: string
  /** The coordinator-certified alias, when there is one. */
  readonly certifiedAlias: string | null
  /** What a view should show as the primary label. */
  readonly displayLabel: string
  /** How much the primary label can be relied on. */
  readonly standing: AliasStanding
  /** Every other alias, sorted, for lookup and disclosure. */
  readonly otherAliases: readonly string[]
}

/**
 * Resolves what to show for one task.
 *
 * A certified alias is used only when the marker names it *and* the aliases set
 * contains it. That double condition is the Go materializer's own rule: an alias
 * named by the marker but absent from the set is a contradiction, and rendering
 * it would present a name the repository never actually assigned.
 */
export function taskIdentity(state: TaskStateV3): TaskIdentity {
  const canonicalId = state.id
  const aliases = [...(state.aliases ?? [])].sort()
  const marker = state.metadata?.[DISPLAY_ALIAS_METADATA_KEY]
  const certified =
    marker !== undefined &&
    marker.length !== 0 &&
    aliases.includes(marker) &&
    parseDisplayAlias(marker) !== null
      ? marker
      : null

  if (certified !== null) {
    return {
      canonicalId,
      certifiedAlias: certified,
      displayLabel: certified,
      standing: 'certified',
      otherAliases: aliases.filter((alias) => alias !== certified),
    }
  }

  // No certified alias. A well-formed alias may still be shown, but it is
  // labelled provisional so nobody quotes it as though the coordinator had
  // agreed to it; anything else falls back to the canonical ID, which is always
  // correct and always resolvable.
  const provisional = aliases.find((alias) => parseDisplayAlias(alias) !== null)
  if (provisional !== undefined) {
    return {
      canonicalId,
      certifiedAlias: null,
      displayLabel: provisional,
      standing: 'provisional',
      otherAliases: aliases.filter((alias) => alias !== provisional),
    }
  }
  if (aliases.length !== 0) {
    return {
      canonicalId,
      certifiedAlias: null,
      displayLabel: canonicalId,
      standing: 'imported',
      otherAliases: aliases,
    }
  }
  return {
    canonicalId,
    certifiedAlias: null,
    displayLabel: canonicalId,
    standing: 'certified',
    otherAliases: [],
  }
}

export type LookupResult =
  | { readonly kind: 'canonical'; readonly taskId: string }
  | { readonly kind: 'certified'; readonly taskId: string }
  | { readonly kind: 'generic'; readonly taskId: string }
  | { readonly kind: 'ambiguous'; readonly taskIds: readonly string[] }
  | { readonly kind: 'unknown' }

export interface LookupCandidate {
  readonly canonicalId: string
  readonly identity: TaskIdentity
}

/**
 * Lookup precedence: exact canonical ID, then exact certified alias, then one
 * unique generic alias. Several generic matches are ambiguous and are reported
 * as such rather than resolved by picking one -- and a generic alias never
 * overrides a certified alias belonging to another task.
 */
export function lookupTask(query: string, candidates: readonly LookupCandidate[]): LookupResult {
  const needle = query.trim()
  if (needle.length === 0) {
    return { kind: 'unknown' }
  }
  for (const candidate of candidates) {
    if (candidate.canonicalId === needle) {
      return { kind: 'canonical', taskId: candidate.canonicalId }
    }
  }
  for (const candidate of candidates) {
    if (candidate.identity.certifiedAlias === needle) {
      return { kind: 'certified', taskId: candidate.canonicalId }
    }
  }
  const generic = candidates.filter(
    (candidate) =>
      candidate.identity.otherAliases.includes(needle) ||
      (candidate.identity.certifiedAlias === null && candidate.identity.displayLabel === needle),
  )
  if (generic.length === 1) {
    return { kind: 'generic', taskId: (generic[0] as LookupCandidate).canonicalId }
  }
  if (generic.length > 1) {
    return { kind: 'ambiguous', taskIds: generic.map((candidate) => candidate.canonicalId).sort() }
  }
  return { kind: 'unknown' }
}
