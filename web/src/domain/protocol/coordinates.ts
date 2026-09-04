import { WireError } from '../wire/types'

/**
 * Addressable coordinates and Manifest `d` values.
 *
 * A relay-only client assembles no coordinate by hand. Every scope it asks a
 * relay about is either its own configured repository or one it *proved* from a
 * signed entity, and it is parsed here before it becomes a subscription: an
 * unparseable scope is evidence of a corrupt projection, and a query built from
 * one matches nothing while looking like it succeeded.
 */

export const KIND_OPERATION = 1900
export const KIND_GIFT_WRAP = 1059
export const KIND_PRESENCE = 20900
export const KIND_COLLABORATION_ENTITY = 30910
export const KIND_TASK_CHECKPOINT = 30911
export const KIND_REPOSITORY = 30617

export const MAX_D_VALUE_BYTES = 512
export const MAX_TEAM_POLICY_IDENTIFIER_BYTES = 64

const HEX = '0123456789ABCDEF'
const UNRESERVED = /^[A-Za-z0-9\-._~]$/

const utf8 = new TextEncoder()

export function utf8Length(value: string): number {
  return utf8.encode(value).length
}

/** RFC 3986 percent-encoding, byte by byte, exactly as the Go builder does. */
export function escapeDComponent(value: string): string {
  let out = ''
  for (const byte of utf8.encode(value)) {
    const char = String.fromCharCode(byte)
    if (UNRESERVED.test(char)) {
      out += char
      continue
    }
    out += `%${HEX[byte >> 4] as string}${HEX[byte & 15] as string}`
  }
  return out
}

export function unescapeDComponent(value: string): string {
  const bytes: number[] = []
  for (let i = 0; i < value.length; i += 1) {
    const char = value[i] as string
    if (char !== '%') {
      const encoded = utf8.encode(char)
      bytes.push(...encoded)
      continue
    }
    if (i + 2 >= value.length) {
      throw new WireError('d', 'truncated percent escape')
    }
    const hex = value.slice(i + 1, i + 3)
    if (!/^[0-9A-Fa-f]{2}$/.test(hex)) {
      throw new WireError('d', 'invalid percent escape')
    }
    bytes.push(Number.parseInt(hex, 16))
    i += 2
  }
  return new TextDecoder('utf-8', { fatal: true }).decode(new Uint8Array(bytes))
}

export interface DValue {
  readonly namespace: string
  readonly scope: string
  readonly id: string
}

export function validNamespace(namespace: string): boolean {
  if (namespace.length === 0 || namespace.length > 32) {
    return false
  }
  return /^[a-z0-9-]+$/.test(namespace)
}

export function buildDValue(namespace: string, scope: string, id: string): string {
  if (!validNamespace(namespace)) {
    throw new WireError('d', `invalid d namespace ${JSON.stringify(namespace)}`)
  }
  if (scope.length === 0 || id.length === 0) {
    throw new WireError('d', 'd scope and id must be non-empty UTF-8')
  }
  const value = `${namespace}:${escapeDComponent(scope)}:${escapeDComponent(id)}`
  if (utf8Length(value) > MAX_D_VALUE_BYTES) {
    throw new WireError('d', `d value exceeds ${MAX_D_VALUE_BYTES} bytes`)
  }
  return value
}

export function parseDValue(value: string): DValue {
  if (utf8Length(value) > MAX_D_VALUE_BYTES) {
    throw new WireError('d', `d value exceeds ${MAX_D_VALUE_BYTES} bytes`)
  }
  const parts = value.split(':')
  if (parts.length !== 3) {
    throw new WireError('d', 'd value must have namespace:scope:id form')
  }
  const [namespace, rawScope, rawId] = parts as [string, string, string]
  if (!validNamespace(namespace)) {
    throw new WireError('d', `invalid d namespace ${JSON.stringify(namespace)}`)
  }
  const scope = unescapeDComponent(rawScope)
  const id = unescapeDComponent(rawId)
  if (scope.length === 0) {
    throw new WireError('d', 'invalid d scope')
  }
  if (id.length === 0) {
    throw new WireError('d', 'invalid d id')
  }
  // Canonicality is checked by rebuilding, not by inspection: a d value that
  // decodes to the right parts but was encoded differently addresses a
  // different replaceable event on every relay that indexes it literally.
  if (buildDValue(namespace, scope, id) !== value) {
    throw new WireError('d', 'd value is not canonically encoded')
  }
  return { namespace, scope, id }
}

export function isHex(value: string, bytes: number): boolean {
  return value.length === bytes * 2 && /^[0-9a-fA-F]*$/.test(value)
}

export function isLowerHex(value: string, bytes: number): boolean {
  return value.length === bytes * 2 && /^[0-9a-f]*$/.test(value)
}

export function coordinateKind(value: string): number {
  const first = value.indexOf(':')
  const second = first === -1 ? -1 : value.indexOf(':', first + 1)
  if (first === -1 || second === -1) {
    throw new WireError('coordinate', 'invalid addressable coordinate')
  }
  const kindText = value.slice(0, first)
  const author = value.slice(first + 1, second)
  const d = value.slice(second + 1)
  const kind = Number(kindText)
  if (
    d.length === 0 ||
    utf8Length(d) > MAX_D_VALUE_BYTES ||
    !/^\d+$/.test(kindText) ||
    String(kind) !== kindText ||
    kind < 30000 ||
    kind >= 40000 ||
    !isHex(author, 32)
  ) {
    throw new WireError('coordinate', 'invalid addressable coordinate')
  }
  return kind
}

