/**
 * Retained kind-30910 entity revisions, recovered from the signed events the
 * browser holds.
 *
 * The projection store keeps only the revision in force now, which is the
 * right answer for a screen and the wrong one for a trend: reducing a roadmap
 * at a past instant needs the definition that was in force THEN, never
 * today's applied backwards. The raw events are retained, so the history is
 * recoverable, and these helpers are the only place that recovery happens.
 */
import { KIND_COLLABORATION_ENTITY } from '../protocol/coordinates'
import { replaceableCoordinate, supersedes, validateCollaborationEntityEvent } from '../protocol/validate'
import type { NostrEvent } from '../wire/nostr-event'
import type { JsonObject, JsonValue } from '../wire/types'

export interface EntityRevision {
  readonly coordinate: string
  readonly type: string
  readonly scope: string
  readonly id: string
  readonly eventId: string
  readonly createdAt: number
  readonly author: string
  readonly data: JsonObject
}

function parseObject(text: string): JsonObject | undefined {
  try {
    const value = JSON.parse(text) as JsonValue
    if (value === null || typeof value !== 'object' || Array.isArray(value)) return undefined
    return value as JsonObject
  } catch {
    return undefined
  }
}

/**
 * Every retained revision, grouped by coordinate and ordered by the same
 * (created_at, event_id) rule replaceable resolution uses.
 */
export function entityRevisions(events: readonly NostrEvent[]): Map<string, EntityRevision[]> {
  const byCoordinate = new Map<string, EntityRevision[]>()
  for (const event of events) {
    if (event.kind !== KIND_COLLABORATION_ENTITY) continue
    let entity
    try {
      entity = validateCollaborationEntityEvent(event)
    } catch {
      // A refused envelope is not a revision. It is not silently dropped
      // either: the derivation that reads these declares its own coverage.
      continue
    }
    const data = parseObject(entity.data)
    if (data === undefined) continue
    const coordinate = replaceableCoordinate(event)
    const revision: EntityRevision = {
      coordinate, type: entity.type, scope: entity.scope, id: entity.id,
      eventId: event.id, createdAt: event.created_at, author: event.pubkey, data,
    }
    const list = byCoordinate.get(coordinate)
    if (list === undefined) byCoordinate.set(coordinate, [revision])
    else list.push(revision)
  }
  for (const list of byCoordinate.values()) {
    // Order so replaceable resolution's winner sorts LAST: ascending created_at,
    // and on a created_at tie the LOWER event id wins, exactly as supersedes()
    // decides. revisionAt then reads the last revision before an instant and
    // gets the same one currentRevision would. The hand-rolled tie-break here
    // used to keep the HIGHEST id, disagreeing with supersedes() on ties
    // (nostrig-dkrb); supersedes() is now the codebase's one replaceable rule.
    list.sort((left, right) =>
      supersedes({ created_at: right.createdAt, id: right.eventId },
        { created_at: left.createdAt, id: left.eventId }) ? -1 : 1)
  }
  return byCoordinate
}

/** The revision in force now, by the browser's own replaceable rule. */
export function currentRevision(revisions: readonly EntityRevision[]): EntityRevision | undefined {
  let winner: EntityRevision | undefined
  for (const revision of revisions) {
    if (supersedes({ created_at: revision.createdAt, id: revision.eventId },
      winner === undefined ? undefined : { created_at: winner.createdAt, id: winner.eventId })) {
      winner = revision
    }
  }
  return winner
}

/**
 * The revision in force at an instant: the latest retained revision signed
 * strictly before it, or undefined when the entity did not yet exist.
 */
export function revisionAt(
  revisions: readonly EntityRevision[], at: number,
): EntityRevision | undefined {
  let cut: EntityRevision | undefined
  for (const revision of revisions) {
    if (revision.createdAt >= at) break
    cut = revision
  }
  return cut
}

export const entityText = (data: JsonObject, key: string): string =>
  typeof data[key] === 'string' ? data[key] as string : ''

export const entityNumber = (data: JsonObject, key: string): number | undefined =>
  typeof data[key] === 'number' ? data[key] as number : undefined

export const entityStrings = (data: JsonObject, key: string): string[] => {
  const value = data[key]
  return Array.isArray(value) && value.every((item) => typeof item === 'string') ? value as string[] : []
}
