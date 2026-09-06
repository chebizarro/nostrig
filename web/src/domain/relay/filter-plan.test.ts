import { describe, expect, it } from 'vitest'
import {
  MAX_ENTITY_SCOPES_PER_FAMILY,
  checkpointFilters,
  entityQueryPlan,
  materializedOperationFilters,
  notificationGiftWrapFilters,
} from './filter-plan'
import { WireError } from '../wire/types'

/**
 * The filter digests are frozen against the Go indexer.
 *
 * These constants were produced by `internal/indexer` itself. They are checked
 * in rather than recomputed because the digest is a cursor and coverage
 * identity: if this client and the Go indexer disagreed about it, every piece of
 * resumption evidence either of them recorded would name a question the other
 * never asked, and the disagreement would surface as unexplained permanent
 * incompleteness rather than as a failing test.
 */
const REPOSITORY = `30617:${'a'.repeat(64)}:manifest/repo`
const ORGANIZATION =
  '30910:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb:org:30617%3Aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa%3Amanifest%2Frepo:acme'
const TEAM =
  '30910:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb:team:30910%3Abbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb%3Aorg%3A30617%253Aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa%253Amanifest%252Frepo%3Aacme:core'

const GO_DIGESTS = {
  operations: '0f67f2741aad890e1af916c57ce53471393516d1247359105376ad4d00f88e9f',
  operationsBounded: '5eb04ae080a337794026a52d59de0dfd72725c15d269311b3aea8ceeff1466c6',
  checkpoints: 'adcca9d74a29d260a83c015a08dbb17af4364a76674274824d47116d7e00db34',
  checkpointsBounded: 'ad4d0243b3d4f7d16a6351fb55731ab442fa050a5aad371016ef38cda597ad0e',
  giftwrap: '2b56c3280fbbf14f842e0eaed3fdfe9ac4dd3db24d322f2bfa7563b08a77b252',
  entityPlan: [
    // Regenerated with the customer-requests families (customer,
    // conversation-origins, sla-policy, routing-rules) added on both sides.
    '3915caa7e918ae7ba5a01521a8cf8eb49aa54eb5ac1300f75aedce6514af2ff4',
    'a47e8dd6057e76ae7cbe1caf181ced1bf099aff86a7f76bdfc27a01cdfe020d9',
    '93f4a444940478a482eb1453fe0de4f8f880ad02d8544b1284b7a639c350b224',
    '4e1baf463b629e9569e463adbe9d0789fb3efa4a436a84c82c7fc7c338a5abe0',
    'cf35ca1dd88125620a6213444097c79594b3884eeaec77edf5c8c6b22d93876d',
    '49556176d62e3404d0141498acdb978fd5f9751cba5efc9e680d029574c4abca',
    '883370dc640a9d18469b31e3cfd5c2353c7ec2ecf5a04313069caa39b77ba5ee',
  ],
} as const

