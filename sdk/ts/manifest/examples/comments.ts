/**
 * Command comments demonstrates the comment:write scope profile.
 *
 * comment:write admits exactly two methods -- adding a comment and adding a note
 * -- and admits nothing that edits or deletes one. Adding a comment is speech;
 * rewriting or removing another's is moderation, and no v1 profile grants it.
 *
 *   node --experimental-strip-types examples/comments.ts --repository <coord> --grant <event-id> --task <task-id>
 */
import { Method } from '../src/index.js'
import { client, parse, report } from './hermetic.js'

export async function run(argv: readonly string[]): Promise<void> {
  const options = parse('comments', argv)
  const api = client(options, 'comment:write')

  await report('prepare (task/comment-add)', () =>
    api.prepareMutation(options.repository, Method.TaskCommentAdd, {
      task_id: options.task,
      body: 'noted by an integration',
    }),
  )

  // Moderation is outside the profile, and reading is a different profile:
  // both refuse locally, with the coordinator's own wording.
  await report('prepare (task/comment-edit)', () =>
    api.prepareMutation(options.repository, Method.TaskCommentEdit, { task_id: options.task }),
  )
  await report('comments (task/get)', () =>
    api.comments({ repository: options.repository, task: options.task }),
  )
}
