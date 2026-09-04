import {
  ENTITY_BOOTSTRAP_ROUNDS,
  checkpointFilters,
  entityQueryPlan,
  materializedOperationFilters,
  notificationGiftWrapFilters,
  type EntityScopes,
} from '../relay/filter-plan'
import type { QueryBounds } from '../nostr/filter'
import type { ManifestDatabase } from '../store/schema'
import type { IngestSession, RoundResult } from './pipeline'

/**
 * The bootstrap.
 *
 * A fresh browser knows one thing: its repository coordinate. Everything else
 * -- which organizations exist, which teams, which team-scoped views, cycles,
 * workflow configurations and templates -- has to be *proven* from signed
 * entities before it can be asked about, because a collaboration entity is
 * anchored at its own scope rather than at the repository.
 *
 * So discovery is staged and it converges by the contract's shape: repository
 * yields organizations, organizations yield teams, teams yield the rest. Three
 * rounds. A fourth could only repeat the third, which is why the bound is a
 * constant rather than a timeout.
 */

export interface DiscoveryReport {
  readonly rounds: readonly RoundResult[]
  readonly organizations: readonly string[]
  readonly teams: readonly string[]
  /** True when the third round still learned a new scope: the bound was hit. */
  readonly boundedByRoundLimit: boolean
}

async function discoveredScopes(db: ManifestDatabase): Promise<EntityScopes> {
  const organizations = await db.getAllFromIndex('projection_entities', 'by-type', 'organization')
  const teams = await db.getAllFromIndex('projection_entities', 'by-type', 'team')
  return {
    organizations: organizations.map((entity) => entity.coordinate).sort(),
    teams: teams.map((entity) => entity.coordinate).sort(),
  }
}

function sameScopes(left: EntityScopes, right: EntityScopes): boolean {
  const key = (scopes: EntityScopes) =>
    `${(scopes.organizations ?? []).join('|')}::${(scopes.teams ?? []).join('|')}`
  return key(left) === key(right)
}

/**
 * Runs the entity anchor chain until it stops growing, bounded at three rounds.
 *
 * Each round re-runs the whole plan rather than only the newly discovered
 * scopes. That is deliberate: the repository-anchored sets keep their own stable
 * digests, so re-running them costs a cursor-bounded query and buys the
 * guarantee that a scope discovered late is not treated as having been covered
 * all along.
 */
export async function discoverEntities(
  session: IngestSession,
  db: ManifestDatabase,
  repository: string,
  bounds: QueryBounds = {},
): Promise<DiscoveryReport> {
  const rounds: RoundResult[] = []
  let scopes: EntityScopes = { organizations: [], teams: [] }
  let boundedByRoundLimit = false

  for (let round = 0; round < ENTITY_BOOTSTRAP_ROUNDS; round += 1) {
    for (const set of entityQueryPlan(repository, scopes, bounds)) {
      const scope = set.filters[0]?.tags?.['a']?.[0] ?? null
      rounds.push(await session.run(set, scope))
    }
    const learned = await discoveredScopes(db)
    if (sameScopes(learned, scopes)) {
      return { rounds, organizations: learned.organizations ?? [], teams: learned.teams ?? [], boundedByRoundLimit }
    }
    scopes = learned
    if (round === ENTITY_BOOTSTRAP_ROUNDS - 1) {
      // The chain is three links long, so this cannot happen for well-formed
      // data. If it does, the data is not what the contract describes, and
      // saying so beats looping or silently stopping.
      boundedByRoundLimit = true
    }
  }
  return {
    rounds,
    organizations: scopes.organizations ?? [],
    teams: scopes.teams ?? [],
    boundedByRoundLimit,
  }
}

export interface BootstrapReport {
  readonly checkpoints: RoundResult
  readonly operations: RoundResult
  readonly discovery: DiscoveryReport
  readonly privateNotifications: RoundResult | null
}

/**
 * The whole read bootstrap for one repository.
 *
 * Checkpoints land first, entity discovery supplies policy/team evidence, then
 * the task/comment/gate operation stream advances each checkpoint-backed task.
 * Operations have their own digest and start from zero; they never inherit a
 * checkpoint cursor.
 */
export async function bootstrapRepository(
  session: IngestSession,
  db: ManifestDatabase,
  repository: string,
  recipient: string | null,
  bounds: QueryBounds = {},
): Promise<BootstrapReport> {
  const checkpoints = await session.run(checkpointFilters(repository, bounds), repository)
  const discovery = await discoverEntities(session, db, repository, bounds)
  const operations = await session.run(materializedOperationFilters(repository, bounds), repository)
  const privateNotifications =
    recipient === null
      ? null
      : await session.run(notificationGiftWrapFilters(recipient, bounds), null)
  return { checkpoints, operations, discovery, privateNotifications }
}
