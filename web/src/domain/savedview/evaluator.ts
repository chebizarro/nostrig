import { compareGoStrings, encodeGoJson } from '../wire/canonical-json'
import type { JsonObject } from '../wire/types'
import {
  canonicalEvaluationInput,
  digestJson,
  evaluationInputDigest,
  resolveViewDateBound,
  savedViewPayloadDigest,
  savedViewRelevanceTerms,
} from './canonical'
import {
  REASON_CYCLE_FACTS,
  REASON_GRAPH_INCOMPLETE,
  REASON_GRAPH_TARGET_UNSEEN,
  REASON_HIERARCHY_CYCLE,
  REASON_OPEN_COVERAGE_GAPS,
  REASON_PROJECT_FACTS,
  REASON_TASK_INCOMPLETE,
  REASON_TEAM_FACTS,
  REASON_TEXT_INCOMPLETE,
  SCHEMA_EVALUATION_EVIDENCE_V1,
  type EvaluationEvidence,
  type EvaluationInput,
  type EvaluationOptions,
  type EvaluationResult,
  type FactSnapshot,
  type GraphEdgeFact,
  type Group,
  type Match,
  type SavedViewV1,
  type ScopeFacts,
  type SearchDocument,
  type SearchFieldName,
  type TaskFact,
  type Truth,
  type ViewExpressionV1,
  type ViewGroupField,
  type ViewPredicateV1,
  type ViewSortField,
  type ViewSortV1,
} from './types'

const DEFAULT_SORT: ViewSortV1 = {
  field: 'updated-at',
  direction: 'desc',
  nulls: 'nulls-last',
}
const MISSING_GROUP_KEY = '(none)'
const FIELD_WEIGHTS: Readonly<Record<SearchFieldName, number>> = {
  title: 8,
  description: 4,
  design: 3,
  notes: 2,
  comments: 1,
}
const MAX_SNIPPET_CODE_POINTS = 160

interface ResolvedRange {
  from?: number
  to?: number
}

interface SortValue {
  null: boolean
  numeric: boolean
  text: string
  number: number
}

function fail(message: string): never {
  throw new Error(message)
}

function truth(value: boolean): Truth {
  return value ? 'true' : 'false'
}

function contains(values: readonly string[] | undefined, wanted: string): boolean {
  return values?.includes(wanted) ?? false
}

function sorted(values: Iterable<string>): string[] {
  return [...values].sort(compareGoStrings)
}

function encodeMatch(match: Match): JsonObject {
  return {
    task_id: match.task_id,
    score: match.score === undefined || match.score === 0 ? undefined : match.score,
    matched_fields: match.matched_fields === undefined || match.matched_fields.length === 0 ? undefined : [...match.matched_fields],
    snippet: match.snippet === undefined || match.snippet === '' ? undefined : match.snippet,
    group_keys: match.group_keys === undefined || match.group_keys.length === 0 ? undefined : [...match.group_keys],
  }
}

function encodeGroup(group: Group): JsonObject {
  return {
    key: group.key,
    missing: group.missing === true ? true : undefined,
    task_ids: [...group.task_ids],
  }
}

function encodeEvidence(evidence: EvaluationEvidence): JsonObject {
  return {
    schema: evidence.schema,
    repository: evidence.repository,
    generation_id: evidence.generation_id,
    view_coordinate: evidence.view_coordinate,
    view_event_id: evidence.view_event_id,
    view_digest: evidence.view_digest,
    evaluated_at: evidence.evaluated_at,
    time_zone: evidence.time_zone,
    task_count: evidence.task_count,
    match_count: evidence.match_count,
    unknown_count: evidence.unknown_count,
    complete: evidence.complete,
    incomplete_reasons: evidence.incomplete_reasons === undefined || evidence.incomplete_reasons.length === 0 ? undefined : [...evidence.incomplete_reasons],
    input_digest: evidence.input_digest,
    result_digest: evidence.result_digest,
  }
}

