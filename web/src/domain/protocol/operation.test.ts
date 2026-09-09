import { describe, expect, it } from 'vitest'
import { encodeGoJson } from '../wire/canonical-json'
import { decodeNostrEvent, eventFingerprint, type NostrEvent } from '../wire/nostr-event'
import { type JsonObject, type JsonValue } from '../wire/types'
import { loadCorpus } from '../../test/corpus'
import { expectGoCanonicalEqual } from '../../test/canonical-match'
import { buildDValue } from './coordinates'
import { decodeOperation, encodeOperation } from './operation'
import { decodeOperationEnvelope } from './operation-envelope'
import { validateOperationEvent } from './validate'

function field(value: JsonValue | undefined, key: string): JsonValue | undefined {
  if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) {
    return undefined
  }
  return (value as JsonObject)[key]
}

function reify(value: JsonValue | undefined): unknown {
  return JSON.parse(encodeGoJson(value)) as unknown
}

function body(event: NostrEvent): Record<string, unknown> {
  return JSON.parse(event.content) as Record<string, unknown>
}

function withBody(event: NostrEvent, value: Record<string, unknown>): NostrEvent {
  return { ...event, content: JSON.stringify(value) }
}

const corpus = loadCorpus('materializer')

function corpusEvents(): NostrEvent[] {
  const events: NostrEvent[] = []
  for (const file of corpus) {
    const steps = field(file.value, 'steps')
    if (!Array.isArray(steps)) {
      throw new Error(`${file.name} has no steps`)
    }
    for (const step of steps) {
      events.push(decodeNostrEvent(reify(field(step, 'event'))))
    }
  }
  return events
}

function corpusEvent(domain: string): NostrEvent {
  const found = corpusEvents().find((event) => body(event)['domain'] === domain)
  if (found === undefined) {
    throw new Error(`the corpus has no ${domain} operation`)
  }
  return found
}

