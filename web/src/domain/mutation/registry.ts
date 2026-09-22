import type { EntityType } from '../relay/entity-types'
import { WireError } from '../wire/types'

/**
 * The mutation surface this client is allowed to address.
 *
 * It is deliberately a small, explicit subset of the coordinator's registry
 * rather than a copy of it: shipping 117 method descriptors into a browser
 * bundle would be a second source of truth that nothing forces to stay honest.
 * What keeps this honest instead is that every entry here is certified against
 * the exported Go contract in `registry.test.ts` -- method name, revision
 * requirement, and offline policy all have to match, and the queue verdicts
 * have to reproduce Go's for every probe the contract carries.
 *
 * Everything absent fails closed. A client that guessed at an operation would
 * be signing a command the coordinator will refuse, and the user would have
 * been told their work was accepted.
 */

export type OfflineQueuePolicy = 'never' | 'allowed' | 'validate-params'
export type RevisionExpectation = 'none' | 'task' | 'queue'

/** The coordinator parameter that carries a mutation's signed event, where it has one. */
export type MutationEventParameter =
  | 'security_event' | 'workflow_event' | 'template_event'
  | 'routing_rules_event' | 'sla_policy_event' | 'origins_event'
  | 'app_event' | 'dashboard_event'

export interface MutationDescriptor {
  readonly cliOperation: string
  readonly method: string
  readonly revision: RevisionExpectation
  readonly offlineQueue: OfflineQueuePolicy
  readonly required: readonly string[]
  readonly optional: readonly string[]
  /** The parameter carrying the signed event, and -- for a kind-30910 entity -- its family. */
  readonly eventParameter?: MutationEventParameter
  readonly entityType?: EntityType
}

/**
 * The foundation's mutation surface: create a task, comment on one, and move
 * one through its workflow. The third is deliberately included *because* it is
 * refused offline -- a queue whose refusals are untested is an allowlist
 * nobody has checked.
 */
