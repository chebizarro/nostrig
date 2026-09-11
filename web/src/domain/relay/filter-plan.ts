import {
  newFilterSet,
  applyBounds,
  type Filter,
  type FilterSet,
  type QueryBounds,
} from '../nostr/filter'
import { KIND_COLLABORATION_ENTITY, KIND_GIFT_WRAP, KIND_OPERATION, KIND_TASK_CHECKPOINT } from '../protocol/coordinates'
import { parseOrganizationCoordinate, teamAnchorRepository } from '../protocol/coordinates'
import { entityTopic, type EntityType } from './entity-types'
import { WireError } from '../wire/types'
import { isHex64 } from '../wire/types'
import { COMMENT_OPERATIONS, GATE_OPERATIONS, TASK_OPERATIONS } from '../protocol/operation'
import { INTAKE_DECISION_OPERATIONS } from '../entities/intake-types'

/**
 * The staged discovery plan.
 *
 * A collaboration entity carries exactly one `a` tag, and it is the entity's own
 * *scope* -- which is not the repository for every family. An organization is
 * anchored at its repository, a team at its organization, a role grant at its
 * team. So a repository-only query returns organizations and nothing else, and a
 * fresh client cannot name its team coordinates in advance. The plan is
 * therefore staged: run it, discover what landed, run it again with the wider
 * scope set. The anchor chain is three links long, so it terminates by the
 * contract's own shape rather than by a timeout.
 *
 * Every discovered coordinate gets its own filter set rather than being merged
 * into one multi-scope filter. A filter set's digest is its cursor and coverage
 * identity, so merging would change that identity every time a new team was
 * discovered -- discarding the resumption evidence of the teams already proven
 * and stranding the superseded digest's coverage row, which nothing prunes, as a
 * permanently open incompleteness.
 */

export const ENTITY_BOOTSTRAP_ROUNDS = 3
export const MAX_ENTITY_SCOPES_PER_FAMILY = 32

export interface EntityScopes {
  readonly organizations?: readonly string[]
  readonly teams?: readonly string[]
}

/** Families whose `a` tag is the repository itself: askable knowing nothing else. */
export function repositoryAnchoredEntities(): EntityType[] {
  return [
    'memory-snapshot',
    'formula',
    'molecule-run',
    'workflow-configuration',
    'organization',
    'project',
    'initiative',
    'cycle',
    'saved-view',
    'view-user-intent',
    'customer',
    'conversation-origins',
    'sla-policy',
    'routing-rules',
  ]
}

/**
 * App registrations, asked for in their own filter set.
 *
 * They are repository-anchored like the families above, and they are
 * deliberately NOT folded in with them: a filter set's digest is its cursor and
 * coverage identity, so adding a family to the landed repository-anchored set
 * would change the identity under which every one of those families' coverage
 * was already proven, discarding resumption evidence and stranding a superseded
 * digest's coverage row as a permanently open incompleteness -- for no reason
 * other than that a new family happens to share an anchor.
 *
 * The Go coordinator folds this family into `RepositoryAnchoredEntities()`
 * instead, so the two plans partition the same repository anchor differently.
 * That asymmetry is permanent and it is harmless: a cursor is per-runtime local
 * state, never shared across the Go index and a browser's IndexedDB, so the two
 * surfaces owe each other coverage -- the same (anchor, topic) questions -- and
 * not set layout. `entity-plan-rule.test.ts` pins exactly that, and
 * `docs/designs/web-semantic-certification.md` records why.
 */
export function appRegistrationRepositoryAnchoredEntities(): EntityType[] {
  return ['app-registration']
}

/**
 * Dashboards, at the repository anchor, in their own filter set.
 *
 * A dashboard's scope token is the repository for a personal or repository
 * dashboard and the team coordinate for a team one, exactly as a saved view's
 * is, so both anchors have to be asked for or one whole scope of dashboards is
 * fetched from nowhere. Its own set for the same cursor-identity reason as
 * above: the repository-anchored set's digest is already landed.
 */
export function dashboardRepositoryAnchoredEntities(): EntityType[] {
  return ['dashboard']
}

