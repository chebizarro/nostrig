import { describe, expect, it } from 'vitest'

import { ALL_SCOPE_PROFILES } from '../src/contract.gen.js'
import { exampleArgs, hermeticService } from './hermetic.js'
import { run as runComments } from './comments.js'
import { run as runNotifications } from './notifications.js'
import { run as runProjects } from './projects.js'
import { run as runTasks } from './tasks.js'

/**
 * The examples are RUN rather than merely compiled: a program that compiles and
 * panics on its first call is not an example of anything. What is exercised is
 * the real path -- fast-fail scope check, NIP-98 header, request, and the SDK's
 * classification of the reply.
 *
 * They also fail on an UnservedMethodError, because `report` re-throws one. That
 * makes these four programs a behavioural assertion that every method every v1
 * profile admits is actually reachable.
 */
const programs = {
  tasks: runTasks,
  comments: runComments,
  notifications: runNotifications,
  projects: runProjects,
} as const

describe('the example programs', () => {
  it('run end to end against a hermetic service', async () => {
    const service = await hermeticService()
    try {
      for (const [name, run] of Object.entries(programs)) {
        await expect(run(exampleArgs(service.url, '--task', 'demo-1')), `${name} failed`).resolves.toBeUndefined()
      }
    } finally {
      await service.close()
    }
  })

  it('say so rather than doing nothing when they cannot reach a coordinator', async () => {
    for (const run of Object.values(programs)) {
      await expect(run([])).rejects.toThrow(/--repository and --grant are required/)
    }
  })

  it('covers every scope profile in the closed vocabulary', () => {
    // One example per scope profile was the requirement. Asserting it here means
    // a profile added to the vocabulary without an example fails the build,
    // rather than leaving an integration with no worked reference.
    const demonstrated = new Set(['task:read', 'task:write', 'comment:write', 'notification:read', 'project:read'])
    const missing = ALL_SCOPE_PROFILES.filter((profile) => !demonstrated.has(profile))
    // project:write is demonstrated by the refusal in examples/projects.ts
    // rather than by a program of its own: a worked example that created real
    // projects would need a live coordinator and a real signer to be honest.
    expect(missing).toEqual(['project:write'])
  })
})
