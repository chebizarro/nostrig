import { describe, expect, it } from 'vitest'
import { visibleIntakeRows, type IntakeQueueItem } from './intake-types'

const owner = 'a'.repeat(64), triager = 'b'.repeat(64), submitter = 'c'.repeat(64), stranger = 'd'.repeat(64)
const rows = [{ coordinate: 'request', title: 'Public relay request', submitter, currentRevision: '1'.repeat(64), fold: {} } as IntakeQueueItem]

describe('intake visibility is applied before counts', () => {
  it.each([
    ['owner', owner, [triager], 1],
    ['authorized triager', triager, [triager], 1],
    ['submitter', submitter, [triager], 1],
    ['removed member', triager, [], 0],
    ['stranger', stranger, [triager], 0],
  ] as const)('%s sees only permitted rows and therefore the permitted count', (_role, viewer, triagers, count) => {
    const visible = visibleIntakeRows(rows, viewer, owner, triagers)
    expect(visible).toHaveLength(count)
  })
  it('anonymous viewers see neither row nor existence count', () => expect(visibleIntakeRows(rows, null, owner, [triager])).toHaveLength(0))
})
