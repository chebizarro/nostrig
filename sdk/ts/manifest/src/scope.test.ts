import { describe, expect, it } from 'vitest'

import { ALL_SCOPE_PROFILES, METHOD_INFO, Method, type ScopeProfile } from './contract.gen.js'
import { ScopeError, UnservedMethodError } from './errors.js'
import { admittedMethods, checkMethod, profileMethods, servedByThisApi, validateInstallation } from './scope.js'

const repository = `30617:${'a'.repeat(64)}:manifest`

describe('client-side scope validation', () => {
  it('admits exactly the methods a profile names, and nothing from another profile', () => {
    for (const profile of ALL_SCOPE_PROFILES) {
      const installation = { repository, profiles: [profile] }
      const admitted = admittedMethods(installation)
      expect(admitted).toEqual([...(profileMethods(profile) ?? [])])
      for (const other of ALL_SCOPE_PROFILES) {
        if (other === profile) continue
        for (const method of profileMethods(other) ?? []) {
          if (admitted.includes(method)) continue
          expect(() => checkMethod(installation, method)).toThrow(ScopeError)
        }
      }
    }
  })

  it('refuses an installation that decides nothing', () => {
    expect(() => validateInstallation({ repository: '', profiles: ['task:read'] })).toThrow()
    expect(() => validateInstallation({ repository, profiles: [] })).toThrow()
    expect(() =>
      validateInstallation({ repository, profiles: ['task:admin' as ScopeProfile] }),
    ).toThrow()
  })

  it('refuses a method the published contract does not describe', () => {
    expect(() => checkMethod({ repository, profiles: ['task:read'] }, 'task/teleport')).toThrow(
      /not in the published v1 contract/,
    )
  })

  it('keeps the two refusals apart', () => {
    // A scope refusal is not an unserved-method error, so an integrator
    // branching on one never silently catches the other: widening a profile
    // fixes the first and could never fix the second.
    const installation = { repository, profiles: ['notification:read' as ScopeProfile] }
    let caught: unknown
    try {
      checkMethod(installation, Method.TaskList)
    } catch (error) {
      caught = error
    }
    expect(caught).toBeInstanceOf(ScopeError)
    expect(caught).not.toBeInstanceOf(UnservedMethodError)

    const unserved = new UnservedMethodError(Method.InboxList)
    expect(unserved).toBeInstanceOf(UnservedMethodError)
    expect(unserved).not.toBeInstanceOf(ScopeError)
    expect(unserved.message).toContain(Method.InboxList)
  })

  it('can reach every method every v1 profile admits', () => {
    // The TypeScript half of the nostrig-rvzz property. A profile that gained a
    // method with no query field would fail here rather than shipping a client
    // that authorizes and finds nothing to call.
    const unreachable: Record<string, string[]> = {}
    for (const profile of ALL_SCOPE_PROFILES) {
      for (const method of profileMethods(profile) ?? []) {
        const info = METHOD_INFO[method]
        expect(info, `profile ${profile} names ${method}, the contract does not`).toBeDefined()
        if (!servedByThisApi(info!)) {
          ;(unreachable[profile] ??= []).push(method)
        }
      }
    }
    expect(unreachable).toEqual({})
  })

  it('does not leak the profile table', () => {
    const methods = profileMethods('task:read') as string[]
    methods[0] = 'task/purge'
    expect(profileMethods('task:read')?.[0]).not.toBe('task/purge')
  })
})