/** The team-scoped half of the same family. */
export function dashboardTeamAnchoredEntities(): EntityType[] {
  return ['dashboard']
}

/** Owner-keyed notification state: a principal's own preferences and buckets. */
export function policyRepositoryAnchoredEntities(): EntityType[] {
  return ['policy']
}

/** Public signed identity state; author validity is learned from policy/authority state. */
export function identityRepositoryAnchoredEntities(): EntityType[] {
  return ['identity-authority', 'identity-binding']
}

export function notificationStateRepositoryAnchoredEntities(): EntityType[] {
  return ['notification-preferences', 'inbox-state']
}

/**
 * The intake family. Its filter names no authors, and that is the entire point:
 * every other kind-30910 family is written by somebody the repository already
 * knows, while an intake request is written by whoever is asking. Constraining
 * authors here would make the one family that exists for outsiders discoverable
 * only for insiders.
 */
export function intakeRepositoryAnchoredEntities(): EntityType[] {
  return ['intake', 'intake-configuration']
}

export function templateRepositoryAnchoredEntities(): EntityType[] {
  return ['template']
}

export function templateTeamAnchoredEntities(): EntityType[] {
  return ['template']
}

export function organizationAnchoredEntities(): EntityType[] {
  return ['team']
}

export function teamAnchoredEntities(): EntityType[] {
  return ['role-grant-snapshot', 'workflow-configuration', 'cycle', 'saved-view']
}

function sortedUniqueTopics(types: readonly EntityType[]): string[] {
  const topics = types.map(entityTopic)
  return [...new Set(topics)].sort((left, right) => (left === right ? 0 : left < right ? -1 : 1))
}

export function scopedCollaborationEntityFilters(
  scope: string,
  entityTypes: readonly EntityType[],
  bounds: QueryBounds,
): FilterSet {
  if (scope.trim().length === 0) {
    throw new WireError('scope', 'scope coordinate is required')
  }
  const topics = sortedUniqueTopics(entityTypes)
  if (topics.length === 0) {
    throw new WireError('scope', 'at least one collaboration entity type is required')
  }
  const filter: Filter = applyBounds(
    { kinds: [KIND_COLLABORATION_ENTITY], tags: { a: [scope], t: topics } },
    bounds,
  )
  return newFilterSet('entities', [filter])
}

export function collaborationEntityFilters(
  repository: string,
  entityTypes: readonly EntityType[],
  bounds: QueryBounds,
): FilterSet {
  if (repository.length === 0) {
    throw new WireError('repository', 'repository coordinate is required')
  }
  return scopedCollaborationEntityFilters(repository, entityTypes, bounds)
}

/** Outsider intake decisions are repository-addressed and never author-constrained. */
export function intakeDecisionFilters(repository: string, bounds: QueryBounds): FilterSet {
  const filter = applyBounds({ kinds: [KIND_OPERATION], tags: { a: [repository], t: ['manifest:triage'], o: [...INTAKE_DECISION_OPERATIONS].sort() } }, bounds)
  return newFilterSet('entities', [filter])
}

export const SECURITY_OPERATIONS = ['security/delegate', 'security/grant', 'security/key-rotate', 'security/revoke'] as const

export function securityOperationFilters(team: string, bounds: QueryBounds): FilterSet {
  teamAnchorRepository(team)
  return newFilterSet('entities', [applyBounds({
    kinds: [KIND_OPERATION],
    tags: { a: [team], t: ['manifest:security'], o: [...SECURITY_OPERATIONS] },
  }, bounds)])
}

export function materializedOperationFilters(repository: string, bounds: QueryBounds): FilterSet {
  if (repository.length === 0) {
    throw new WireError('repository', 'repository coordinate is required')
  }
  const operationFilter = (topic: string, operations: readonly string[]): Filter =>
    applyBounds(
      {
        kinds: [KIND_OPERATION],
        tags: {
          a: [repository],
          t: [topic],
          o: [...operations].sort((left, right) => (left === right ? 0 : left < right ? -1 : 1)),
        },
      },
      bounds,
    )
  return newFilterSet('operations', [
    operationFilter('manifest:task', TASK_OPERATIONS),
    operationFilter('manifest:comment', COMMENT_OPERATIONS),
    operationFilter('manifest:gate', GATE_OPERATIONS),
  ])
}