export function encodeEvaluationResult(result: EvaluationResult): JsonObject {
  return {
    matches: result.matches.map(encodeMatch),
    groups: result.groups === undefined || result.groups.length === 0 ? undefined : result.groups.map(encodeGroup),
    unknown_task_ids: result.unknown_task_ids === undefined || result.unknown_task_ids.length === 0 ? undefined : [...result.unknown_task_ids],
    truncated: result.truncated === true ? true : undefined,
    evidence: encodeEvidence(result.evidence),
  }
}

export function canonicalEvaluationEvidence(evidence: EvaluationEvidence): { json: string; digest: string } {
  const json = encodeGoJson(encodeEvidence(evidence))
  return { json, digest: digestJson(encodeEvidence(evidence)) }
}

function containsAll(document: SearchDocument, terms: readonly string[]): boolean {
  const available = new Set(document.unique_terms)
  return terms.every((term) => available.has(term))
}

function score(document: SearchDocument, terms: readonly string[]): { score: number; fields: SearchFieldName[] } {
  const query = new Set(terms)
  let total = 0
  const fields: SearchFieldName[] = []
  for (const field of document.fields) {
    let matched = false
    for (const token of field.tokens) {
      if (query.has(token)) {
        total += FIELD_WEIGHTS[field.name] ?? 0
        matched = true
      }
    }
    if (matched) fields.push(field.name)
  }
  return { score: total, fields }
}

function snippet(document: SearchDocument, fields: readonly SearchFieldName[]): string {
  const matched = new Set(fields)
  for (const field of document.fields) {
    if (!matched.has(field.name) || field.text === undefined || field.text === '') continue
    return [...field.text].slice(0, MAX_SNIPPET_CODE_POINTS).join('')
  }
  return ''
}

class Evaluator {
  readonly view: SavedViewV1
  readonly facts: FactSnapshot
  readonly at: number
  readonly tasks = new Map<string, TaskFact>()
  readonly outgoing = new Map<string, GraphEdgeFact[]>()
  readonly incoming = new Map<string, GraphEdgeFact[]>()
  readonly ranges = new Map<ViewPredicateV1, ResolvedRange>()
  readonly reasons = new Set<string>()
  private pending: Set<string> | undefined

  constructor(view: SavedViewV1, facts: FactSnapshot, at: number) {
    this.view = view
    this.facts = facts
    this.at = at
    for (const task of facts.tasks) this.tasks.set(task.task_id, task)
    for (const edge of facts.graph.edges ?? []) {
      const outgoing = this.outgoing.get(edge.source_task_id) ?? []
      outgoing.push(edge)
      this.outgoing.set(edge.source_task_id, outgoing)
      if (edge.target_is_task) {
        const incoming = this.incoming.get(edge.target) ?? []
        incoming.push(edge)
        this.incoming.set(edge.target, incoming)
      }
    }
    this.resolveRanges(view.filter)
  }

  beginTask(): void {
    this.pending = new Set()
  }

  finishUnknown(): void {
    for (const reason of this.pending ?? []) this.reasons.add(reason)
  }

  endTasks(): void {
    this.pending = undefined
  }

  private note(reason: string): void {
    this.pending?.add(reason)
  }

  private resolveRanges(node: ViewExpressionV1 | undefined): void {
    if (node === undefined) return
    if (node.kind === 'predicate' && node.predicate?.operator === 'range') {
      const predicate = node.predicate
      let from: number | undefined
      let to: number | undefined
      try {
        if (predicate.from !== undefined) from = resolveViewDateBound(predicate.from, this.at, this.view.time_zone)
        if (predicate.to !== undefined) to = resolveViewDateBound(predicate.to, this.at, this.view.time_zone)
      } catch (error) {
        fail(`${predicate.field} range: ${(error as Error).message}`)
      }
      if (from !== undefined && to !== undefined && from >= to) {
        fail(`${predicate.field} range resolves to an empty interval at this instant`)
      }
      this.ranges.set(predicate, { from, to })
    }
    for (const child of node.children ?? []) this.resolveRanges(child)
  }

