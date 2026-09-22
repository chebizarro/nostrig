import { describe, expect, it } from 'vitest'
import { customerRevisionAtCut } from './customer-tier'
import type { EntityRevision } from './entities'

/**
 * A created_at tie between two replaceable revisions must resolve to the LOWER
 * event id, the rule `supersedes()` (validate.ts) implements and the Go indexer
 * now agrees with. This guards the analytics derivations against drifting back
 * to highest-id-wins, which is how they diverged from the rest of the codebase
 * (nostrig-dkrb).
 */
function revision(eventId: string, createdAt: number): EntityRevision {
  return {
    coordinate: '30910:owner:customer:repo:c1', type: 'customer', scope: 'repo', id: 'c1',
    eventId, createdAt, author: 'owner', data: {},
  }
}

describe('customerRevisionAtCut created_at tie resolution (nostrig-dkrb)', () => {
  it('resolves a created_at tie to the lowest event id, matching supersedes()', () => {
    expect(customerRevisionAtCut([revision('bbbb', 100), revision('aaaa', 100)], 200)?.eventId).toBe('aaaa')
    // Order of input must not matter: the resolution is a function of the tie rule.
    expect(customerRevisionAtCut([revision('aaaa', 100), revision('bbbb', 100)], 200)?.eventId).toBe('aaaa')
  })
  it('still prefers the newest created_at over an older tie group', () => {
    expect(customerRevisionAtCut([revision('aaaa', 100), revision('zzzz', 150)], 200)?.eventId).toBe('zzzz')
  })
})