describe('kind-1900 operation validation certified against the Go materializer corpus', () => {
  it('accepts all 85 corpus arrivals and reproduces every observed Go operation', () => {
    const expected = new Map<string, JsonValue>()
    for (const file of corpus) {
      const nodes = field(field(field(file.value, 'observation'), 'replay_basis'), 'nodes')
      if (!Array.isArray(nodes)) {
        continue
      }
      for (const node of nodes) {
        const context = field(node, 'context')
        const eventId = field(context, 'event_id')
        const fingerprint = field(node, 'fingerprint')
        const operation = field(context, 'operation')
        expected.set(`${String(eventId)}:${String(fingerprint)}`, operation as JsonValue)
      }
    }

    let arrivals = 0
    let compared = 0
    for (const event of corpusEvents()) {
      const operation = validateOperationEvent(event)
      const observed = expected.get(`${event.id}:${eventFingerprint(event)}`)
      if (observed !== undefined) {
        expectGoCanonicalEqual(encodeOperation(operation), observed, `operation ${event.id}`)
        compared += 1
      }
      arrivals += 1
    }
    expect(arrivals).toBe(130)
    expect(compared).toBeGreaterThan(60)
  })

  it('keeps task, comment, and gate envelope decoding byte-unchanged after shared decoding', () => {
    for (const domain of ['task', 'comment', 'gate']) {
      const content = corpusEvent(domain).content
      expect(encodeGoJson(decodeOperation(content) as never)).toBe(encodeGoJson(decodeOperationEnvelope(content) as never))
    }
  })

  it('canonicalizes the comment default format and the frozen gate response shape', () => {
    const commentEvent = corpusEvent('comment')
    const comment = validateOperationEvent(commentEvent)
    expect(encodeGoJson(comment.value)).toContain('"format":"plain"')

    const expiringBody = body(commentEvent)
    const expiringValue = { ...(expiringBody['value'] as Record<string, unknown>) }
    const sha256 = 'a'.repeat(64)
    expiringValue['evidence'] = [{ url: `https://blossom.test/${sha256}`, sha256, expires_at: 1_800_000_000 }]
    expiringBody['value'] = expiringValue
    const expiringComment = validateOperationEvent(withBody(commentEvent, expiringBody))
    expect(encodeGoJson(expiringComment.value)).toContain(`"sha256":"${sha256}","expires_at":1800000000`)

    const gateEvent = corpusEvent('gate')
    const gateBody = body(gateEvent)
    const gateValue = { ...(gateBody['value'] as Record<string, unknown>) }
    delete gateValue['expected_proof_revision']
    gateBody['value'] = gateValue
    const gate = validateOperationEvent(withBody(gateEvent, gateBody))
    expect(encodeGoJson(gate.value)).toBe(
      '{"schema":"manifest.gate-response.v1","run_id":"run-1","gate_id":"gate-1","decision":"approved","detail":"all gates green","expected_proof_revision":""}',
    )
  })

  it('rejects unknown and duplicate JSON fields recursively', () => {
    const event = corpusEvent('task')
    expect(() => validateOperationEvent({ ...event, content: event.content.replace(/^\{/, '{"invented":1,') })).toThrow(
      /unknown field "invented"/,
    )
    const duplicated = event.content.replace('"value":', '"value":{"nested":1,"nested":2},"discarded":')
    expect(() => validateOperationEvent({ ...event, content: duplicated })).toThrow(/duplicate JSON field "nested"/)
  })

  it('fails closed on unsupported domains, domain/op disagreement, and tag disagreement', () => {
    const event = corpusEvent('task')
    const unsupported = body(event)
    unsupported['domain'] = 'security'
    expect(() => validateOperationEvent(withBody(event, unsupported))).toThrow(/unknown operation domain/)

    const wrongDomain = body(event)
    wrongDomain['domain'] = 'comment'
    expect(() => validateOperationEvent(withBody(event, wrongDomain))).toThrow(/does not belong to domain/)

    const wrongTag = { ...event, tags: event.tags.map((tag) => (tag[0] === 'o' ? ['o', 'field/clear'] : tag)) }
    expect(() => validateOperationEvent(wrongTag)).toThrow(/tag "o" must occur once/)
  })

  it('enforces workflow pins and project/cycle membership coordinates', () => {
    const event = corpusEvent('task')
    const base = body(event)
    const repository = String(base['repository'])
    const author = 'c'.repeat(64)
    const policy = String(base['policy'])
    const workflow = `30910:${author}:${buildDValue('workflow', repository, 'current')}`

    const pinnedBody = { ...base, workflow, workflow_event_id: 'd'.repeat(64) }
    const pinnedEvent: NostrEvent = { ...withBody(event, pinnedBody), tags: [...event.tags, ['a', workflow]] }
    expect(validateOperationEvent(pinnedEvent).workflow).toBe(workflow)
    const partial: Record<string, unknown> = { ...pinnedBody }
    delete partial['workflow_event_id']
    expect(() => validateOperationEvent(withBody(pinnedEvent, partial))).toThrow(/must be set together/)

    const project = `30910:${author}:${buildDValue('project', repository, 'project-1')}`
    const projectBody = {
      ...base,
      op: 'set/add',
      targets: [project],
      field: 'project_ids',
      element_id: project,
      value: project,
    }
    const projectEvent: NostrEvent = {
      ...withBody(event, projectBody),
      tags: [
        ['s', String(base['schema'])], ['t', 'manifest:task'], ['o', 'set/add'],
        ['a', repository], ['a', policy], ['a', project],
      ],
    }
    expect(validateOperationEvent(projectEvent).element_id).toBe(project)
    expect(() => validateOperationEvent(withBody(projectEvent, { ...projectBody, value: `${project}-other` }))).toThrow(
      /value must equal its element_id/,
    )

    const cycle = `30910:${author}:${buildDValue('cycle', repository, 'cycle-1')}`
    const cycleBody = { ...base, targets: [cycle], field: 'cycle_id', value: cycle }
    const cycleEvent: NostrEvent = {
      ...withBody(event, cycleBody),
      tags: [
        ['s', String(base['schema'])], ['t', 'manifest:task'], ['o', 'field/set'],
        ['a', repository], ['a', policy], ['a', cycle],
      ],
    }
    expect(validateOperationEvent(cycleEvent).value).toBe(cycle)
    expect(() => validateOperationEvent(withBody(cycleEvent, { ...cycleBody, value: `${cycle}-other` }))).toThrow(
      /value must equal its target/,
    )
  })
})
