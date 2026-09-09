import { compareGoStrings, encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import type { JsonObject } from '../wire/types'
import { isPadmeBucket, MIN_PADME_ATTACHMENT_SIZE } from '../protocol/padme'

export const CURRENT_SCHEMA = 'cascadia.task-state.v2'

export interface DependencyDocument {
  issue_id: string
  depends_on_id: string
  type: string
  created_at?: string
  created_by?: string
  metadata?: string
}

export interface CommentDocument {
  id: string
  issue_id: string
  author?: string
  text: string
  created_at?: string
}

export interface ArtifactDocument {
  kind?: string
  url: string
  sha256: string
  media_type?: string
  size_bytes?: number
  name?: string
  reference?: string
  expires_at?: number
}

export interface CheckpointDocument {
  id: string
  actor?: string
  status?: string
  summary: string
  created_at?: string
  evidence?: ArtifactDocument[]
}

export interface ReviewDocument {
  required?: boolean
  requirements?: string[]
  reviewer?: string
  state?: string
}

export interface QualityGateDocument {
  required?: boolean
  state?: string
  source?: string
  reason?: string
  checked_at?: string
  evidence?: ArtifactDocument[]
}

export interface ExecutionDocument {
  id: string
  agent?: string
  agent_session?: string
  status?: string
  started_at?: string
  ended_at?: string
  branch?: string
  commits?: string[]
  patches?: ArtifactDocument[]
  pull_requests?: string[]
  evidence?: ArtifactDocument[]
  status_reason?: string
}

export interface AgentSessionDocument {
  id: string
  agent?: string
  status?: string
  started_at?: string
  ended_at?: string
  transcript?: ArtifactDocument
}

export interface IssueDocument {
  schema_version?: string
  _type?: string
  id: string
  title: string
  description?: string
  status: string
  /** Go's custom marshaler emits this as a numeric field at the end. */
  priority?: string
  issue_type?: string
  assignee?: string
  owner?: string
  created_at?: string
  created_by?: string
  updated_at?: string
  started_at?: string
  claimed_at?: string
  blocked_at?: string
  reviewed_at?: string
  closed_at?: string
  close_reason?: string
  status_reason?: string
  blocker_description?: string
  acceptance_criteria?: string
  notes?: string
  labels?: string[]
  depends_on?: string[]
  dependencies?: DependencyDocument[]
  comments?: CommentDocument[]
  dependency_count?: number
  dependent_count?: number
  comment_count?: number
  checkpoints?: CheckpointDocument[]
  branch?: string
  commits?: string[]
  patches?: ArtifactDocument[]
  pull_requests?: string[]
  evidence?: ArtifactDocument[]
  review?: ReviewDocument
  quality_gate?: QualityGateDocument
  project?: string
  epic?: string
  queue?: string
  repository?: string
  execution_attempts?: ExecutionDocument[]
  agent_sessions?: AgentSessionDocument[]
  metadata?: Record<string, string>
}

function cloneArtifact(value: ArtifactDocument): ArtifactDocument {
  return { ...value }
}

function cloneArtifacts(values: readonly ArtifactDocument[] | undefined): ArtifactDocument[] | undefined {
  return values?.map(cloneArtifact)
}

function cloneIssueDocument(input: IssueDocument): IssueDocument {
  return {
    ...input,
    labels: input.labels === undefined ? undefined : [...input.labels],
    depends_on: input.depends_on === undefined ? undefined : [...input.depends_on],
    dependencies: input.dependencies?.map((value) => ({ ...value })),
    comments: input.comments?.map((value) => ({ ...value })),
    checkpoints: input.checkpoints?.map((value) => ({ ...value, evidence: cloneArtifacts(value.evidence) })),
    commits: input.commits === undefined ? undefined : [...input.commits],
    patches: cloneArtifacts(input.patches),
    pull_requests: input.pull_requests === undefined ? undefined : [...input.pull_requests],
    evidence: cloneArtifacts(input.evidence),
    review: input.review === undefined
      ? undefined
      : { ...input.review, requirements: input.review.requirements === undefined ? undefined : [...input.review.requirements] },
    quality_gate: input.quality_gate === undefined
      ? undefined
      : { ...input.quality_gate, evidence: cloneArtifacts(input.quality_gate.evidence) },
    execution_attempts: input.execution_attempts?.map((value) => ({
      ...value,
      commits: value.commits === undefined ? undefined : [...value.commits],
      patches: cloneArtifacts(value.patches),
      pull_requests: value.pull_requests === undefined ? undefined : [...value.pull_requests],
      evidence: cloneArtifacts(value.evidence),
    })),
    agent_sessions: input.agent_sessions?.map((value) => ({
      ...value,
      transcript: value.transcript === undefined ? undefined : cloneArtifact(value.transcript),
    })),
    metadata: input.metadata === undefined ? undefined : { ...input.metadata },
  }
}

function cleanUnique(name: string, values: readonly string[] | undefined): string[] {
  const output: string[] = []
  const seen = new Set<string>()
  for (const original of values ?? []) {
    const value = original.trim()
    if (value === '') {
      throw new Error(`${name} contain an empty value`)
    }
    if (seen.has(value)) {
      throw new Error(`${name} contain duplicate ${JSON.stringify(value)}`)
    }
    seen.add(value)
    output.push(value)
  }
  return output
}

function sameSet(left: readonly string[], right: readonly string[]): boolean {
  if (left.length !== right.length) {
    return false
  }
  const a = [...left].sort(compareGoStrings)
  const b = [...right].sort(compareGoStrings)
  return a.every((value, index) => value === b[index])
}

function isLeapYear(year: number): boolean {
  return year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0)
}

