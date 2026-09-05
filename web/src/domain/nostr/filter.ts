import { encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import { WireError, type JsonObject } from '../wire/types'

/**
 * A NIP-01 filter and its stable identity.
 *
 * The digest is not a convenience. It *is* the cursor and coverage identity: a
 * relay's resumption high-water mark, its EOSE, and its open gaps are all
 * recorded against it. So the digest has to be permutation-stable (the same
 * question asked in a different order is the same question) and it has to be
 * byte-identical to the Go indexer's, or the two would disagree about which
 * question a piece of evidence answers.
 */

export interface QueryBounds {
  readonly since?: number
  readonly until?: number
  readonly limit?: number
}

export interface Filter {
  readonly ids?: readonly string[]
  readonly kinds?: readonly number[]
  readonly authors?: readonly string[]
  readonly tags?: Readonly<Record<string, readonly string[]>>
  readonly since?: number
  readonly until?: number
  readonly limit?: number
  readonly search?: string
}

export type RelayStream = 'operations' | 'checkpoints' | 'entities' | 'private_notifications' | 'presence'

const RELAY_STREAMS: readonly RelayStream[] = [
  'operations',
  'checkpoints',
  'entities',
  'private_notifications',
  'presence',
]

export interface FilterSet {
  readonly stream: RelayStream
  readonly filters: readonly Filter[]
  readonly digest: string
}

function sortedUnique(values: readonly string[] | undefined): string[] {
  if (values === undefined || values.length === 0) {
    return []
  }
  return [...new Set(values)].sort((left, right) => (left === right ? 0 : left < right ? -1 : 1))
}

/** The canonical body the Go indexer hashes, field for field. */
function canonicalFilterJson(filter: Filter): string {
  const tagNames = Object.keys(filter.tags ?? {}).sort((left, right) =>
    left === right ? 0 : left < right ? -1 : 1,
  )
  const body: JsonObject = {
    ids: sortedUnique(filter.ids),
    kinds: [...(filter.kinds ?? [])].sort((left, right) => left - right),
    authors: sortedUnique(filter.authors),
    tags: tagNames.map((name) => ({
      name,
      values: sortedUnique(filter.tags?.[name]),
    })),
    since: filter.since === undefined || filter.since === 0 ? undefined : filter.since,
    until: filter.until === undefined || filter.until === 0 ? undefined : filter.until,
    limit: filter.limit === undefined || filter.limit === 0 ? undefined : filter.limit,
    search: filter.search === undefined || filter.search === '' ? undefined : filter.search,
  }
  return encodeGoJson(body)
}

export function newFilterSet(stream: RelayStream, filters: readonly Filter[]): FilterSet {
  if (!RELAY_STREAMS.includes(stream)) {
    throw new WireError('stream', `unsupported relay stream ${JSON.stringify(stream)}`)
  }
  const encoded = filters
    .map((filter) => canonicalFilterJson(filter))
    .sort((left, right) => (left === right ? 0 : left < right ? -1 : 1))
  const body = `{"stream":${JSON.stringify(stream)},"filters":[${encoded.join(',')}]}`
  return { stream, filters: filters.map(cloneFilter), digest: sha256HexOfString(body) }
}

function cloneFilter(filter: Filter): Filter {
  const tags: Record<string, readonly string[]> = {}
  for (const [name, values] of Object.entries(filter.tags ?? {})) {
    tags[name] = [...values]
  }
  const clone: {
    ids?: readonly string[]
    kinds?: readonly number[]
    authors?: readonly string[]
    tags?: Record<string, readonly string[]>
    since?: number
    until?: number
    limit?: number
    search?: string
  } = {}
  if (filter.ids !== undefined) clone.ids = [...filter.ids]
  if (filter.kinds !== undefined) clone.kinds = [...filter.kinds]
  if (filter.authors !== undefined) clone.authors = [...filter.authors]
  if (Object.keys(tags).length !== 0) clone.tags = tags
  if (filter.since !== undefined) clone.since = filter.since
  if (filter.until !== undefined) clone.until = filter.until
  if (filter.limit !== undefined) clone.limit = filter.limit
  if (filter.search !== undefined) clone.search = filter.search
  return clone
}

export function applyBounds(filter: Filter, bounds: QueryBounds): Filter {
  const next: Record<string, unknown> = { ...filter }
  if (bounds.since !== undefined) next['since'] = bounds.since
  if (bounds.until !== undefined) next['until'] = bounds.until
  if (bounds.limit !== undefined && bounds.limit > 0) next['limit'] = bounds.limit
  return next as Filter
}

export function isUnboundedFilterSet(set: FilterSet): boolean {
  return set.filters.every(
    (filter) =>
      (filter.since === undefined || filter.since === 0) &&
      filter.until === undefined &&
      (filter.limit === undefined || filter.limit === 0),
  )
}

/** The REQ payload a relay actually receives. Omitted fields are absent. */
export function filterToWire(filter: Filter): Record<string, unknown> {
  const wire: Record<string, unknown> = {}
  if (filter.ids !== undefined && filter.ids.length !== 0) wire['ids'] = [...filter.ids]
  if (filter.kinds !== undefined && filter.kinds.length !== 0) wire['kinds'] = [...filter.kinds]
  if (filter.authors !== undefined && filter.authors.length !== 0) wire['authors'] = [...filter.authors]
  for (const [name, values] of Object.entries(filter.tags ?? {})) {
    if (values.length !== 0) {
      wire[`#${name}`] = [...values]
    }
  }
  if (filter.since !== undefined) wire['since'] = filter.since
  if (filter.until !== undefined) wire['until'] = filter.until
  if (filter.limit !== undefined) wire['limit'] = filter.limit
  if (filter.search !== undefined) wire['search'] = filter.search
  return wire
}