  evalNode(node: ViewExpressionV1 | undefined, task: TaskFact): Truth {
    if (node === undefined) return 'true'
    if (node.kind === 'and') {
      let result: Truth = 'true'
      for (const child of node.children ?? []) {
        const childResult = this.evalNode(child, task)
        if (childResult === 'false') return 'false'
        if (childResult === 'unknown') result = 'unknown'
      }
      return result
    }
    if (node.kind === 'or') {
      let result: Truth = 'false'
      for (const child of node.children ?? []) {
        const childResult = this.evalNode(child, task)
        if (childResult === 'true') return 'true'
        if (childResult === 'unknown') result = 'unknown'
      }
      return result
    }
    if (node.kind === 'not') {
      const child = this.evalNode(node.children?.[0], task)
      return child === 'true' ? 'false' : child === 'false' ? 'true' : 'unknown'
    }
    return this.evalPredicate(node.predicate, task)
  }

  private evalPredicate(predicate: ViewPredicateV1 | undefined, task: TaskFact): Truth {
    if (predicate === undefined) return 'unknown'
    const state = task.state
    switch (predicate.field) {
      case 'status': {
        const status = state.status.trim().toLowerCase()
        return truth(status !== '' && contains(predicate.values, status))
      }
      case 'status-category':
        return truth(state.status_category !== '' && contains(predicate.values, state.status_category))
      case 'assignee':
        return this.scalarString(predicate, state.assignee)
      case 'issue-type':
        return this.scalarString(predicate, state.issue_type)
      case 'cycle':
        return this.scalarString(predicate, state.cycle_id)
      case 'team':
        return this.scalarString(predicate, state.team_id)
      case 'priority':
        if (predicate.operator === 'is-missing') return truth(state.priority === undefined)
        return truth(state.priority !== undefined && (predicate.numbers?.includes(state.priority) ?? false))
      case 'labels':
        return this.collection(predicate, state.labels)
      case 'project':
        if (predicate.operator === 'is-missing') return truth((state.project_ids?.length ?? 0) === 0)
        return this.collection(predicate, state.project_ids)
      case 'created-at':
        return this.timestamp(predicate, state.created_at)
      case 'updated-at':
        return this.timestamp(predicate, state.updated_at)
      case 'due-at':
        return this.timestamp(predicate, state.due_at)
      case 'full-text':
        if (!task.text_complete) {
          this.note(REASON_TEXT_INCOMPLETE)
          return 'unknown'
        }
        return truth(containsAll(task.document, predicate.terms ?? []))
      case 'dependency-to':
        return this.dependency(predicate, task, true)
      case 'dependency-from':
        return this.dependency(predicate, task, false)
      case 'descendant-of':
        return this.hierarchy(predicate, task.task_id, true)
      case 'ancestor-of':
        return this.hierarchy(predicate, task.task_id, false)
    }
  }

  private scalarString(predicate: ViewPredicateV1, value: string | undefined): Truth {
    if (predicate.operator === 'is-missing') return truth(value === undefined || value === '')
    return truth(value !== undefined && value !== '' && contains(predicate.values, value))
  }

  private collection(predicate: ViewPredicateV1, values: readonly string[] | undefined): Truth {
    const entries = values ?? []
    if (predicate.operator === 'is-missing') return truth(entries.length === 0)
    if (predicate.operator === 'contains-all') {
      for (const wanted of predicate.values ?? []) if (!entries.includes(wanted)) return 'false'
      return truth(entries.length !== 0)
    }
    for (const wanted of predicate.values ?? []) if (entries.includes(wanted)) return 'true'
    return 'false'
  }

  private timestamp(predicate: ViewPredicateV1, value: number | undefined): Truth {
    if (predicate.operator === 'is-missing') return truth(value === undefined)
    if (value === undefined) return 'false'
    const range = this.ranges.get(predicate)
    if (range?.from !== undefined && value < range.from) return 'false'
    if (range?.to !== undefined && value >= range.to) return 'false'
    return 'true'
  }