function daysInMonth(year: number, month: number): number {
  const lengths = [31, isLeapYear(year) ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
  return lengths[month - 1] ?? 0
}

function daysFromCivil(year: number, month: number, day: number): number {
  const adjustedYear = year - (month <= 2 ? 1 : 0)
  const era = Math.floor(adjustedYear / 400)
  const yearOfEra = adjustedYear - era * 400
  const adjustedMonth = month + (month > 2 ? -3 : 9)
  const dayOfYear = Math.floor((153 * adjustedMonth + 2) / 5) + day - 1
  const dayOfEra = yearOfEra * 365 + Math.floor(yearOfEra / 4) - Math.floor(yearOfEra / 100) + dayOfYear
  return era * 146097 + dayOfEra - 719468
}

function civilFromDays(days: number): { year: number; month: number; day: number } {
  const shifted = days + 719468
  const era = Math.floor(shifted / 146097)
  const dayOfEra = shifted - era * 146097
  const yearOfEra = Math.floor(
    (dayOfEra - Math.floor(dayOfEra / 1460) + Math.floor(dayOfEra / 36524) - Math.floor(dayOfEra / 146096)) / 365,
  )
  let year = yearOfEra + era * 400
  const dayOfYear = dayOfEra - (365 * yearOfEra + Math.floor(yearOfEra / 4) - Math.floor(yearOfEra / 100))
  const monthPrime = Math.floor((5 * dayOfYear + 2) / 153)
  const day = dayOfYear - Math.floor((153 * monthPrime + 2) / 5) + 1
  const month = monthPrime + (monthPrime < 10 ? 3 : -9)
  year += month <= 2 ? 1 : 0
  return { year, month, day }
}

function two(value: number): string {
  return String(value).padStart(2, '0')
}

/** Normalizes RFC3339Nano without Date or locale/runtime-dependent formatting. */
export function normalizeTime(input: string | undefined): string {
  const value = (input ?? '').trim()
  if (value === '') {
    return ''
  }
  const match = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|([+-])(\d{2}):(\d{2}))$/.exec(value)
  if (match === null) {
    throw new Error(`invalid RFC3339 timestamp ${JSON.stringify(value)}`)
  }
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  const hour = Number(match[4])
  const minute = Number(match[5])
  const second = Number(match[6])
  if (
    month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) ||
    hour > 23 || minute > 59 || second > 59
  ) {
    throw new Error(`invalid RFC3339 timestamp ${JSON.stringify(value)}`)
  }
  let epochSeconds = daysFromCivil(year, month, day) * 86400 + hour * 3600 + minute * 60 + second
  if (match[8] !== 'Z') {
    const zoneHour = Number(match[10])
    const zoneMinute = Number(match[11])
    if (zoneHour > 23 || zoneMinute > 59) {
      throw new Error(`invalid RFC3339 timestamp ${JSON.stringify(value)}`)
    }
    const offset = zoneHour * 3600 + zoneMinute * 60
    epochSeconds += match[9] === '+' ? -offset : offset
  }
  const utcDays = Math.floor(epochSeconds / 86400)
  let clock = epochSeconds - utcDays * 86400
  const utcHour = Math.floor(clock / 3600)
  clock -= utcHour * 3600
  const utcMinute = Math.floor(clock / 60)
  const utcSecond = clock - utcMinute * 60
  const utc = civilFromDays(utcDays)
  if (utc.year < 0 || utc.year > 9999) {
    throw new Error(`invalid RFC3339 timestamp ${JSON.stringify(value)}`)
  }
  const fraction = (match[7] ?? '').replace(/0+$/, '')
  return `${String(utc.year).padStart(4, '0')}-${two(utc.month)}-${two(utc.day)}T${two(utcHour)}:${two(utcMinute)}:${two(utcSecond)}${fraction === '' ? '' : `.${fraction}`}Z`
}