export function checkpointFilters(repository: string, bounds: QueryBounds): FilterSet {
  if (repository.length === 0) {
    throw new WireError('repository', 'repository coordinate is required')
  }
  const filter: Filter = applyBounds(
    {
      kinds: [KIND_TASK_CHECKPOINT],
      tags: { a: [repository], t: ['manifest:task-checkpoint'] },
    },
    bounds,
  )
  return newFilterSet('checkpoints', [filter])
}

/**
 * The recipient's own private delivery query: kind 1059 addressed to exactly one
 * `p`. It names no repository, no topic, no operation, no rule, and no channel.
 * Every one of those would tell the relay something about what this person is
 * being notified of; the wrap exists so the relay learns only that somebody is
 * fetching their own mail.
 */
export function notificationGiftWrapFilters(recipient: string, bounds: QueryBounds): FilterSet {
  if (!isHex64(recipient)) {
    throw new WireError('recipient', 'gift wrap recipient must be a lowercase public key')
  }
  const filter: Filter = applyBounds({ kinds: [KIND_GIFT_WRAP], tags: { p: [recipient] } }, bounds)
  return newFilterSet('private_notifications', [filter])
}

function canonicalEntityScopes(
  family: string,
  coordinates: readonly string[] | undefined,
  validate: (coordinate: string) => void,
): string[] {
  const scopes: string[] = []
  for (const raw of coordinates ?? []) {
    const coordinate = raw.trim()
    if (coordinate.length === 0) {
      continue
    }
    try {
      validate(coordinate)
    } catch (error) {
      throw new WireError(family, `scope ${JSON.stringify(coordinate)}: ${(error as Error).message}`)
    }
    scopes.push(coordinate)
  }
  const unique = [...new Set(scopes)].sort((left, right) =>
    left === right ? 0 : left < right ? -1 : 1,
  )
  if (unique.length > MAX_ENTITY_SCOPES_PER_FAMILY) {
    // Refused rather than truncated. Quietly dropping scopes is precisely the
    // failure this plan exists to remove, and an operator can only act on a
    // refusal they can see.
    throw new WireError(
      family,
      `${unique.length} discovered ${family} scopes exceed the ${MAX_ENTITY_SCOPES_PER_FAMILY} one query plan supports`,
    )
  }
  return unique
}

export function entityQueryPlan(
  repository: string,
  scopes: EntityScopes,
  bounds: QueryBounds,
): FilterSet[] {
  const plan: FilterSet[] = [
    collaborationEntityFilters(repository, repositoryAnchoredEntities(), bounds),
    collaborationEntityFilters(repository, policyRepositoryAnchoredEntities(), bounds),
    collaborationEntityFilters(repository, identityRepositoryAnchoredEntities(), bounds),
    collaborationEntityFilters(repository, appRegistrationRepositoryAnchoredEntities(), bounds),
    collaborationEntityFilters(repository, notificationStateRepositoryAnchoredEntities(), bounds),
    collaborationEntityFilters(repository, intakeRepositoryAnchoredEntities(), bounds),
    intakeDecisionFilters(repository, bounds),
    collaborationEntityFilters(repository, templateRepositoryAnchoredEntities(), bounds),
    collaborationEntityFilters(repository, dashboardRepositoryAnchoredEntities(), bounds),
  ]

  for (const organization of canonicalEntityScopes('organization', scopes.organizations, (value) => {
    parseOrganizationCoordinate(value)
  })) {
    plan.push(scopedCollaborationEntityFilters(organization, organizationAnchoredEntities(), bounds))
  }

  for (const team of canonicalEntityScopes('team', scopes.teams, (value) => {
    teamAnchorRepository(value)
  })) {
    plan.push(scopedCollaborationEntityFilters(team, teamAnchoredEntities(), bounds))
    plan.push(scopedCollaborationEntityFilters(team, templateTeamAnchoredEntities(), bounds))
    plan.push(scopedCollaborationEntityFilters(team, dashboardTeamAnchoredEntities(), bounds))
    plan.push(securityOperationFilters(team, bounds))
  }
  return plan
}