export const MUTATIONS: readonly MutationDescriptor[] = [
  {
    cliOperation: 'task-create',
    method: 'task/create',
    revision: 'none',
    offlineQueue: 'validate-params',
    // `task_id` is required: the caller proposes the canonical id, and the
    // coordinator decides. A display alias is emphatically not proposed here --
    // it is a scarce allocated name, and the parameters that ask for one are
    // exactly what makes a create unqueueable.
    required: ['repo_addr', 'task_id'],
    optional: [
      'title', 'description', 'priority', 'issue_type', 'assignee', 'parent', 'epic',
      'acceptance_criteria', 'design', 'notes', 'labels', 'set_skills', 'set_spec_ids',
      'due_at', 'estimate_points', 'workflow_state_id',
    ],
  },
  {
    cliOperation: 'task-comment-add',
    method: 'task/comment-add',
    revision: 'task',
    offlineQueue: 'allowed',
    required: ['task_id', 'base_event_id', 'body'],
    optional: ['repo_addr', 'parent_id', 'format', 'evidence_ids'],
  },
  {
    cliOperation: 'task-update',
    method: 'task/update',
    revision: 'task',
    offlineQueue: 'validate-params',
    required: ['task_id', 'base_event_id'],
    // `expected_frontier_digest` is the optional strict-V3 base. This surface
    // includes `design` and `workflow_state_id`, both of which are V3-only:
    // the compatibility revision this client cites as `base_event_id` does not
    // move when only V3-only state changes, so without this token two
    // operators editing `design` -- both in the browser, or one here and one at
    // the CLI -- are both admitted and the second silently discards the first
    // (docs/designs/compatibility-revision-cas-contract.md, nostrig-wlp5).
    optional: [
      'repo_addr', 'expected_frontier_digest',
      'status', 'workflow_state_id', 'title', 'description', 'priority', 'notes', 'design',
    ],
  },
  {
    cliOperation: 'triage-accept', method: 'triage/accept', revision: 'none', offlineQueue: 'never',
    required: ['repo_addr', 'accept_event', 'task_id', 'title'],
    optional: ['expected_frontier_digest'],
  },
  ...(['decline', 'merge', 'snooze', 'route'] as const).map((action): MutationDescriptor => ({
    cliOperation: `triage-${action}`,
    method: `triage/${action}`,
    revision: 'none',
    offlineQueue: 'never',
    required: ['repo_addr', 'decision_event'],
    optional: ['expected_frontier_digest'],
  })),
  {
    cliOperation: 'grant-issue', method: 'grant/issue', revision: 'none', offlineQueue: 'never',
    eventParameter: 'security_event',
    required: ['repo_addr', 'team', 'security_event'],
    optional: ['grant_snapshot_event', 'rotation_event', 'team_snapshot_event', 'distribution_events'],
  },
  {
    cliOperation: 'grant-revoke', method: 'grant/revoke', revision: 'none', offlineQueue: 'never',
    eventParameter: 'security_event',
    required: ['repo_addr', 'team', 'security_event'],
    optional: ['grant_snapshot_event', 'rotation_event', 'team_snapshot_event', 'distribution_events'],
  },
  {
    cliOperation: 'workflow-publish', method: 'workflow/publish', revision: 'none', offlineQueue: 'never',
    eventParameter: 'workflow_event', entityType: 'workflow-configuration',
    required: ['repo_addr', 'workflow_event'], optional: ['expected_event_id'],
  },
  {
    cliOperation: 'template-publish', method: 'template/publish', revision: 'none', offlineQueue: 'never',
    eventParameter: 'template_event', entityType: 'template',
    required: ['repo_addr', 'template_event'], optional: ['expected_event_id'],
  },
  // The customer-requests configuration surface: the ordered routing table,
  // the per-tier SLA table, and the conversation origin allowlist. All three
  // are singleton owner-or-admin entities published under CAS.
  {
    cliOperation: 'routing-rules-set', method: 'routing/rules-set', revision: 'none', offlineQueue: 'never',
    eventParameter: 'routing_rules_event', entityType: 'routing-rules',
    required: ['repo_addr', 'routing_rules_event'], optional: ['expected_event_id'],
  },
  {
    cliOperation: 'sla-policy-set', method: 'sla/policy-set', revision: 'none', offlineQueue: 'never',
    eventParameter: 'sla_policy_event', entityType: 'sla-policy',
    required: ['repo_addr', 'sla_policy_event'], optional: ['expected_event_id'],
  },
  {
    cliOperation: 'conversation-origins-set', method: 'conversation/origins-set', revision: 'none', offlineQueue: 'never',
    eventParameter: 'origins_event', entityType: 'conversation-origins',
    required: ['repo_addr', 'origins_event'], optional: ['expected_event_id'],
  },
  // The app-registration lineage: open one, revise one, and spend one. Three
  // distinct methods on purpose -- a grant scoped to `app/update` must not
  // thereby admit introducing a new integration, and revoking is the terminal
  // act it names. None is queueable: an installation an operator was told had
  // been revoked, and which had not, is the worst possible lie for this surface.
  {
    cliOperation: 'app-register', method: 'app/register', revision: 'none', offlineQueue: 'never',
    eventParameter: 'app_event', entityType: 'app-registration',
    required: ['repo_addr', 'app_event'], optional: [],
  },
  {
    cliOperation: 'app-update', method: 'app/update', revision: 'none', offlineQueue: 'never',
    eventParameter: 'app_event', entityType: 'app-registration',
    required: ['repo_addr', 'app_event', 'expected_event_id'], optional: [],
  },
  {
    cliOperation: 'app-revoke', method: 'app/revoke', revision: 'none', offlineQueue: 'never',
    eventParameter: 'app_event', entityType: 'app-registration',
    required: ['repo_addr', 'app_event', 'expected_event_id'], optional: [],
  },
  // The typed dashboard registry surface: owner/admin CAS singletons, never queueable.
  {
    cliOperation: 'dashboard-create', method: 'dashboard/create', revision: 'none', offlineQueue: 'never',
    eventParameter: 'dashboard_event', entityType: 'dashboard',
    required: ['repo_addr', 'dashboard_event'], optional: [],
  },
  {
    cliOperation: 'dashboard-update', method: 'dashboard/update', revision: 'none', offlineQueue: 'never',
    eventParameter: 'dashboard_event', entityType: 'dashboard',
    required: ['repo_addr', 'dashboard_event', 'expected_event_id'], optional: [],
  },
  {
    cliOperation: 'dashboard-delete', method: 'dashboard/delete', revision: 'none', offlineQueue: 'never',
    eventParameter: 'dashboard_event', entityType: 'dashboard',
    required: ['repo_addr', 'dashboard_event', 'expected_event_id'], optional: [],
  },
]