  private dependency(predicate: ViewPredicateV1, task: TaskFact, outgoing: boolean): Truth {
    const targets = new Set(predicate.values ?? [])
    const relations = new Set(predicate.relations ?? [])
    let frontier = [task.task_id]
    const visited = new Set(frontier)
    for (let depth = 0; depth < (predicate.depth ?? 0) && frontier.length !== 0; depth += 1) {
      const next: string[] = []
      for (const node of frontier) {
        const edges = (outgoing ? this.outgoing : this.incoming).get(node) ?? []
        for (const edge of edges) {
          if (!relations.has(edge.relation)) continue
          const neighbour = outgoing ? edge.target : edge.source_task_id
          if (targets.has(neighbour)) return 'true'
          if (outgoing && !edge.target_is_task) continue
          if (visited.has(neighbour)) continue
          visited.add(neighbour)
          next.push(neighbour)
        }
      }
      frontier = next.sort(compareGoStrings)
    }
    if (!this.facts.graph.complete) {
      this.note(REASON_GRAPH_INCOMPLETE)
      return 'unknown'
    }
    return 'false'
  }

  private hierarchy(predicate: ViewPredicateV1, taskId: string, descendant: boolean): Truth {
    if (descendant) {
      return this.walkAncestors(taskId, predicate.depth ?? 0, (ancestor) => contains(predicate.values, ancestor))
    }
    let result: Truth = 'false'
    for (const value of predicate.values ?? []) {
      const walked = this.walkAncestors(value, predicate.depth ?? 0, (ancestor) => ancestor === taskId)
      if (walked === 'true') return 'true'
      if (walked === 'unknown') result = 'unknown'
    }
    return result
  }

  private walkAncestors(start: string, depth: number, hit: (ancestor: string) => boolean): Truth {
    let current = this.tasks.get(start)
    if (current === undefined) {
      this.note(REASON_GRAPH_TARGET_UNSEEN)
      return 'unknown'
    }
    const visited = new Set([start])
    for (let step = 0; step < depth; step += 1) {
      const parent = current.state.parent_id ?? ''
      if (parent === '') return 'false'
      if (hit(parent)) return 'true'
      if (visited.has(parent)) {
        this.note(REASON_HIERARCHY_CYCLE)
        return 'unknown'
      }
      visited.add(parent)
      current = this.tasks.get(parent)
      if (current === undefined) {
        this.note(REASON_GRAPH_TARGET_UNSEEN)
        return 'unknown'
      }
    }
    return 'false'
  }

  notePresentationFacts(): void {
    const families = new Set<string>()
    this.walkPredicates(this.view.filter, (predicate) => {
      if (predicate.field === 'project') families.add(REASON_PROJECT_FACTS)
      if (predicate.field === 'cycle') families.add(REASON_CYCLE_FACTS)
      if (predicate.field === 'team') families.add(REASON_TEAM_FACTS)
    })
    for (const key of this.view.sort ?? []) this.noteSortFamily(key.field, families)
    if (this.view.group !== undefined) this.noteGroupFamily(this.view.group.field, families)
    const facts: readonly [string, ScopeFacts][] = [
      [REASON_PROJECT_FACTS, this.facts.projects],
      [REASON_CYCLE_FACTS, this.facts.cycles],
      [REASON_TEAM_FACTS, this.facts.teams],
    ]
    for (const [reason, scope] of facts) if (families.has(reason) && !scope.complete) this.reasons.add(reason)
  }

  private walkPredicates(node: ViewExpressionV1 | undefined, visit: (predicate: ViewPredicateV1) => void): void {
    if (node === undefined) return
    if (node.kind === 'predicate' && node.predicate !== undefined) visit(node.predicate)
    for (const child of node.children ?? []) this.walkPredicates(child, visit)
  }

  private noteSortFamily(field: ViewSortField, families: Set<string>): void {
    if (field === 'project') families.add(REASON_PROJECT_FACTS)
    if (field === 'cycle') families.add(REASON_CYCLE_FACTS)
    if (field === 'team') families.add(REASON_TEAM_FACTS)
  }

  private noteGroupFamily(field: ViewGroupField, families: Set<string>): void {
    if (field === 'project') families.add(REASON_PROJECT_FACTS)
    if (field === 'cycle') families.add(REASON_CYCLE_FACTS)
    if (field === 'team') families.add(REASON_TEAM_FACTS)
  }

  sortMatches(matches: Match[]): void {
    const keys = this.view.sort === undefined || this.view.sort.length === 0 ? [DEFAULT_SORT] : this.view.sort
    matches.sort((left, right) => {
      for (const key of keys) {
        const comparison = this.compareSortValues(this.sortValue(key.field, left), this.sortValue(key.field, right), key)
        if (comparison !== 0) return comparison
      }
      return compareGoStrings(left.task_id, right.task_id)
    })
  }

