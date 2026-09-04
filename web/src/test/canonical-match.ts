import { expect } from 'vitest'
import { encodeGoJson } from '../domain/wire/canonical-json'
import type { JsonValue } from '../domain/wire/types'

/**
 * Asserts byte equality in the Go encoding.
 *
 * Both sides are run through the same encoder rather than compared as parsed
 * trees, so field presence, field order, string escaping, and integer form all
 * have to agree -- not merely the values a lenient reader would recover.
 */
export function expectGoCanonicalEqual(
  actual: JsonValue | undefined,
  expected: JsonValue | undefined,
  context: string,
): void {
  const actualBytes = encodeGoJson(actual)
  const expectedBytes = encodeGoJson(expected)
  if (actualBytes !== expectedBytes) {
    expect(
      { context, canonical: actualBytes },
      `${context} diverged from the Go corpus`,
    ).toEqual({ context, canonical: expectedBytes })
  }
}