const BY_OPERATION = new Map(MUTATIONS.map((descriptor) => [descriptor.cliOperation, descriptor]))

export function descriptorFor(cliOperation: string): MutationDescriptor {
  const descriptor = BY_OPERATION.get(cliOperation.trim())
  if (descriptor === undefined) {
    throw new WireError('operation', `unknown CLI operation ${JSON.stringify(cliOperation)}`)
  }
  return descriptor
}

/**
 * Parameters a client may hold locally for `task/update`.
 *
 * Everything outside it -- status, assignee, and every unknown key -- is
 * refused fail-closed, because those fields encode an authority decision rather
 * than a field edit. The list is certified against the Go registry's own.
 */
export const QUEUEABLE_TASK_UPDATE_FIELDS: ReadonlySet<string> = new Set([
  'title', 'description', 'priority', 'epic', 'notes',
  'set_labels', 'add_labels', 'remove_labels',
  'add_dependencies', 'remove_dependencies',
  'add_typed_dependencies', 'remove_typed_dependencies',
  'add_edges', 'remove_edge_ids',
  'design', 'due_at', 'expires_at', 'estimate_points',
  'set_skills', 'add_skills', 'remove_skills',
  'set_spec_ids', 'add_spec_ids', 'remove_spec_ids',
  'clear_fields',
])

/**
 * `task/update` parameters that reach V3-only state -- state the V2 projection
 * omits, and therefore state the compatibility revision is blind to.
 *
 * This is the TypeScript half of Go's `cliapp.v3OnlyTaskUpdateParams`, and it
 * mirrors the whole table rather than only the subset this client currently
 * exposes, so that adding a field to `MUTATIONS` above cannot silently ship an
 * unprotected V3-only write.
 *
 * It fails open, which is what makes it dangerous and why it is certified: a
 * name here that is not a real `task/update` parameter would never match, so
 * the client would quietly stop sending the token and the write would go back
 * to being a last-writer-wins overwrite with no signal.
 * `registry.test.ts` checks every name against the exported Go contract.
 */
export const V3_ONLY_TASK_UPDATE_PARAMS: ReadonlySet<string> = new Set([
  'estimate_points', 'due_at', 'expires_at', 'design',
  'set_skills', 'add_skills', 'remove_skills',
  'set_spec_ids', 'add_spec_ids', 'remove_spec_ids',
  'set_label_ids', 'add_label_ids', 'remove_label_ids',
  'set_intake_refs', 'add_intake_refs', 'remove_intake_refs',
  'workflow_state_id',
  // Clearing exactly the scalar surface above is as much a V3-only write as
  // setting it.
  'clear_fields',
  // Typed edges are dependency state the V2 projection does not carry; the
  // coordinator pins `updated_at` across edge changes precisely so they cannot
  // move the compatibility revision.
  'add_edges', 'remove_edge_ids',
])

/**
 * Whether a set of `task/update` parameters reaches state the compatibility
 * revision cannot see, and therefore needs the strict-V3 base to be protected
 * against a concurrent writer.
 *
 * Deliberately not applied to `task/create`: a create has no prior state for a
 * concurrent writer to discard, and it carries no revision at all.
 */
export function writesV3OnlyFields(params: Readonly<Record<string, unknown>>): boolean {
  for (const key of Object.keys(params)) {
    if (V3_ONLY_TASK_UPDATE_PARAMS.has(key.trim())) {
      return true
    }
  }
  return false
}

