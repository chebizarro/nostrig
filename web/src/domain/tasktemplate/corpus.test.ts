import { describe, expect, it } from 'vitest'
import { loadCorpus } from '../../test/corpus'
import { expectGoCanonicalEqual } from '../../test/canonical-match'
import { encodeGoJson } from '../wire/canonical-json'
import type { JsonValue } from '../wire/types'
import {
  decodeIntakeRequest,
  decodeIssueInstantiationInput,
  decodeProjectInstantiationInput,
  decodeRecurrenceRequest,
  decodeTemplateRevisionResult,
} from './decode'
import {
  encodeFormValidation,
  encodeIssueInstantiation,
  encodeIssueInstantiationInput,
  encodeProjectInstantiation,
  encodeProjectInstantiationInput,
  encodeRecurrencePlan,
  encodeRecurrenceRequest,
} from './encode'
import { instantiateIssue, instantiateProject } from './instantiate'
import { validateIntakeForm } from './form'
import { evaluateRecurrence } from './recurrence'
import { REASON_STATE_DISABLED, REASON_WORKFLOW_INCOMPLETE, TemplateRefusal } from './types'

/**
 * The complete Go task-template corpus, evaluated here and compared byte for
 * byte.
 *
 * The vectors are read out of `internal/tasktemplate/testdata/v1` rather than
 * copied, so regenerating them in Go and forgetting to update this port fails
 * the web build. Each file carries a whole question and the exact answer Go
 * produced -- including the digests Go took over its own encoding of that
 * question -- so a result that is semantically plausible but byte-different is a
 * failure, which is the only arrangement in which "the browser runs the same
 * semantics" means anything.
 */

const VECTORS = [
  'form-conforms-with-derived-default',
  'form-incomplete-without-the-pinned-revision',
  'form-invalid-enum',
  'issue-defaults-and-provenance',
  'issue-override-precedence',
  'issue-refused-on-disabled-state',
  'issue-refused-on-incomplete-workflow-evidence',
  'project-prefill',
  'recurrence-across-a-spring-forward-gap',
  'recurrence-catch-up',
  'recurrence-latest-only-after-an-outage',
  'recurrence-monthly-skips-absent-days',
] as const

interface Vector {
  readonly name: string
  readonly about: string
  readonly kind: string
  readonly issue?: unknown
  readonly project?: unknown
  readonly form?: { readonly revision: unknown; readonly request: unknown }
  readonly recurrence?: unknown
  readonly error?: string
  readonly issue_result?: JsonValue
  readonly project_result?: JsonValue
  readonly form_result?: JsonValue
  readonly recurrence_result?: JsonValue
}

/** The stored file as ordinary values: number literals resolved, order intact. */
function reify(value: JsonValue): unknown {
  return JSON.parse(encodeGoJson(value)) as unknown
}

const corpus = new Map<string, { vector: Vector; raw: JsonValue }>(
  loadCorpus('tasktemplate').map((file) => [
    file.name.replace(/\.json$/, ''),
    { vector: reify(file.value) as Vector, raw: file.value },
  ]),
)

function vector(name: string): { vector: Vector; raw: JsonValue } {
  const found = corpus.get(name)
  if (found === undefined) {
    throw new Error(`missing task-template corpus ${name}`)
  }
  return found
}

function storedField(raw: JsonValue, key: string): JsonValue | undefined {
  return (raw as Record<string, JsonValue | undefined>)[key]
}

/**
 * Evaluates one vector and returns what Go recorded for it: either the answer's
 * encoding or the exact refusal message.
 */
