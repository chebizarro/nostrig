import { parseStrictJson } from '../wire/canonical-json'
import { isPlainObject } from '../wire/strict-json'

/**
 * Deliberately partial readers for entity payloads.
 *
 * Work item 2 stores a collaboration entity's `data` verbatim and validates only
 * the envelope, because each family has its own closed schema and its own
 * reference validator, and those arrive with the features that need them. The
 * foundation views need a name and a couple of display fields, so they read
 * exactly those -- and say so.
 *
 * The important property is that nothing here *claims* the payload is valid. A
 * missing or wrong-typed field yields `null`, the view renders the coordinate
 * instead, and no code downstream can mistake a partially-read entity for a
 * fully-validated one.
 */

export interface PartialRead<T> {
  readonly value: T
  /** False when a field the view wanted was absent or the wrong type. */
  readonly complete: boolean
}

function readString(source: Record<string, unknown>, key: string): string | null {
  const value = source[key]
  return typeof value === 'string' && value.length !== 0 ? value : null
}

function payload(data: string): Record<string, unknown> | null {
  try {
    const decoded = parseStrictJson(data)
    return isPlainObject(decoded) ? decoded : null
  } catch {
    return null
  }
}

export interface ProjectDisplayFacts {
  readonly name: string | null
  readonly description: string | null
  readonly status: string | null
  readonly health: string | null
  readonly variant: string | null
}

export function readProjectDisplayFacts(data: string): PartialRead<ProjectDisplayFacts> {
  const source = payload(data)
  if (source === null) {
    return {
      value: { name: null, description: null, status: null, health: null, variant: null },
      complete: false,
    }
  }
  const value: ProjectDisplayFacts = {
    name: readString(source, 'name'),
    description: readString(source, 'description'),
    status: readString(source, 'status'),
    health: readString(source, 'health'),
    variant: readString(source, 'variant'),
  }
  return { value, complete: value.name !== null }
}

export interface CycleDisplayFacts {
  readonly name: string | null
  readonly description: string | null
  readonly startDate: string | null
  /** Exclusive: a cycle ending 2026-09-14 contains no work dated that day. */
  readonly endDate: string | null
  readonly timeZone: string | null
}

export function readCycleDisplayFacts(data: string): PartialRead<CycleDisplayFacts> {
  const source = payload(data)
  if (source === null) {
    return {
      value: { name: null, description: null, startDate: null, endDate: null, timeZone: null },
      complete: false,
    }
  }
  const value: CycleDisplayFacts = {
    name: readString(source, 'name'),
    description: readString(source, 'description'),
    startDate: readString(source, 'start_date'),
    endDate: readString(source, 'end_date'),
    timeZone: readString(source, 'time_zone'),
  }
  return { value, complete: value.name !== null && value.startDate !== null && value.endDate !== null }
}

export interface WorkflowStateFacts {
  readonly id: string
  readonly name: string
  readonly category: string
  readonly disabled: boolean
}

export interface WorkflowFacts {
  readonly initialStateId: string | null
  readonly states: readonly WorkflowStateFacts[]
}

/**
 * The board's column definition.
 *
 * Column *order* comes from the signed configuration, not from an alphabetical
 * sort: a workflow is an ordered pipeline, and reordering it in the client would
 * present a different process than the repository actually runs.
 */
export function readWorkflowFacts(data: string): PartialRead<WorkflowFacts> {
  const source = payload(data)
  if (source === null) {
    return { value: { initialStateId: null, states: [] }, complete: false }
  }
  const rawStates = source['states']
  if (!Array.isArray(rawStates)) {
    return { value: { initialStateId: readString(source, 'initial_state_id'), states: [] }, complete: false }
  }
  const states: WorkflowStateFacts[] = []
  let complete = true
  for (const entry of rawStates) {
    if (!isPlainObject(entry)) {
      complete = false
      continue
    }
    const id = readString(entry, 'id')
    const name = readString(entry, 'name')
    const category = readString(entry, 'category')
    if (id === null || name === null || category === null) {
      complete = false
      continue
    }
    states.push({ id, name, category, disabled: entry['disabled'] === true })
  }
  return { value: { initialStateId: readString(source, 'initial_state_id'), states }, complete }
}