  private sortValue(field: ViewSortField, match: Match): SortValue {
    const state = this.tasks.get(match.task_id)?.state
    if (state === undefined) return this.nullValue()
    switch (field) {
      case 'relevance': return this.numberValue(match.score)
      case 'title': return this.textValue(state.title)
      case 'status': return this.textValue(state.status)
      case 'status-category': return this.textValue(state.status_category)
      case 'assignee': return this.textValue(state.assignee)
      case 'priority': return this.numberValue(state.priority)
      case 'created-at': return this.numberValue(state.created_at)
      case 'updated-at': return this.numberValue(state.updated_at)
      case 'due-at': return this.numberValue(state.due_at)
      case 'project': {
        const projects = [...(state.project_ids ?? [])].sort(compareGoStrings)
        return this.textValue(projects[0])
      }
      case 'cycle': return this.textValue(state.cycle_id)
      case 'team': return this.textValue(state.team_id)
      case 'task-id': return this.textValue(match.task_id)
    }
  }

  private nullValue(): SortValue {
    return { null: true, numeric: false, text: '', number: 0 }
  }

  private textValue(value: string | undefined): SortValue {
    return value === undefined || value === '' ? this.nullValue() : { null: false, numeric: false, text: value, number: 0 }
  }

  private numberValue(value: number | undefined): SortValue {
    return value === undefined ? this.nullValue() : { null: false, numeric: true, text: '', number: value }
  }

  private compareSortValues(left: SortValue, right: SortValue, key: ViewSortV1): number {
    if (left.null && right.null) return 0
    if (left.null) return key.nulls === 'nulls-first' ? -1 : 1
    if (right.null) return key.nulls === 'nulls-first' ? 1 : -1
    let comparison = 0
    if (left.numeric || right.numeric) comparison = left.number < right.number ? -1 : left.number > right.number ? 1 : 0
    else comparison = compareGoStrings(left.text, right.text)
    return key.direction === 'desc' ? -comparison : comparison
  }

  buildGroups(matches: Match[]): Group[] | undefined {
    if (this.view.group === undefined) return undefined
    const ordered: string[] = []
    const buckets = new Map<string, Group>()
    for (const match of matches) {
      const { keys, missing } = this.groupKeys(match.task_id)
      match.group_keys = keys
      for (const key of keys) {
        let bucket = buckets.get(key)
        if (bucket === undefined) {
          bucket = { key, missing: missing ? true : undefined, task_ids: [] }
          buckets.set(key, bucket)
          ordered.push(key)
        }
        bucket.task_ids.push(match.task_id)
      }
    }
    ordered.sort((leftKey, rightKey) => {
      const left = buckets.get(leftKey) as Group
      const right = buckets.get(rightKey) as Group
      if ((left.missing ?? false) !== (right.missing ?? false)) return right.missing === true ? -1 : 1
      const comparison = compareGoStrings(left.key, right.key)
      return this.view.group?.direction === 'desc' ? -comparison : comparison
    })
    return ordered.map((key) => buckets.get(key) as Group)
  }

  private groupKeys(taskId: string): { keys: string[]; missing: boolean } {
    const state = this.tasks.get(taskId)?.state
    if (state === undefined) return { keys: [MISSING_GROUP_KEY], missing: true }
    const scalar = (value: string | undefined): { keys: string[]; missing: boolean } => {
      return value === undefined || value === ''
        ? { keys: [MISSING_GROUP_KEY], missing: true }
        : { keys: [value], missing: false }
    }
    switch (this.view.group?.field) {
      case 'status': return scalar(state.status)
      case 'status-category': return scalar(state.status_category)
      case 'assignee': return scalar(state.assignee)
      case 'issue-type': return scalar(state.issue_type)
      case 'cycle': return scalar(state.cycle_id)
      case 'team': return scalar(state.team_id)
      case 'priority': return state.priority === undefined ? scalar(undefined) : scalar(String(state.priority))
      case 'project': {
        const projects = [...(state.project_ids ?? [])].sort(compareGoStrings)
        return projects.length === 0 ? scalar(undefined) : { keys: projects, missing: false }
      }
      default: return scalar(undefined)
    }
  }
}