/** Formats safe Unix seconds as the UTC RFC3339 form used by Go's time.Unix. */
export function unixSecondsToRFC3339(value: number | undefined): string {
  if (value === undefined || !Number.isSafeInteger(value)) {
    return ''
  }
  const days = Math.floor(value / 86400)
  let clock = value - days * 86400
  const hour = Math.floor(clock / 3600)
  clock -= hour * 3600
  const minute = Math.floor(clock / 60)
  const second = clock - minute * 60
  const civil = civilFromDays(days)
  if (civil.year < 0 || civil.year > 9999) {
    return ''
  }
  return `${String(civil.year).padStart(4, '0')}-${two(civil.month)}-${two(civil.day)}T${two(hour)}:${two(minute)}:${two(second)}Z`
}

function priorityNumber(priority: string): number {
  switch (priority.toUpperCase().trim()) {
    case 'P0': return 0
    case 'P1': return 1
    case 'P2': return 2
    case 'P3': return 3
    case 'P4': return 4
    case 'P9': return 9
    default: throw new Error(`invalid task priority ${JSON.stringify(priority)}`)
  }
}

function nonNegativeCount(name: string, value: number | undefined): void {
  if (value !== undefined && (!Number.isInteger(value) || value < 0 || value > 2147483647)) {
    throw new Error(`${name} cannot be negative or outside int32`)
  }
}

function pathBase(value: string): string {
  if (value === '') {
    return '.'
  }
  let end = value.length
  while (end > 1 && value[end - 1] === '/') {
    end -= 1
  }
  const trimmed = value.slice(0, end)
  const slash = trimmed.lastIndexOf('/')
  return slash === -1 ? trimmed : trimmed.slice(slash + 1) || '/'
}

