import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it, vi } from 'vitest'
import type { Signer } from '../auth/signer'
import type { NostrEvent } from '../wire/nostr-event'
import {
  planDashboardDelete,
  planDashboardPublish,
  signDashboardPlan,
  withSignedDashboardEvent,
  type DashboardPlanContext,
} from './dashboard-planner'

/**
 * Success-path coverage for the dashboard planner.
 *
 * The planner's whole reason to exist is that `descriptorFor(cliOperation)`
 * carries the Go-certified registry 4-tuple, and the emitted kind-30910 event
 * must be byte-identical to what the coordinator canonicalizes. Both properties
 * had no test, which is how dashboard-create/update/delete could go missing from
 * the TS MUTATIONS registry and make `descriptorFor('dashboard-create')` throw
 * for every valid input while the live publish path was silently broken.
 *
 * These vectors are read straight out of the Go package that owns them, exactly
 * as `dashboard-entities.test.ts` does, so a regenerated corpus that the port no
 * longer matches fails here.
 */
interface Vector {
  name: string
  event: NostrEvent
  accepted: boolean
  canonical?: string
}
interface Corpus { schema: string; vectors: Vector[] }

const path = resolve(dirname(fileURLToPath(import.meta.url)), '../../../../internal/protocol/testdata/web/v1/dashboard-entities.json')
const corpus = JSON.parse(readFileSync(path, 'utf8')) as Corpus

function vector(name: string): Vector {
  const found = corpus.vectors.find((candidate) => candidate.name === name)
  if (found === undefined) throw new Error(`missing dashboard fixture vector ${name}`)
  return found
}

function dashboardData(v: Vector): Record<string, unknown> {
  return (JSON.parse(v.event.content) as { data: Record<string, unknown> }).data
}

const createVector = vector('dashboard-create')
const deleteVector = vector('dashboard-delete')
const createData = dashboardData(createVector)
const owner = String(createData['owner'])
const repository = String(createData['repository'])
const context: DashboardPlanContext = { repository, signerPubkey: owner, createdAt: createVector.event.created_at }

describe('planDashboardPublish', () => {
  it('plans a create whose emitted event is byte-identical to the Go corpus', () => {
    const plan = planDashboardPublish(JSON.stringify(createData), null, context)
    expect(plan.kind).toBe('mutation')
    if (plan.kind !== 'mutation') return
    expect(plan.cliOperation).toBe('dashboard-create')
    expect(plan.coordinate).toBe(createData['dashboard_coordinate'])
    // The certification: the signed content and tags match the coordinator's
    // own canonicalization, not a hand-rolled TS shape.
    expect(plan.unsignedEvent.kind).toBe(createVector.event.kind)
    expect(plan.unsignedEvent.created_at).toBe(createVector.event.created_at)
    expect(plan.unsignedEvent.tags).toEqual(createVector.event.tags)
    expect(plan.unsignedEvent.content).toBe(createVector.event.content)
    // A create opens a new identity: it pins no predecessor.
    expect(plan.params).toMatchObject({ repo_addr: repository, dashboard_event: null })
    expect(plan.params).not.toHaveProperty('expected_event_id')
  })

  it('completes a partial author document into the same Go-certified bytes', () => {
    // The live UI hands the planner an author's statement, not a finished
    // entity; identity fields are completed exactly as `manifest dashboard
    // create` completes them. Stripping every field the planner fills and
    // recovering the exact corpus event proves the completion is faithful.
    const authored: Record<string, unknown> = { ...createData }
    for (const filled of ['schema', 'scope', 'visibility', 'repository', 'owner', 'action', 'scope_token', 'dashboard_coordinate']) {
      delete authored[filled]
    }
    const plan = planDashboardPublish(JSON.stringify(authored), null, context)
    expect(plan.kind).toBe('mutation')
    if (plan.kind !== 'mutation') return
    expect(plan.cliOperation).toBe('dashboard-create')
    expect(plan.unsignedEvent.content).toBe(createVector.event.content)
  })

  it('plans an update as a compare-and-set against the observed revision', () => {
    const expectedEventId = 'c'.repeat(64)
    const plan = planDashboardPublish(
      JSON.stringify({ ...createData, action: 'update' }),
      expectedEventId,
      context,
    )
    expect(plan.kind).toBe('mutation')
    if (plan.kind !== 'mutation') return
    expect(plan.cliOperation).toBe('dashboard-update')
    // The revision pins its predecessor: two editors of the same observed
    // dashboard must not silently overwrite one another.
    expect(plan.params['expected_event_id']).toBe(expectedEventId)
    const body = JSON.parse(plan.unsignedEvent.content) as { data: Record<string, unknown> }
    expect(body.data['action']).toBe('update')
    expect(body.data['previous_event_id']).toBe(expectedEventId)
  })
})

describe('planDashboardDelete', () => {
  it('plans a tombstone whose emitted event is byte-identical to the Go corpus', () => {
    const data = dashboardData(deleteVector)
    const plan = planDashboardDelete(
      {
        coordinate: String(data['dashboard_coordinate']),
        eventId: String(data['previous_event_id']),
        name: String(data['name']),
        policy: String(data['policy']),
        policyEventId: String(data['policy_event_id']),
      },
      context,
    )
    expect(plan.kind).toBe('mutation')
    if (plan.kind !== 'mutation') return
    expect(plan.cliOperation).toBe('dashboard-delete')
    expect(plan.coordinate).toBe(data['dashboard_coordinate'])
    expect(plan.unsignedEvent.tags).toEqual(deleteVector.event.tags)
    expect(plan.unsignedEvent.content).toBe(deleteVector.event.content)
    // A tombstone replaces the projected revision, so it carries that revision
    // as its compare-and-set basis.
    expect(plan.params['expected_event_id']).toBe(data['previous_event_id'])
    expect(plan.params).toMatchObject({ repo_addr: repository, dashboard_event: null })
  })

  it('inserts only the returned signed event into the declared registry parameter', async () => {
    const data = dashboardData(deleteVector)
    const plan = planDashboardDelete(
      {
        coordinate: String(data['dashboard_coordinate']),
        eventId: String(data['previous_event_id']),
        name: String(data['name']),
        policy: String(data['policy']),
        policyEventId: String(data['policy_event_id']),
      },
      context,
    )
    expect(plan.kind).toBe('mutation')
    if (plan.kind !== 'mutation') return
    const signed = { ...deleteVector.event, id: '1'.repeat(64), sig: '2'.repeat(128) } satisfies NostrEvent
    const signer: Signer = {
      kind: 'nip07', pubkey: owner, label: 'nip07',
      sign: vi.fn().mockResolvedValue(signed),
      nip44Encrypt: vi.fn(), nip44Decrypt: vi.fn(), disconnect: vi.fn(),
    }
    expect(await signDashboardPlan(plan, signer)).toBe(signed)
    expect(withSignedDashboardEvent(plan, signed)).toMatchObject({
      dashboard_event: signed,
      expected_event_id: data['previous_event_id'],
    })
  })
})