export function coordinateParts(value: string): { kind: number; author: string; d: string } {
  const kind = coordinateKind(value)
  const first = value.indexOf(':')
  const second = value.indexOf(':', first + 1)
  return { kind, author: value.slice(first + 1, second), d: value.slice(second + 1) }
}

export function assertRepositoryCoordinate(value: string): string {
  if (coordinateKind(value) !== KIND_REPOSITORY) {
    throw new WireError('coordinate', 'repository coordinate must use kind 30617')
  }
  return value
}

export function assertPolicyCoordinate(value: string, repository: string): string {
  const { kind, d } = coordinateParts(value)
  if (kind !== KIND_COLLABORATION_ENTITY) {
    throw new WireError('coordinate', `policy coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  }
  const parsed = parseDValue(d)
  if (parsed.namespace !== 'policy' || parsed.scope !== repository || parsed.id !== 'current') {
    throw new WireError('coordinate', 'policy coordinate must identify policy:<repository>:current')
  }
  return value
}

export function taskCheckpointDValue(repository: string, taskId: string): string {
  return buildDValue('task', repository, taskId)
}

/** A lowercase, dash/dot/underscore-inner identifier, as team policy defines it. */
export function isTeamPolicyIdentifier(value: string): boolean {
  if (value.length === 0 || utf8Length(value) > MAX_TEAM_POLICY_IDENTIFIER_BYTES) {
    return false
  }
  for (let index = 0; index < value.length; index += 1) {
    const char = value[index] as string
    if (/[a-z0-9]/.test(char)) {
      continue
    }
    if (char === '-' || char === '.' || char === '_') {
      if (index === 0 || index === value.length - 1) {
        return false
      }
      continue
    }
    return false
  }
  return true
}

function parseEntityCoordinate(coordinate: string, namespace: string, family: string): DValue {
  const { kind, d } = coordinateParts(coordinate)
  if (kind !== KIND_COLLABORATION_ENTITY) {
    throw new WireError('coordinate', `${family} coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  }
  const parsed = parseDValue(d)
  if (parsed.namespace !== namespace) {
    throw new WireError('coordinate', `${family} coordinate must use the "${namespace}" namespace`)
  }
  return parsed
}

export function parseOrganizationCoordinate(coordinate: string): {
  anchorRepository: string
  organizationId: string
} {
  const parsed = parseEntityCoordinate(coordinate, 'org', 'organization')
  assertRepositoryCoordinate(parsed.scope)
  if (!isTeamPolicyIdentifier(parsed.id)) {
    throw new WireError('coordinate', 'organization coordinate id is not a canonical identifier')
  }
  return { anchorRepository: parsed.scope, organizationId: parsed.id }
}

export function parseTeamCoordinate(coordinate: string): {
  organizationCoordinate: string
  teamId: string
} {
  const parsed = parseEntityCoordinate(coordinate, 'team', 'team')
  if (!isTeamPolicyIdentifier(parsed.id)) {
    throw new WireError('coordinate', 'team coordinate id is not a canonical identifier')
  }
  return { organizationCoordinate: parsed.scope, teamId: parsed.id }
}

export function teamAnchorRepository(teamCoordinate: string): string {
  const { organizationCoordinate } = parseTeamCoordinate(teamCoordinate)
  return parseOrganizationCoordinate(organizationCoordinate).anchorRepository
}

function scopedRepository(scope: string, family: 'workflow' | 'cycle'): string {
  const kind = coordinateKind(scope)
  if (kind === KIND_REPOSITORY) {
    return scope
  }
  if (kind === KIND_COLLABORATION_ENTITY) {
    return teamAnchorRepository(scope)
  }
  throw new WireError('coordinate', `${family} scope must be a repository or team coordinate`)
}

export function parseWorkflowConfigurationCoordinate(coordinate: string): {
  scope: string
  repository: string
} {
  const parsed = parseEntityCoordinate(coordinate, 'workflow', 'workflow configuration')
  if (parsed.id !== 'current') {
    throw new WireError('coordinate', 'workflow configuration coordinate id must be "current"')
  }
  return { scope: parsed.scope, repository: scopedRepository(parsed.scope, 'workflow') }
}

export function parseProjectCoordinate(coordinate: string): {
  type: 'project' | 'initiative'
  repository: string
  id: string
} {
  const { kind, d } = coordinateParts(coordinate)
  if (kind !== KIND_COLLABORATION_ENTITY) {
    throw new WireError('coordinate', `project coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  }
  const parsed = parseDValue(d)
  if (parsed.namespace !== 'project' && parsed.namespace !== 'initiative') {
    throw new WireError('coordinate', 'project coordinate must use the project or initiative namespace')
  }
  assertRepositoryCoordinate(parsed.scope)
  if (!isTeamPolicyIdentifier(parsed.id)) {
    throw new WireError('coordinate', 'project coordinate id is not a canonical identifier')
  }
  return { type: parsed.namespace, repository: parsed.scope, id: parsed.id }
}

export function parseCycleCoordinate(coordinate: string): {
  scope: string
  repository: string
  id: string
} {
  const parsed = parseEntityCoordinate(coordinate, 'cycle', 'cycle')
  if (!isTeamPolicyIdentifier(parsed.id)) {
    throw new WireError('coordinate', 'cycle coordinate id is not a canonical identifier')
  }
  return { scope: parsed.scope, repository: scopedRepository(parsed.scope, 'cycle'), id: parsed.id }
}