function evaluate(candidate: Vector): { answer?: JsonValue; error?: string; field: string } {
  try {
    switch (candidate.kind) {
      case 'instantiate-issue':
        return {
          answer: encodeIssueInstantiation(instantiateIssue(decodeIssueInstantiationInput(candidate.issue))),
          field: 'issue_result',
        }
      case 'instantiate-project':
        return {
          answer: encodeProjectInstantiation(
            instantiateProject(decodeProjectInstantiationInput(candidate.project)),
          ),
          field: 'project_result',
        }
      case 'intake-form': {
        const form = candidate.form
        if (form === undefined) {
          throw new Error('an intake-form vector must carry a form')
        }
        return {
          answer: encodeFormValidation(
            validateIntakeForm(
              decodeTemplateRevisionResult(form.revision, 'form.revision'),
              decodeIntakeRequest(form.request),
            ),
          ),
          field: 'form_result',
        }
      }
      case 'recurrence':
        return {
          answer: encodeRecurrencePlan(evaluateRecurrence(decodeRecurrenceRequest(candidate.recurrence))),
          field: 'recurrence_result',
        }
      default:
        throw new Error(`vector names unknown kind ${candidate.kind}`)
    }
  } catch (error) {
    if (error instanceof TemplateRefusal) {
      return { error: error.message, field: 'error' }
    }
    throw error
  }
}

/** The question, re-encoded from this port's own decoded structures. */
function reencodeQuestion(candidate: Vector): { encoded: JsonValue; stored: string } | undefined {
  switch (candidate.kind) {
    case 'instantiate-issue':
      return { encoded: encodeIssueInstantiationInput(decodeIssueInstantiationInput(candidate.issue)), stored: 'issue' }
    case 'instantiate-project':
      return {
        encoded: encodeProjectInstantiationInput(decodeProjectInstantiationInput(candidate.project)),
        stored: 'project',
      }
    case 'recurrence':
      return { encoded: encodeRecurrenceRequest(decodeRecurrenceRequest(candidate.recurrence)), stored: 'recurrence' }
    default:
      return undefined
  }
}

describe('the complete Go task-template corpus', () => {
  it('reads every vector the Go package owns, and no others', () => {
    expect([...corpus.keys()].sort()).toEqual([...VECTORS].sort())
  })

  it.each(VECTORS)('%s reproduces the frozen answer byte for byte', (name) => {
    const { vector: candidate, raw } = vector(name)
    expect(candidate.about, `${name} must say what it proves`).not.toBe('')

    // A question this port decodes and re-encodes must be the bytes Go hashed.
    // Every `input_digest` in the corpus is a SHA-256 over exactly these bytes,
    // so this assertion is what makes the digest comparisons below meaningful
    // rather than circular.
    const question = reencodeQuestion(candidate)
    if (question !== undefined) {
      expectGoCanonicalEqual(question.encoded, storedField(raw, question.stored), `${name} ${question.stored}`)
    }

    const evaluated = evaluate(candidate)
    if (evaluated.error !== undefined) {
      expect(candidate.error, `${name} refused where Go answered`).toBe(evaluated.error)
      return
    }
    expect(candidate.error, `${name} answered where Go refused`).toBeUndefined()
    expectGoCanonicalEqual(evaluated.answer, storedField(raw, evaluated.field), `${name} ${evaluated.field}`)
  })

  it('covers all four evaluators', () => {
    const kinds = new Set([...corpus.values()].map((entry) => entry.vector.kind))
    expect([...kinds].sort()).toEqual([
      'instantiate-issue',
      'instantiate-project',
      'intake-form',
      'recurrence',
    ])
  })

  it('refuses with the stable reason code, not only the frozen message', () => {
    // The message is frozen evidence; the code is the contract a caller acts on.
    // Both are checked, because a port that reproduced the sentence while
    // reporting a different reason would pass a text comparison and still be
    // wrong.
    const refusals: readonly (readonly [string, string])[] = [
      ['issue-refused-on-disabled-state', REASON_STATE_DISABLED],
      ['issue-refused-on-incomplete-workflow-evidence', REASON_WORKFLOW_INCOMPLETE],
    ]
    for (const [name, reason] of refusals) {
      const { vector: candidate } = vector(name)
      let caught: unknown
      try {
        instantiateIssue(decodeIssueInstantiationInput(candidate.issue))
      } catch (error) {
        caught = error
      }
      expect(caught, `${name} must refuse`).toBeInstanceOf(TemplateRefusal)
      expect((caught as TemplateRefusal).reason, name).toBe(reason)
      expect((caught as TemplateRefusal).message, name).toBe(candidate.error)
    }
  })
})
