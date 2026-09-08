import { describe, expect, it } from 'vitest'
import {
  MUTATIONS,
  QUEUEABLE_TASK_UPDATE_FIELDS,
  QUEUE_DENIED_TASK_CREATE_FIELDS,
  QUEUE_ROUTING_PARAMETERS,
  V3_ONLY_TASK_UPDATE_PARAMS,
  checkQueueEligibility,
  descriptorFor,
  writesV3OnlyFields,
} from './registry'
import { loadMutationContract } from '../../test/corpus'
import { WireError } from '../wire/types'

interface ContractMethod {
  cli_operation: string
  method: string
  revision: string
  offline_queue: string
  required?: string[]
  optional?: string[]
}

interface ContractProbe {
  about: string
  cli_operation: string
  params: Record<string, unknown>
  error?: string
}

const contract = loadMutationContract()
const methods = contract['methods'] as ContractMethod[]
const probes = contract['queue_probes'] as ContractProbe[]
const byOperation = new Map(methods.map((method) => [method.cli_operation, method]))

/**
 * The client's mutation surface, held to the coordinator's own registry.
 *
 * A hand-maintained allowlist is exactly the drift the Go registry warns
 * about. This is what stops it: every declared entry has to agree with the
 * exported contract, and every queue verdict has to reproduce Go's -- including
 * the refusals, which are the half an untested allowlist gets wrong.
 */
describe('the mutation registry is certified against the Go contract', () => {
  it('declares only operations the coordinator actually exposes', () => {
    for (const descriptor of MUTATIONS) {
      const authoritative = byOperation.get(descriptor.cliOperation)
      expect(authoritative, `${descriptor.cliOperation} is not in the Go registry`).toBeDefined()
      expect(authoritative?.method).toBe(descriptor.method)
      expect(authoritative?.revision).toBe(descriptor.revision)
      expect(authoritative?.offline_queue).toBe(descriptor.offlineQueue)
    }
  })

  it('names only parameters the coordinator declares', () => {
    for (const descriptor of MUTATIONS) {
      const authoritative = byOperation.get(descriptor.cliOperation) as ContractMethod
      const declared = new Set([...(authoritative.required ?? []), ...(authoritative.optional ?? [])])
      for (const parameter of [...descriptor.required, ...descriptor.optional]) {
        // An undeclared parameter is how a field comes to be signed and
        // silently dropped.
        expect(declared.has(parameter), `${descriptor.cliOperation}.${parameter}`).toBe(true)
      }
    }
  })

  it('requires a base revision wherever the coordinator does', () => {
    for (const descriptor of MUTATIONS) {
      if (descriptor.revision === 'task') {
        expect(descriptor.required).toContain('base_event_id')
      }
    }
  })

  it('reproduces every queue verdict Go recorded, refusals included', () => {
    let checked = 0
    let refused = 0
    for (const probe of probes) {
      if (!MUTATIONS.some((descriptor) => descriptor.cliOperation === probe.cli_operation)) {
        // Operations this client does not expose fail closed here anyway.
        expect(checkQueueEligibility(probe.cli_operation, probe.params).queueable).toBe(false)
        continue
      }
      const verdict = checkQueueEligibility(probe.cli_operation, probe.params)
      expect(verdict.queueable, `${probe.about}`).toBe(probe.error === undefined || probe.error === '')
      if (!verdict.queueable) {
        refused += 1
        // The field the refusal names has to match Go's, or the two
        // implementations agree on the verdict for different reasons.
        if (verdict.refusal.field !== null) {
          expect(probe.error).toContain(verdict.refusal.field)
        }
      }
      checked += 1
    }
    expect(checked).toBeGreaterThan(0)
    expect(refused).toBeGreaterThan(0)
  })

  it('mirrors the queueable task-update field surface exactly', () => {
    // Derived from Go's own probes rather than eyeballed: status and assignee
    // are refused, a title is not.
    expect(QUEUEABLE_TASK_UPDATE_FIELDS.has('status')).toBe(false)
    expect(QUEUEABLE_TASK_UPDATE_FIELDS.has('assignee')).toBe(false)
    expect(QUEUEABLE_TASK_UPDATE_FIELDS.has('workflow_state_id')).toBe(false)
    expect(QUEUEABLE_TASK_UPDATE_FIELDS.has('title')).toBe(true)
    expect(QUEUE_ROUTING_PARAMETERS.has('base_event_id')).toBe(true)
    expect(QUEUE_DENIED_TASK_CREATE_FIELDS.has('allocate_display_id')).toBe(true)
  })

  /**
   * The V3-only table decides whether this client sends the strict-V3 base at
   * all, and it fails open: a name in it that is not a real `task/update`
   * parameter would never match, so the client would quietly stop citing the
   * token and the write would go back to being a last-writer-wins overwrite
   * with no signal. That is the exact defect the table exists to prevent
   * (nostrig-wlp5), reintroduced silently, and no other test would notice.
   */
  it('names only V3-only parameters the coordinator actually declares', () => {
    const update = byOperation.get('task-update') as ContractMethod
    const declared = new Set([...(update.required ?? []), ...(update.optional ?? [])])
    expect(V3_ONLY_TASK_UPDATE_PARAMS.size).toBeGreaterThan(0)
    for (const parameter of V3_ONLY_TASK_UPDATE_PARAMS) {
      expect(declared.has(parameter), `${parameter} is not a task/update parameter`).toBe(true)
    }
    // The coordinator must also still accept the token itself, or every
    // protected write would be refused outright rather than protected.
    expect(declared.has('expected_frontier_digest')).toBe(true)
  })

  it('classifies V3-only writes without classifying V2-visible ones', () => {
    // `design` and `workflow_state_id` are the two this client can actually
    // send today, and they are the reason the bead exists.
    expect(writesV3OnlyFields({ design: 'body' })).toBe(true)
    expect(writesV3OnlyFields({ workflow_state_id: 'state' })).toBe(true)
    // If this returned true for everything, every edit would refuse on any
    // concurrent write -- the false conflicts the compatibility revision exists
    // to avoid.
    for (const field of ['title', 'description', 'priority', 'notes', 'status']) {
      expect(writesV3OnlyFields({ [field]: 'value' }), field).toBe(false)
    }
    expect(writesV3OnlyFields({})).toBe(false)
  })

  it('fails closed on anything it was never told about', () => {
    expect(() => descriptorFor('task-invent')).toThrow(WireError)
    expect(checkQueueEligibility('task-invent', {})).toMatchObject({
      queueable: false,
      refusal: { reason: 'unknown CLI operation' },
    })
    // Exposed by the coordinator, but not by this client.
    expect(checkQueueEligibility('task-claim', {}).queueable).toBe(false)
  })
})

describe('the transport constants come from the contract', () => {
  it('carries the kinds and the gift-wrap timestamp window', () => {
    const transport = contract['transport'] as Record<string, unknown>
    expect(transport['intent_kind']).toBe(25910)
    expect(transport['stored_gift_wrap_kind']).toBe(1059)
    expect(transport['seal_kind']).toBe(13)
    expect(transport['gift_wrap_timestamp_window_seconds']).toBe(86_400)
  })
})
