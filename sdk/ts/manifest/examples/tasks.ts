/**
 * Command tasks demonstrates the task:read and task:write scope profiles.
 *
 * task:write deliberately excludes task/delete, task/purge and task/restore:
 * deletion is not "writing a task", and folding it in would mean every app that
 * files bugs could also destroy them. Profiles are also NOT hierarchical, so an
 * app that needs to read and write references both and a consent screen names
 * both.
 *
 *   node --experimental-strip-types examples/tasks.ts --repository <coord> --grant <event-id>
 */
import { Method } from '../src/index.js'
import { client, parse, report } from './hermetic.js'

export async function run(argv: readonly string[]): Promise<void> {
  const options = parse('tasks', argv)
  const api = client(options, 'task:read', 'task:write')

  await report('tasks (task/list)', () => api.tasks({ repository: options.repository, limit: 25 }))
  await report('search (task/search)', () => api.search({ repository: options.repository, text: 'crash' }))

  // A write is two steps and this is the first: the coordinator returns an
  // UNSIGNED event the caller signs with a key this package never sees.
  await report('prepare (task/create)', () =>
    api.prepareMutation(options.repository, Method.TaskCreate, { task_id: 'demo-1', title: 'filed by an integration' }),
  )

  // Deletion is outside task:write, so it refuses locally in the coordinator's
  // own wording, before a signature is spent.
  await report('prepare (task/delete)', () =>
    api.prepareMutation(options.repository, Method.TaskDelete, { task_id: 'demo-1' }),
  )
}
