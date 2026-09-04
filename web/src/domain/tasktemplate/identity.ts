import {
  KIND_COLLABORATION_ENTITY,
  KIND_REPOSITORY,
  assertRepositoryCoordinate,
  buildDValue,
  coordinateKind,
  coordinateParts,
  isLowerHex,
  parseDValue,
  teamAnchorRepository,
} from '../protocol/coordinates'
import { goByteLength, goTrimSpace } from './go'
import {
  MAX_TEMPLATE_IDENTIFIER_BYTES,
  MAX_TEMPLATE_NAME_BYTES,
  MAX_INTAKE_FORM_KEY_BYTES,
} from './types'

/**
 * Template identity: names, scopes, and the one coordinate a revision is pinned
 * by.
 *
 * These rules are shared with team policy on purpose, because a template scope
 * may nest a team coordinate -- two vocabularies that disagreed about what a
 * canonical name is would make one coordinate parse two ways.
 */

const TEMPLATE_NAMESPACE = 'template'

export function isLowerHexId(value: string): boolean {
  return isLowerHex(value, 32)
}

/** `teamPolicyIdentifier`: lowercase, with inner dashes, dots, or underscores. */
export function isTemplateIdentifier(value: string): boolean {
  if (value === '' || goByteLength(value) > MAX_TEMPLATE_IDENTIFIER_BYTES) {
    return false
  }
  for (let index = 0; index < value.length; index += 1) {
    const character = value[index] as string
    if (/[a-z0-9]/.test(character)) {
      continue
    }
    if (character === '-' || character === '.' || character === '_') {
      if (index === 0 || index === value.length - 1) {
        return false
      }
      continue
    }
    return false
  }
  return true
}

/** `templateDisplayName`: trimmed, non-empty, no control characters. */
export function isTemplateDisplayName(value: string): boolean {
  if (value === '' || goByteLength(value) > MAX_TEMPLATE_NAME_BYTES) {
    return false
  }
  if (value !== goTrimSpace(value) || !isValidUtf8(value)) {
    return false
  }
  return !/[\0\r\n\t]/.test(value)
}

/** `intakeText`: trimmed, non-empty, valid UTF-8, no NUL, within a byte bound. */
export function isTemplateText(value: string, maxBytes: number): boolean {
  if (value === '' || goByteLength(value) > maxBytes) {
    return false
  }
  if (value !== goTrimSpace(value) || !isValidUtf8(value)) {
    return false
  }
  return !value.includes('\0')
}

/** `intakeFormKey`: a machine-readable lowercase key. */
export function isIntakeFormKey(value: string): boolean {
  if (value === '' || goByteLength(value) > MAX_INTAKE_FORM_KEY_BYTES) {
    return false
  }
  for (let index = 0; index < value.length; index += 1) {
    const character = value[index] as string
    if (/[a-z0-9]/.test(character)) {
      continue
    }
    if (character === '-' || character === '_' || character === '.') {
      if (index === 0 || index === value.length - 1) {
        return false
      }
      continue
    }
    return false
  }
  return true
}

/**
 * `utf8.ValidString`.
 *
 * A JavaScript string holds UTF-16 code units, so the only way it fails to be
 * valid UTF-8 is an unpaired surrogate -- which is exactly the case Go would
 * reject, and exactly the case an encoder would silently replace with U+FFFD.
 */
export function isValidUtf8(value: string): boolean {
  for (let index = 0; index < value.length; index += 1) {
    const code = value.charCodeAt(index)
    if (code >= 0xd800 && code <= 0xdbff) {
      const next = index + 1 < value.length ? value.charCodeAt(index + 1) : 0
      if (next < 0xdc00 || next > 0xdfff) {
        return false
      }
      index += 1
      continue
    }
    if (code >= 0xdc00 && code <= 0xdfff) {
      return false
    }
  }
  return true
}

/** The canonical entity scope of a repository/team pair. */
export function templateScope(repository: string, team: string | undefined): string {
  try {
    assertRepositoryCoordinate(repository)
  } catch (error) {
    throw new Error(`template repository: ${messageOf(error)}`)
  }
  if (team === undefined || goTrimSpace(team) === '') {
    return repository
  }
  let anchor: string
  try {
    anchor = teamAnchorRepository(team)
  } catch (error) {
    throw new Error(`template team: ${messageOf(error)}`)
  }
  if (anchor !== repository) {
    throw new Error(`template team is not anchored in repository ${repository}`)
  }
  return team
}

export interface TemplateAnchor {
  readonly repository: string
  readonly team: string
}

/** Decomposes a template scope into its anchor repository and its team, if any. */
export function templateAnchor(scope: string): TemplateAnchor {
  let kind: number
  try {
    kind = coordinateKind(scope)
  } catch (error) {
    throw new Error(`template scope: ${messageOf(error)}`)
  }
  if (kind === KIND_REPOSITORY) {
    return { repository: scope, team: '' }
  }
  if (kind === KIND_COLLABORATION_ENTITY) {
    try {
      return { repository: teamAnchorRepository(scope), team: scope }
    } catch (error) {
      throw new Error(`template scope: ${messageOf(error)}`)
    }
  }
  throw new Error('template scope must be a repository or team coordinate')
}

/** `template:<encoded-scope>:<template-id>`. */
export function templateDValue(scope: string, templateId: string): string {
  templateAnchor(scope)
  if (!isTemplateIdentifier(templateId)) {
    throw new Error(
      `template id must be a canonical lowercase identifier no longer than ${MAX_TEMPLATE_IDENTIFIER_BYTES} bytes`,
    )
  }
  return buildDValue(TEMPLATE_NAMESPACE, scope, templateId)
}

export interface ParsedTemplateCoordinate {
  readonly author: string
  readonly scope: string
  readonly repository: string
  readonly team: string
  readonly templateId: string
}

/**
 * Decomposes a template coordinate.
 *
 * The author participates in the coordinate, so two signers publishing the same
 * template id publish two templates -- which is why an instantiation pins the
 * coordinate rather than the id.
 */
export function parseTemplateCoordinate(coordinate: string): ParsedTemplateCoordinate {
  const { kind, author, d } = coordinateParts(coordinate)
  if (kind !== KIND_COLLABORATION_ENTITY) {
    throw new Error(`template coordinate must use kind ${KIND_COLLABORATION_ENTITY}`)
  }
  const parsed = parseDValue(d)
  if (parsed.namespace !== TEMPLATE_NAMESPACE) {
    throw new Error('template coordinate must use the "template" namespace')
  }
  const anchor = templateAnchor(parsed.scope)
  if (!isTemplateIdentifier(parsed.id)) {
    throw new Error('template coordinate id must be a canonical lowercase identifier')
  }
  if (!isLowerHexId(author)) {
    throw new Error('template coordinate author must be a lowercase public key')
  }
  return {
    author,
    scope: parsed.scope,
    repository: anchor.repository,
    team: anchor.team,
    templateId: parsed.id,
  }
}

export function isTemplateCoordinate(coordinate: string): boolean {
  try {
    parseTemplateCoordinate(coordinate)
    return true
  } catch {
    return false
  }
}

export function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error)
}
