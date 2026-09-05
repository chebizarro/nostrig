import { describe, expect, it } from 'vitest'
import { derivePresenceRecipients, type PresenceVisibilityEvidence } from './presence-authority'

const id = (digit: string) => digit.repeat(64)
const evidence = (principals: PresenceVisibilityEvidence['principals'], complete = true): PresenceVisibilityEvidence => ({ complete, principals })

describe('presence recipient authority', () => {
  it('derives unique sorted readable roots from complete signed evidence', () => {
    expect(derivePresenceRecipients(evidence([
      { rootPubkey: id('b'), readable: true, evidenceEventIds: [id('2')] },
      { rootPubkey: id('a'), readable: true, evidenceEventIds: [id('1')] },
      { rootPubkey: id('b'), readable: true, evidenceEventIds: [id('2')] },
      { rootPubkey: id('c'), readable: false, evidenceEventIds: [id('3')] },
    ]))).toEqual({ kind: 'accepted', recipients: [id('a'), id('b')], evidenceEventIds: [id('1'), id('2')] })
  })

  it('refuses incomplete evidence and removed members are omitted', () => {
    expect(derivePresenceRecipients(evidence([], false))).toEqual({ kind: 'refused', reason: 'incomplete-evidence' })
    expect(derivePresenceRecipients(evidence([
      { rootPubkey: id('a'), readable: true, evidenceEventIds: [id('1')] },
      { rootPubkey: id('b'), readable: false, evidenceEventIds: [id('2')] },
    ]))).toMatchObject({ kind: 'accepted', recipients: [id('a')] })
  })

  it('refuses overflow rather than truncating or broadcasting', () => {
    const principals = Array.from({ length: 33 }, (_, index) => ({
      rootPubkey: index.toString(16).padStart(64, '0'), readable: true, evidenceEventIds: [id('1')],
    }))
    expect(derivePresenceRecipients(evidence(principals))).toEqual({ kind: 'refused', reason: 'recipient-overflow' })
  })
})