describe('staged discovery plan', () => {
  it('reproduces the Go task/comment/gate operation filter identity', () => {
    const unbounded = materializedOperationFilters(REPOSITORY, {})
    expect(unbounded.digest).toBe(GO_DIGESTS.operations)
    expect(materializedOperationFilters(REPOSITORY, { since: 100, limit: 500 }).digest).toBe(
      GO_DIGESTS.operationsBounded,
    )
    expect(unbounded.stream).toBe('operations')
    expect(unbounded.filters).toHaveLength(3)
    expect(unbounded.filters.map((filter) => filter.tags?.['t']?.[0])).toEqual([
      'manifest:task', 'manifest:comment', 'manifest:gate',
    ])
    expect(unbounded.filters.every((filter) => filter.kinds?.[0] === 1900)).toBe(true)
    expect(unbounded.filters.every((filter) => filter.tags?.['a']?.[0] === REPOSITORY)).toBe(true)
    expect(unbounded.filters[1]?.tags?.['o']).toEqual(['comment/append'])
    expect(unbounded.filters[2]?.tags?.['o']).toEqual(['gate/respond'])
    expect(unbounded.filters[0]?.tags?.['o']).not.toContain('comment/append')
    expect(unbounded.filters[0]?.tags?.['o']).not.toContain('gate/respond')
  })

  it('reproduces the Go checkpoint filter identity', () => {
    expect(checkpointFilters(REPOSITORY, {}).digest).toBe(GO_DIGESTS.checkpoints)
    expect(checkpointFilters(REPOSITORY, { since: 100, limit: 500 }).digest).toBe(
      GO_DIGESTS.checkpointsBounded,
    )
  })

  it('reproduces the Go private gift-wrap filter identity', () => {
    expect(notificationGiftWrapFilters('c'.repeat(64), {}).digest).toBe(GO_DIGESTS.giftwrap)
  })

  it('preserves the complete Go entity query plan and its order while extending discovery', () => {
    const plan = entityQueryPlan(REPOSITORY, { organizations: [ORGANIZATION], teams: [TEAM] }, {})
    const digests = plan.map((set) => set.digest)
    expect(digests.filter((digest) => GO_DIGESTS.entityPlan.includes(digest as never))).toEqual(GO_DIGESTS.entityPlan)
  })

  it('discovers identity state without trusting a known author list', () => {
    const identity = entityQueryPlan(REPOSITORY, {}, {}).find((set) =>
      set.filters.some((filter) => filter.tags?.['t']?.includes('manifest:identity-binding')),
    )
    expect(identity?.filters).toHaveLength(1)
    expect(identity?.filters[0]?.authors).toBeUndefined()
    expect(identity?.filters[0]?.tags?.['a']).toEqual([REPOSITORY])
    expect(identity?.filters[0]?.tags?.['t']).toEqual(['manifest:identity-authority', 'manifest:identity-binding'])
  })

  it('asks a relay for the recipient and nothing else on the private stream', () => {
    const [filter] = notificationGiftWrapFilters('c'.repeat(64), {}).filters
    expect(Object.keys(filter?.tags ?? {})).toEqual(['p'])
    expect(filter?.authors).toBeUndefined()
  })

  it('never constrains outsider intake requests or decisions by known authors', () => {
    const filters = entityQueryPlan(REPOSITORY, {}, {}).flatMap((set) => set.filters)
      .filter((filter) => filter.tags?.['t']?.some((topic) => topic === 'manifest:intake' || topic === 'manifest:triage'))
    expect(filters).toHaveLength(2)
    for (const filter of filters) expect(filter.authors).toBeUndefined()
  })

  it('keeps each discovered scope its own filter set with its own identity', () => {
    const withoutScopes = entityQueryPlan(REPOSITORY, {}, {})
    const withTeam = entityQueryPlan(REPOSITORY, { teams: [TEAM] }, {})
    // Discovering a team must not change the identity of the rounds already
    // proven, or their resumption evidence would be discarded.
    expect(withTeam.slice(0, withoutScopes.length).map((set) => set.digest)).toEqual(
      withoutScopes.map((set) => set.digest),
    )
    expect(withTeam).toHaveLength(withoutScopes.length + 3)
    expect(withTeam.at(-1)?.filters[0]?.tags).toEqual({
      a: [TEAM], t: ['manifest:security'], o: ['security/delegate', 'security/grant', 'security/key-rotate', 'security/revoke'],
    })
  })

  it('is permutation- and duplicate-stable in its discovered scopes', () => {
    const once = entityQueryPlan(REPOSITORY, { teams: [TEAM] }, {})
    const twice = entityQueryPlan(REPOSITORY, { teams: [TEAM, ` ${TEAM} `, TEAM] }, {})
    expect(twice.map((set) => set.digest)).toEqual(once.map((set) => set.digest))
  })

  it('refuses an unparseable discovered scope rather than querying it', () => {
    expect(() => entityQueryPlan(REPOSITORY, { teams: ['30910:nope:team:x:y'] }, {})).toThrow(WireError)
    expect(() => entityQueryPlan(REPOSITORY, { organizations: [TEAM] }, {})).toThrow(WireError)
  })

  it('refuses rather than silently truncating too many discovered scopes', () => {
    const many = Array.from({ length: MAX_ENTITY_SCOPES_PER_FAMILY + 1 }, (_, index) =>
      TEAM.replace(/:core$/, `:core-${index}`),
    )
    expect(() => entityQueryPlan(REPOSITORY, { teams: many }, {})).toThrow(/exceed the 32/)
  })
})
