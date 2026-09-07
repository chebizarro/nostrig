/**
 * Command notifications demonstrates the notification:read scope profile.
 *
 * notification:read admits inbox/list and notify-prefs/get, and this API serves
 * both. Until nostrig-rvzz it served NEITHER -- an app installed with this
 * profile authorized perfectly and found nothing to call.
 *
 * Both fields answer about the principal this client authenticates AS. The owner
 * is resolved by the coordinator from the grant chain, never sent as an
 * argument, so an installed app reads the inbox of the person who installed it
 * and nobody else's.
 *
 *   node --experimental-strip-types examples/notifications.ts --repository <coord> --grant <event-id>
 */
import { METHOD_INFO, Method, servedByThisApi } from '../src/index.js'
import { client, parse, report } from './hermetic.js'

export async function run(argv: readonly string[]): Promise<void> {
  const options = parse('notifications', argv)
  const api = client(options, 'notification:read')

  // Both methods the profile admits are reachable. The SDK says so from the
  // generated contract, without spending a signature to find out.
  for (const method of [Method.InboxList, Method.NotifyPrefsGet]) {
    const info = METHOD_INFO[method]!
    console.log(`${method}: servedByThisApi=${servedByThisApi(info)} fields=${info.graphqlFields.join(',')}`)
  }

  await report('notificationPreferences (notify-prefs/get)', () =>
    api.notificationPreferences({ repository: options.repository }),
  )
  await report('inbox (inbox/list)', () => api.inbox({ repository: options.repository, limit: 25 }))

  // A method outside the profile refuses for the OTHER reason, which is the
  // distinction this SDK keeps visible.
  await report('tasks (task/list)', () => api.tasks({ repository: options.repository }))
}
