import { JsonNumber, WireError, type JsonObject, type JsonValue } from '../wire/types'
import { isLowerHex, utf8Length } from './coordinates'

export const SCHEMA_GATE_RESPONSE_V1 = 'manifest.gate-response.v1'
export const MAX_GATE_DETAIL_BYTES = 16 << 10

export type GateDecision = 'approved' | 'rejected'

export interface GateResponseV1 {
  schema: string
  run_id: string
  gate_id: string
  decision: GateDecision
  detail?: string
  expected_proof_revision: string
}

function fail(message: string): never {
  throw new WireError('gate/respond', message)
}

function object(value: JsonValue | undefined): JsonObject {
  if (
    value === undefined ||
    value === null ||
    typeof value !== 'object' ||
    Array.isArray(value) ||
    value instanceof JsonNumber
  ) {
    fail('value must be an object')
  }
  return value as JsonObject
}

function stringValue(value: JsonValue | undefined, field: string): string {
  if (value === undefined || value === null) {
    return ''
  }
  if (typeof value !== 'string') {
    fail(`${field} must be a string`)
  }
  return value
}

function validIdentifier(value: string): boolean {
  return value.length !== 0 && utf8Length(value) <= 256 && value.trim() === value && !/[\0\r\n]/.test(value)
}

/** Canonicalizes the GateResponseV1 shape frozen by the Go validator. */
export function canonicalGateResponseV1(input: JsonValue | undefined): {
  response: GateResponseV1
  value: JsonObject
} {
  const source = object(input)
  const fields = ['schema', 'run_id', 'gate_id', 'decision', 'detail', 'expected_proof_revision'] as const
  for (const key of Object.keys(source)) {
    if (!(fields as readonly string[]).includes(key)) {
      fail(`unknown field ${JSON.stringify(key)}`)
    }
  }
  const schema = stringValue(source['schema'], 'schema')
  const runId = stringValue(source['run_id'], 'run_id')
  const gateId = stringValue(source['gate_id'], 'gate_id')
  const decision = stringValue(source['decision'], 'decision')
  const detail = stringValue(source['detail'], 'detail')
  const expectedProofRevision = stringValue(source['expected_proof_revision'], 'expected_proof_revision')
  if (schema !== SCHEMA_GATE_RESPONSE_V1) {
    fail(`gate response schema must be ${SCHEMA_GATE_RESPONSE_V1}`)
  }
  if (!validIdentifier(runId) || !validIdentifier(gateId) || (decision !== 'approved' && decision !== 'rejected')) {
    fail('gate response run_id, gate_id, or decision is invalid')
  }
  if (utf8Length(detail) > MAX_GATE_DETAIL_BYTES || detail !== detail.trim()) {
    fail('gate response detail is invalid')
  }
  if (expectedProofRevision !== '' && !isLowerHex(expectedProofRevision, 32)) {
    fail('expected_proof_revision must be empty or a lowercase SHA-256 digest')
  }
  const response: GateResponseV1 = {
    schema,
    run_id: runId,
    gate_id: gateId,
    decision: decision as GateDecision,
    ...(detail === '' ? {} : { detail }),
    expected_proof_revision: expectedProofRevision,
  }
  return {
    response,
    value: {
      schema: response.schema,
      run_id: response.run_id,
      gate_id: response.gate_id,
      decision: response.decision,
      detail: response.detail,
      expected_proof_revision: response.expected_proof_revision,
    },
  }
}