function httpUrlPath(value: string): string | undefined {
  const match = /^(https?):\/\/([^/?#]+)([^?#]*)(?:\?[^#]*)?(?:#.*)?$/.exec(value)
  if (match === null || match[2] === '') {
    return undefined
  }
  return match[3] ?? ''
}

function encodeArtifactObject(artifact: ArtifactDocument): JsonObject {
  return {
    kind: artifact.kind === '' ? undefined : artifact.kind,
    url: artifact.url,
    sha256: artifact.sha256,
    media_type: artifact.media_type === '' ? undefined : artifact.media_type,
    size_bytes: artifact.size_bytes === undefined || artifact.size_bytes === 0 ? undefined : artifact.size_bytes,
    name: artifact.name === '' ? undefined : artifact.name,
    reference: artifact.reference === '' ? undefined : artifact.reference,
    expires_at: artifact.expires_at,
  }
}

function validateArtifacts(values: readonly ArtifactDocument[] | undefined, requireBlossom: boolean): void {
  for (const artifact of values ?? []) {
    if (artifact.expires_at !== undefined && (!Number.isSafeInteger(artifact.expires_at) || artifact.expires_at <= 0)) {
      throw new Error('artifact expires_at must be positive Unix seconds')
    }
    const reference = (artifact.reference ?? '').trim()
    if (reference !== '') {
      if (requireBlossom) {
        throw new Error('large artifacts must use content-addressed Blossom references')
      }
      if (artifact.url.trim() !== '' || artifact.sha256.trim() !== '') {
        throw new Error('artifact reference and Blossom fields are mutually exclusive')
      }
      continue
    }
    const hash = artifact.sha256.trim().toLowerCase()
    if (hash.length !== 64 || !/^[0-9a-f]{64}$/.test(hash) || hash !== artifact.sha256) {
      throw new Error('artifact sha256 must be 64 lowercase hex characters')
    }
    const path = httpUrlPath(artifact.url.trim())
    if (path === undefined || pathBase(path) !== hash) {
      throw new Error('artifact must use a content-addressed Blossom URL ending in its sha256')
    }
    if (artifact.size_bytes !== undefined && (!Number.isSafeInteger(artifact.size_bytes) || artifact.size_bytes < 0 || !isPadmeBucket(artifact.size_bytes) || artifact.size_bytes < MIN_PADME_ATTACHMENT_SIZE)) {
      throw new Error(`artifact size_bytes ${artifact.size_bytes} is not a valid Padme bucket (min ${MIN_PADME_ATTACHMENT_SIZE})`)
    }
  }
}

function sortArtifacts(values: ArtifactDocument[] | undefined): void {
  values?.sort((left, right) => compareGoStrings(encodeGoJson(encodeArtifactObject(left)), encodeGoJson(encodeArtifactObject(right))))
}

/** Ports the subset of taskmodel.Normalize consumed by the V2 checkpoint revision. */
export function normalizeIssueDocument(input: IssueDocument): IssueDocument {
  const document = cloneIssueDocument(input)
  document.id = document.id.trim()
  document.title = document.title.trim()
  document.status = document.status.trim().toLowerCase()
  document.priority = (document.priority ?? '').trim().toUpperCase() || undefined
  if (document.status === '') {
    document.status = 'open'
  }
  if (document.id === '' || document.id.startsWith('task:')) {
    throw new Error('invalid task id')
  }
  if (document.title === '') {
    throw new Error('task title is required')
  }
  if (!['open', 'in_progress', 'blocked', 'closed', 'deferred'].includes(document.status)) {
    throw new Error(`invalid task status ${JSON.stringify(document.status)}`)
  }
  if (document.priority !== undefined) {
    priorityNumber(document.priority)
  }

  document.labels = cleanUnique('labels', document.labels)
  document.commits = cleanUnique('commits', document.commits)
  document.pull_requests = cleanUnique('pull_requests', document.pull_requests)
  const suppliedDependsOn = cleanUnique('depends_on', document.depends_on)
  if ((document.dependencies?.length ?? 0) === 0 && suppliedDependsOn.length > 0) {
    document.dependencies = suppliedDependsOn.map((target) => ({
      issue_id: document.id,
      depends_on_id: target,
      type: 'blocks',
    }))
  }

  const targets: string[] = []
  const targetSeen = new Set<string>()
  const relationSeen = new Set<string>()
  for (const dependency of document.dependencies ?? []) {
    dependency.issue_id = dependency.issue_id.trim()
    dependency.depends_on_id = dependency.depends_on_id.trim()
    dependency.type = dependency.type.trim().toLowerCase()
    if (dependency.issue_id === '') {
      dependency.issue_id = document.id
    }
    if (dependency.issue_id !== document.id || dependency.depends_on_id === '') {
      throw new Error(`invalid dependency for task ${document.id}`)
    }
    if (!['blocks', 'blocked-by', 'parent-child', 'discovered-from'].includes(dependency.type)) {
      throw new Error(`invalid dependency type ${JSON.stringify(dependency.type)}`)
    }
    dependency.created_at = normalizeTime(dependency.created_at) || undefined
    const relationKey = `${dependency.depends_on_id}|${dependency.type}`
    if (relationSeen.has(relationKey)) {
      throw new Error(`duplicate typed dependency ${JSON.stringify(relationKey)}`)
    }
    relationSeen.add(relationKey)
    if (!targetSeen.has(dependency.depends_on_id)) {
      targetSeen.add(dependency.depends_on_id)
      targets.push(dependency.depends_on_id)
    }
  }
  if (suppliedDependsOn.length > 0 && !sameSet(suppliedDependsOn, targets)) {
    throw new Error('legacy depends_on disagrees with dependencies')
  }
  document.depends_on = targets

  nonNegativeCount('dependency_count', document.dependency_count)
  nonNegativeCount('dependent_count', document.dependent_count)
  nonNegativeCount('comment_count', document.comment_count)

  const commentIds = new Set<string>()
  for (const comment of document.comments ?? []) {
    comment.id = comment.id.trim()
    comment.issue_id = comment.issue_id.trim()
    if (comment.issue_id === '') {
      comment.issue_id = document.id
    }
    if (comment.id === '' || comment.issue_id !== document.id) {
      throw new Error('invalid comment')
    }
    if (commentIds.has(comment.id)) {
      throw new Error(`duplicate comment id ${JSON.stringify(comment.id)}`)
    }
    commentIds.add(comment.id)
    comment.created_at = normalizeTime(comment.created_at) || undefined
  }

  for (const key of ['created_at', 'updated_at', 'started_at', 'claimed_at', 'blocked_at', 'reviewed_at', 'closed_at'] as const) {
    document[key] = normalizeTime(document[key]) || undefined
  }
  for (const checkpoint of document.checkpoints ?? []) {
    checkpoint.id = checkpoint.id.trim()
    if (checkpoint.id === '' || checkpoint.summary.trim() === '') {
      throw new Error('checkpoint id and summary are required')
    }
    checkpoint.created_at = normalizeTime(checkpoint.created_at) || undefined
    validateArtifacts(checkpoint.evidence, false)
    sortArtifacts(checkpoint.evidence)
  }
  validateArtifacts(document.patches, true)
  validateArtifacts(document.evidence, false)
  sortArtifacts(document.patches)
  sortArtifacts(document.evidence)

  if (document.quality_gate !== undefined) {
    document.quality_gate.checked_at = normalizeTime(document.quality_gate.checked_at) || undefined
    validateArtifacts(document.quality_gate.evidence, false)
    sortArtifacts(document.quality_gate.evidence)
  }
  for (const attempt of document.execution_attempts ?? []) {
    if (attempt.id.trim() === '') {
      throw new Error('execution attempt id is required')
    }
    attempt.started_at = normalizeTime(attempt.started_at) || undefined
    attempt.ended_at = normalizeTime(attempt.ended_at) || undefined
    validateArtifacts(attempt.patches, true)
    validateArtifacts(attempt.evidence, false)
    sortArtifacts(attempt.patches)
    sortArtifacts(attempt.evidence)
  }
  for (const session of document.agent_sessions ?? []) {
    if (session.id.trim() === '') {
      throw new Error('agent session id is required')
    }
    session.started_at = normalizeTime(session.started_at) || undefined
    session.ended_at = normalizeTime(session.ended_at) || undefined
    if (session.transcript !== undefined) {
      validateArtifacts([session.transcript], true)
    }
  }

  if ((document.repository ?? '') === '' && document.metadata !== undefined) {
    document.repository = (document.metadata['nip34.repo_addr'] ?? '').trim() || undefined
  }
  if ((document.repository ?? '') !== '') {
    document.metadata ??= {}
    const legacy = (document.metadata['nip34.repo_addr'] ?? '').trim()
    if (legacy !== '' && legacy !== document.repository) {
      throw new Error('repository disagrees with nip34.repo_addr')
    }
    document.metadata['nip34.repo_addr'] = document.repository as string
  }
  return document
}

function text(value: string | undefined): string | undefined {
  return value === undefined || value === '' ? undefined : value
}

function flag(value: boolean | undefined): boolean | undefined {
  return value === true ? true : undefined
}

function list<T>(values: readonly T[] | undefined, encode: (value: T) => JsonObject): JsonObject[] | undefined {
  return values === undefined || values.length === 0 ? undefined : values.map(encode)
}

function stringList(values: readonly string[] | undefined): string[] | undefined {
  return values === undefined || values.length === 0 ? undefined : [...values]
}

function encodeDependency(value: DependencyDocument): JsonObject {
  return {
    issue_id: value.issue_id,
    depends_on_id: value.depends_on_id,
    type: value.type,
    created_at: text(value.created_at),
    created_by: text(value.created_by),
    metadata: text(value.metadata),
  }
}

function encodeComment(value: CommentDocument): JsonObject {
  return {
    id: value.id,
    issue_id: value.issue_id,
    author: text(value.author),
    text: value.text,
    created_at: text(value.created_at),
  }
}

function encodeCheckpoint(value: CheckpointDocument): JsonObject {
  return {
    id: value.id,
    actor: text(value.actor),
    status: text(value.status),
    summary: value.summary,
    created_at: text(value.created_at),
    evidence: list(value.evidence, encodeArtifactObject),
  }
}

function encodeReview(value: ReviewDocument): JsonObject {
  return {
    required: flag(value.required),
    requirements: stringList(value.requirements),
    reviewer: text(value.reviewer),
    state: text(value.state),
  }
}

function encodeQualityGate(value: QualityGateDocument): JsonObject {
  return {
    required: flag(value.required),
    state: text(value.state),
    source: text(value.source),
    reason: text(value.reason),
    checked_at: text(value.checked_at),
    evidence: list(value.evidence, encodeArtifactObject),
  }
}

function encodeExecution(value: ExecutionDocument): JsonObject {
  return {
    id: value.id,
    agent: text(value.agent),
    agent_session: text(value.agent_session),
    status: text(value.status),
    started_at: text(value.started_at),
    ended_at: text(value.ended_at),
    branch: text(value.branch),
    commits: stringList(value.commits),
    patches: list(value.patches, encodeArtifactObject),
    pull_requests: stringList(value.pull_requests),
    evidence: list(value.evidence, encodeArtifactObject),
    status_reason: text(value.status_reason),
  }
}

function encodeAgentSession(value: AgentSessionDocument): JsonObject {
  return {
    id: value.id,
    agent: text(value.agent),
    status: text(value.status),
    started_at: text(value.started_at),
    ended_at: text(value.ended_at),
    transcript: value.transcript === undefined ? undefined : encodeArtifactObject(value.transcript),
  }
}

function encodeMetadata(value: Record<string, string> | undefined): JsonObject | undefined {
  if (value === undefined || Object.keys(value).length === 0) {
    return undefined
  }
  const output: JsonObject = {}
  for (const key of Object.keys(value).sort(compareGoStrings)) {
    output[key] = value[key] as string
  }
  return output
}

/** Encodes exactly as IssueDocument.MarshalJSON, including priority's final position. */
export function encodeIssueDocumentObject(document: IssueDocument): JsonObject {
  const output: JsonObject = {
    schema_version: text(document.schema_version),
    _type: text(document._type),
    id: document.id,
    title: document.title,
    description: text(document.description),
    status: document.status,
    issue_type: text(document.issue_type),
    assignee: text(document.assignee),
    owner: text(document.owner),
    created_at: text(document.created_at),
    created_by: text(document.created_by),
    updated_at: text(document.updated_at),
    started_at: text(document.started_at),
    claimed_at: text(document.claimed_at),
    blocked_at: text(document.blocked_at),
    reviewed_at: text(document.reviewed_at),
    closed_at: text(document.closed_at),
    close_reason: text(document.close_reason),
    status_reason: text(document.status_reason),
    blocker_description: text(document.blocker_description),
    acceptance_criteria: text(document.acceptance_criteria),
    notes: text(document.notes),
    labels: stringList(document.labels),
    depends_on: stringList(document.depends_on),
    dependencies: list(document.dependencies, encodeDependency),
    comments: list(document.comments, encodeComment),
    dependency_count: document.dependency_count,
    dependent_count: document.dependent_count,
    comment_count: document.comment_count,
    checkpoints: list(document.checkpoints, encodeCheckpoint),
    branch: text(document.branch),
    commits: stringList(document.commits),
    patches: list(document.patches, encodeArtifactObject),
    pull_requests: stringList(document.pull_requests),
    evidence: list(document.evidence, encodeArtifactObject),
    review: document.review === undefined ? undefined : encodeReview(document.review),
    quality_gate: document.quality_gate === undefined ? undefined : encodeQualityGate(document.quality_gate),
    project: text(document.project),
    epic: text(document.epic),
    queue: text(document.queue),
    repository: text(document.repository),
    execution_attempts: list(document.execution_attempts, encodeExecution),
    agent_sessions: list(document.agent_sessions, encodeAgentSession),
    metadata: encodeMetadata(document.metadata),
  }
  if (document.priority !== undefined && document.priority !== '') {
    output['priority'] = priorityNumber(document.priority)
  }
  return output
}

export function encodeIssueDocument(document: IssueDocument): string {
  return encodeGoJson(encodeIssueDocumentObject(document))
}

/** Matches taskmodel.MaterialRevision: invalid documents return an empty revision. */
export function materialRevision(input: IssueDocument): string {
  try {
    const document = normalizeIssueDocument(input)
    document.schema_version = undefined
    document._type = undefined
    if (document.metadata !== undefined) {
      for (const key of Object.keys(document.metadata)) {
        if (key.startsWith('nostr.') || key.startsWith('nostrig.') || key.startsWith('sync.')) {
          delete document.metadata[key]
        }
      }
      if (Object.keys(document.metadata).length === 0) {
        document.metadata = undefined
      }
    }
    return sha256HexOfString(encodeIssueDocument(document))
  } catch {
    return ''
  }
}
