import { WireError, isHex64 } from './types'

/**
 * Strict, closed decoding helpers.
 *
 * Every one of these refuses rather than coerces. A relay is an untrusted
 * source: a field that is the wrong type is a fact about the event, not a value
 * to be repaired, and silently repairing it is how a browser ends up holding a
 * task state no signer ever authorised.
 */

export function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

export function requireObject(value: unknown, path: string): Record<string, unknown> {
  if (!isPlainObject(value)) {
    throw new WireError(path, 'expected an object')
  }
  return value
}

export function requireString(value: unknown, path: string): string {
  if (typeof value !== 'string') {
    throw new WireError(path, 'expected a string')
  }
  return value
}

export function optionalString(value: unknown, path: string): string | undefined {
  if (value === undefined || value === null) {
    return undefined
  }
  return requireString(value, path)
}

export function requireInteger(value: unknown, path: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value)) {
    throw new WireError(path, 'expected an integer within the safe range')
  }
  return value
}

export function optionalInteger(value: unknown, path: string): number | undefined {
  if (value === undefined || value === null) {
    return undefined
  }
  return requireInteger(value, path)
}

export function requireBoolean(value: unknown, path: string): boolean {
  if (typeof value !== 'boolean') {
    throw new WireError(path, 'expected a boolean')
  }
  return value
}

export function requireArray(value: unknown, path: string): unknown[] {
  if (!Array.isArray(value)) {
    throw new WireError(path, 'expected an array')
  }
  return value
}

export function optionalStringArray(value: unknown, path: string): string[] | undefined {
  if (value === undefined || value === null) {
    return undefined
  }
  return requireArray(value, path).map((entry, index) => requireString(entry, `${path}[${index}]`))
}

export function decodeHexId(value: unknown, path: string): string {
  const text = requireString(value, path)
  if (!isHex64(text)) {
    throw new WireError(path, 'expected a lowercase 64-character hex identifier')
  }
  return text
}

/**
 * Refuses fields the closed schema does not name. Go's decoders are configured
 * with `DisallowUnknownFields` for the same reason: an unrecognised field means
 * this peer does not understand the event, and pretending otherwise would make
 * the browser's answer quietly differ from every other implementation's.
 */
export function rejectUnknownFields(
  source: Record<string, unknown>,
  known: readonly string[],
  path: string,
): void {
  const allowed = new Set(known)
  for (const key of Object.keys(source)) {
    if (!allowed.has(key)) {
      throw new WireError(path, `unknown field ${JSON.stringify(key)}`)
    }
  }
}
