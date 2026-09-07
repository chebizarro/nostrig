/**
 * Command projects demonstrates the project:read scope profile.
 *
 * project:read admits six methods: project/get, project/list, initiative/list,
 * project/health-list, project/rollup and roadmap/list. Until nostrig-rvzz this
 * API served only the first two.
 *
 * Note what the roadmap does with authority: an UNSCOPED roadmap asks about the
 * repository as a whole, so the coordinator requires repository-wide authority
 * for it, and a grant narrowed to one team answers a team-scoped one. Passing no
 * team may legitimately refuse.
 *
 *   node --experimental-strip-types examples/projects.ts --repository <coord> --grant <event-id>
 */
import { METHOD_INFO, Method, servedByThisApi } from '../src/index.js'
import { client, parse, report } from './hermetic.js'

export async function run(argv: readonly string[]): Promise<void> {
  const options = parse('projects', argv)
  const api = client(options, 'project:read')

  for (const method of [
    Method.ProjectList,
    Method.InitiativeList,
    Method.ProjectHealthList,
    Method.ProjectRollup,
    Method.RoadmapList,
  ]) {
    const info = METHOD_INFO[method]!
    console.log(`${method}: servedByThisApi=${servedByThisApi(info)} fields=${info.graphqlFields.join(',')}`)
  }

  const project = options.project === '' ? `${options.repository}:example` : options.project

  await report('projects (project/list)', () => api.projects({ repository: options.repository }))
  await report('initiatives (initiative/list)', () => api.initiatives({ repository: options.repository }))
  await report('roadmap (roadmap/list)', () => api.roadmap({ repository: options.repository }))
  await report('projectHealth (project/health-list)', () =>
    api.projectHealth({ repository: options.repository, project }),
  )
  await report('projectRollup (project/rollup)', () =>
    api.projectRollup({ repository: options.repository, project }),
  )

  // A write is outside the profile: it refuses locally, before a signature.
  await report('prepare (project/create)', () =>
    api.prepareMutation(options.repository, Method.ProjectCreate, { project_event: {} }),
  )
}