/** Routing parameters that identify the target rather than change it. */
export const QUEUE_ROUTING_PARAMETERS: ReadonlySet<string> = new Set([
  'task_id',
  'base_event_id',
  'repo_addr',
  // The strict-V3 base is a concurrency token, not mutated content, exactly as
  // `base_event_id` is. Counting it as a changed field would refuse a queued
  // V3-only write as though the caller had asked to update an unqueueable
  // field -- a refusal with no cause -- and it would also let a command that
  // asks for nothing look like a change. Go's `queueRoutingParameters` says the
  // same thing, and the certified corpus now carries probes for both halves.
  'expected_frontier_digest',
])

/** Display-identity and certification requests: scarce allocated names. */
export const QUEUE_DENIED_TASK_CREATE_FIELDS: ReadonlySet<string> = new Set([
  'alias', 'provisional_alias', 'display_prefix',
  'allocation_id', 'allocate_display_id', 'allocate_display_ids', 'root_alias',
])

export interface QueueRefusal {
  readonly operation: string
  readonly reason: string
  readonly field: string | null
}

export type QueueEligibility = { readonly queueable: true } | { readonly queueable: false; readonly refusal: QueueRefusal }

const QUEUEABLE: QueueEligibility = { queueable: true }

function refuse(operation: string, reason: string, field: string | null = null): QueueEligibility {
  return { queueable: false, refusal: { operation, reason, field } }
}

/**
 * Whether a signed request may be durably held before any relay has seen it.
 *
 * Fail-closed by construction: an unknown operation, an unknown policy, and any
 * parameter the policy does not explicitly accept are all refusals. Accepting
 * one locally would tell an operator that something happened which has not.
 */
export function checkQueueEligibility(
  cliOperation: string,
  params: Readonly<Record<string, unknown>>,
): QueueEligibility {
  const operation = cliOperation.trim()
  const descriptor = BY_OPERATION.get(operation)
  if (descriptor === undefined) {
    return refuse(operation, 'unknown CLI operation')
  }
  switch (descriptor.offlineQueue) {
    case 'allowed':
      return QUEUEABLE
    case 'never':
      return refuse(operation, 'the operation requires an authoritative response at submission time')
    case 'validate-params':
      return validateParams(descriptor, params)
  }
}

function validateParams(
  descriptor: MutationDescriptor,
  params: Readonly<Record<string, unknown>>,
): QueueEligibility {
  const operation = descriptor.cliOperation
  if (descriptor.method === 'task/create') {
    for (const key of Object.keys(params)) {
      const normalized = key.trim()
      if (QUEUE_DENIED_TASK_CREATE_FIELDS.has(normalized)) {
        return refuse(operation, 'display identity allocation cannot be requested offline', normalized)
      }
      if (normalized.includes('certif')) {
        return refuse(operation, 'certification cannot be requested offline', normalized)
      }
    }
    return QUEUEABLE
  }
  if (descriptor.method === 'task/update') {
    let changed = 0
    for (const key of Object.keys(params)) {
      const normalized = key.trim()
      if (QUEUE_ROUTING_PARAMETERS.has(normalized)) {
        continue
      }
      if (!QUEUEABLE_TASK_UPDATE_FIELDS.has(normalized)) {
        return refuse(operation, 'field cannot be updated offline', normalized)
      }
      changed += 1
    }
    if (changed === 0) {
      return refuse(operation, 'no queueable field was requested', null)
    }
    // Clearing a field a client may not set would be an equivalent bypass.
    const clear = params['clear_fields']
    if (Array.isArray(clear)) {
      for (const entry of clear) {
        const field = typeof entry === 'string' ? entry.trim() : ''
        if (!QUEUEABLE_TASK_UPDATE_FIELDS.has(field)) {
          return refuse(operation, 'field cannot be updated offline', field)
        }
      }
    }
    return QUEUEABLE
  }
  return refuse(operation, 'the method declares parameter validation but implements none')
}

export function refusalMessage(refusal: QueueRefusal): string {
  const suffix = refusal.field === null || refusal.field.length === 0 ? '' : ` (${refusal.field})`
  return `${refusal.operation} cannot be queued offline: ${refusal.reason}${suffix}`
}