export function evaluate(input: EvaluationInput, options: EvaluationOptions = {}): EvaluationResult {
  const canonical = canonicalEvaluationInput(input)
  const view = canonical.view
  if (view.action === 'delete') fail('a deleted saved view has no results')
  if (canonical.facts.repository !== view.repository) {
    fail(`fact snapshot is for repository ${canonical.facts.repository}, not ${view.repository}`)
  }
  if (canonical.view_event_id === '') fail('evaluation must name the view revision it answers')
  if (!Number.isSafeInteger(canonical.evaluated_at) || canonical.evaluated_at <= 0) {
    fail('evaluation requires an explicit evaluation instant')
  }
  const limit = options.limit ?? 0
  if (!Number.isSafeInteger(limit) || limit < 0) fail('limit must not be negative')

  const evaluator = new Evaluator(view, canonical.facts, canonical.evaluated_at)
  const relevanceTerms = savedViewRelevanceTerms(view)
  const matches: Match[] = []
  const unknown: string[] = []
  let considered = 0
  for (const task of canonical.facts.tasks) {
    if (task.state.deleted_at !== undefined) continue
    considered += 1
    if (!task.complete) {
      evaluator.reasons.add(REASON_TASK_INCOMPLETE)
      unknown.push(task.task_id)
      continue
    }
    evaluator.beginTask()
    const result = evaluator.evalNode(view.filter, task)
    if (result === 'true') {
      const match: Match = { task_id: task.task_id }
      if (relevanceTerms !== undefined) {
        const scored = score(task.document, relevanceTerms)
        // Keep zero internally: Go omits it only when encoding Match, but a
        // relevance sort still treats score zero as a present numeric value.
        match.score = scored.score
        if (scored.fields.length !== 0) {
          match.matched_fields = scored.fields
          const text = snippet(task.document, scored.fields)
          match.snippet = text === '' ? undefined : text
        }
      }
      matches.push(match)
    } else if (result === 'unknown') {
      evaluator.finishUnknown()
      unknown.push(task.task_id)
    }
  }
  evaluator.endTasks()
  evaluator.notePresentationFacts()
  if ((canonical.facts.open_gaps?.length ?? 0) !== 0) evaluator.reasons.add(REASON_OPEN_COVERAGE_GAPS)

  const reasons = sorted(evaluator.reasons)
  const complete = unknown.length === 0 && reasons.length === 0
  if (!complete && options.allow_incomplete !== true) {
    fail(`saved view evaluation evidence is incomplete: ${reasons.join(',')}`)
  }

  evaluator.sortMatches(matches)
  const total = matches.length
  const truncated = limit > 0 && matches.length > limit
  const page = truncated ? matches.slice(0, limit) : matches
  const groups = evaluator.buildGroups(page)
  unknown.sort(compareGoStrings)

  const resultDigest = digestJson({
    matches: page.map(encodeMatch),
    groups: groups === undefined ? null : groups.map(encodeGroup),
    unknown_task_ids: unknown.length === 0 ? null : [...unknown],
    truncated,
  })
  const evidence: EvaluationEvidence = {
    schema: SCHEMA_EVALUATION_EVIDENCE_V1,
    repository: view.repository,
    generation_id: canonical.facts.generation_id,
    view_coordinate: view.view_coordinate,
    view_event_id: canonical.view_event_id,
    view_digest: savedViewPayloadDigest(view),
    evaluated_at: canonical.evaluated_at,
    time_zone: view.time_zone,
    task_count: considered,
    match_count: total,
    unknown_count: unknown.length,
    complete,
    incomplete_reasons: reasons.length === 0 ? undefined : reasons,
    input_digest: evaluationInputDigest(canonical),
    result_digest: resultDigest,
  }
  return {
    matches: page,
    groups: groups === undefined || groups.length === 0 ? undefined : groups,
    unknown_task_ids: unknown.length === 0 ? undefined : unknown,
    truncated: truncated ? true : undefined,
    evidence,
  }
}

