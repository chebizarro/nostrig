import { describe, expect, it } from 'vitest'
import {
  DISPLAY_ALIAS_METADATA_KEY,
  displayAliasParent,
  lookupTask,
  normalizeBeadsPrefix,
  parseDisplayAlias,
  taskIdentity,
} from './display-alias'
import type { TaskStateV3 } from '../protocol/task-state'

function task(overrides: Partial<TaskStateV3>): TaskStateV3 {
  return {
    id: 'task-1',
    title: 'a task',
    status: 'open',
    status_category: 'unstarted',
    ...overrides,
  }
}

describe('beads prefix normalization', () => {
  it('lowercases, strips, collapses, and bounds the prefix', () => {
    expect(normalizeBeadsPrefix('My Repo!')).toBe('myrepo-')
    expect(normalizeBeadsPrefix('a--b')).toBe('a-b-')
    expect(normalizeBeadsPrefix('averylongrepositoryname')).toBe('averylo-')
    expect(normalizeBeadsPrefix('123')).toBe('r123-')
    expect(normalizeBeadsPrefix('!!!')).toBe('')
  })
})

describe('display alias parsing', () => {
  it('accepts a canonical root and nested ordinals', () => {
    const alias = parseDisplayAlias('team-a1b2c3d4.1.2')
    expect(alias?.root).toBe('team-a1b2c3d4')
    expect(alias?.prefix).toBe('team-')
    expect(alias?.ordinals).toEqual([1, 2])
    expect(displayAliasParent(alias!)).toBe('team-a1b2c3d4.1')
  })

  it('refuses a non-canonical ordinal spelling', () => {
    // Two spellings of one ordinal would be two names for one task.
    expect(parseDisplayAlias('team-a1b2c3d4.01')).toBeNull()
    expect(parseDisplayAlias('team-a1b2c3d4.0')).toBeNull()
    expect(parseDisplayAlias('team-a1b2c3d4.')).toBeNull()
  })

  it('refuses a malformed root', () => {
    expect(parseDisplayAlias('nodash')).toBeNull()
    expect(parseDisplayAlias('team-')).toBeNull()
    expect(parseDisplayAlias('team-ab')).toBeNull()
    expect(parseDisplayAlias('team-A1B2C3D4')).toBeNull()
    expect(parseDisplayAlias(' team-a1b2c3d4 ')).toBeNull()
  })

  it('bounds depth and total length', () => {
    const deep = `team-a1b2c3d4${'.1'.repeat(17)}`
    expect(parseDisplayAlias(deep)).toBeNull()
    expect(parseDisplayAlias(`team-${'a'.repeat(16)}${'.1'.repeat(16)}`)).not.toBeNull()
  })
})

describe('which name a view is allowed to show', () => {
  it('uses the coordinator-certified alias when the marker and the set agree', () => {
    const identity = taskIdentity(
      task({
        aliases: ['team-a1b2c3d4', 'legacy-import'],
        metadata: { [DISPLAY_ALIAS_METADATA_KEY]: 'team-a1b2c3d4' },
      }),
    )
    expect(identity.standing).toBe('certified')
    expect(identity.displayLabel).toBe('team-a1b2c3d4')
    expect(identity.canonicalId).toBe('task-1')
    expect(identity.otherAliases).toEqual(['legacy-import'])
  })

  it('refuses to certify a marker the aliases set does not contain', () => {
    // The marker and the set disagreeing is a contradiction; rendering the
    // marker would present a name the repository never assigned.
    const identity = taskIdentity(
      task({ aliases: ['team-a1b2c3d4'], metadata: { [DISPLAY_ALIAS_METADATA_KEY]: 'team-99999999' } }),
    )
    expect(identity.standing).toBe('provisional')
    expect(identity.certifiedAlias).toBeNull()
    expect(identity.displayLabel).toBe('team-a1b2c3d4')
  })

  it('marks a well-formed but uncertified alias provisional', () => {
    const identity = taskIdentity(task({ aliases: ['team-a1b2c3d4'] }))
    expect(identity.standing).toBe('provisional')
    expect(identity.certifiedAlias).toBeNull()
  })

  it('falls back to the canonical id when no alias is well formed', () => {
    const identity = taskIdentity(task({ aliases: ['not an alias'] }))
    expect(identity.displayLabel).toBe('task-1')
    expect(identity.standing).toBe('imported')
    expect(identity.otherAliases).toEqual(['not an alias'])
  })

  it('always exposes the canonical id, whatever it shows', () => {
    for (const state of [
      task({}),
      task({ aliases: ['team-a1b2c3d4'] }),
      task({ aliases: ['team-a1b2c3d4'], metadata: { [DISPLAY_ALIAS_METADATA_KEY]: 'team-a1b2c3d4' } }),
    ]) {
      expect(taskIdentity(state).canonicalId).toBe('task-1')
    }
  })
})

describe('lookup precedence', () => {
  const certified = {
    canonicalId: 'task-1',
    identity: taskIdentity(
      task({
        id: 'task-1',
        aliases: ['team-a1b2c3d4'],
        metadata: { [DISPLAY_ALIAS_METADATA_KEY]: 'team-a1b2c3d4' },
      }),
    ),
  }
  const generic = {
    canonicalId: 'task-2',
    identity: taskIdentity(task({ id: 'task-2', aliases: ['shared-import'] })),
  }
  const alsoGeneric = {
    canonicalId: 'task-3',
    identity: taskIdentity(task({ id: 'task-3', aliases: ['shared-import'] })),
  }

  it('prefers the canonical id above everything', () => {
    expect(lookupTask('task-1', [certified, generic])).toEqual({ kind: 'canonical', taskId: 'task-1' })
  })

  it('then the certified alias', () => {
    expect(lookupTask('team-a1b2c3d4', [certified, generic])).toEqual({
      kind: 'certified',
      taskId: 'task-1',
    })
  })

  it('then a unique generic alias', () => {
    expect(lookupTask('shared-import', [certified, generic])).toEqual({
      kind: 'generic',
      taskId: 'task-2',
    })
  })

  it('reports ambiguity rather than picking one', () => {
    expect(lookupTask('shared-import', [generic, alsoGeneric])).toEqual({
      kind: 'ambiguous',
      taskIds: ['task-2', 'task-3'],
    })
  })

  it('never resolves a name nothing carries', () => {
    expect(lookupTask('team-00000000', [certified, generic])).toEqual({ kind: 'unknown' })
  })
})
