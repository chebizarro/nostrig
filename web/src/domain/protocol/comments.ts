import { encodeArtifact, type TaskArtifact } from './task-state'
import { utf8Length, isLowerHex } from './coordinates'
import { JsonNumber, WireError, type JsonObject, type JsonValue } from '../wire/types'
import type { Operation } from './operation'

export const MAX_COMMENT_EVIDENCE = 32

export type CommentAction = 'create' | 'edit' | 'delete'
export type CommentMode = 'comment' | 'note'
export type CommentFormat = 'plain' | 'markdown'

export interface CommentAppendPayload {
  action: CommentAction
  mode: CommentMode
  comment_id?: string
  parent_id?: string
  body?: string
  format?: CommentFormat
  evidence?: TaskArtifact[]
  asserted_author?: string
  asserted_created_at?: number
}

function fail(message: string): never {
  throw new WireError('comment/append', message)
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

function integerValue(value: JsonValue | undefined, field: string): number | undefined {
  if (value === undefined || value === null) {
    return undefined
  }
  const number = value instanceof JsonNumber ? Number(value.literal) : value
  if (typeof number !== 'number' || !Number.isSafeInteger(number)) {
    fail(`${field} must be an integer within the safe range`)
  }
  return number
}

const ARTIFACT_FIELDS = ['kind', 'url', 'sha256', 'media_type', 'size_bytes', 'name', 'reference', 'expires_at'] as const

function decodeArtifact(value: JsonValue, index: number): TaskArtifact {
  const source = object(value)
  for (const key of Object.keys(source)) {
    if (!(ARTIFACT_FIELDS as readonly string[]).includes(key)) {
      fail(`evidence ${index}: unknown field ${JSON.stringify(key)}`)
    }
  }
  const size = integerValue(source['size_bytes'], `evidence ${index}.size_bytes`)
  const expiresAt = integerValue(source['expires_at'], `evidence ${index}.expires_at`)
  if (size !== undefined && size < 0) {
    fail(`evidence ${index}: size_bytes must be non-negative`)
  }
  return {
    url: stringValue(source['url'], `evidence ${index}.url`),
    sha256: stringValue(source['sha256'], `evidence ${index}.sha256`),
    ...(stringValue(source['kind'], `evidence ${index}.kind`) === ''
      ? {}
      : { kind: stringValue(source['kind'], `evidence ${index}.kind`) }),
    ...(stringValue(source['media_type'], `evidence ${index}.media_type`) === ''
      ? {}
      : { media_type: stringValue(source['media_type'], `evidence ${index}.media_type`) }),
    ...(size === undefined || size === 0 ? {} : { size_bytes: size }),
    ...(stringValue(source['name'], `evidence ${index}.name`) === ''
      ? {}
      : { name: stringValue(source['name'], `evidence ${index}.name`) }),
    ...(stringValue(source['reference'], `evidence ${index}.reference`) === ''
      ? {}
      : { reference: stringValue(source['reference'], `evidence ${index}.reference`) }),
    ...(expiresAt === undefined ? {} : { expires_at: expiresAt }),
  }
}

function decodeEvidence(value: JsonValue | undefined): TaskArtifact[] {
  if (value === undefined || value === null) {
    return []
  }
  if (!Array.isArray(value)) {
    fail('evidence must be an array')
  }
  return value.map((entry, index) => decodeArtifact(entry, index))
}

function validArtifact(artifact: TaskArtifact, index: number): void {
  if (artifact.url.trim() === '') {
    fail(`evidence ${index}: url is required`)
  }
  if (!isLowerHex(artifact.sha256, 32)) {
    fail(`evidence ${index}: sha256 must be 64 lowercase hex characters`)
  }
}

function directParent(parents: readonly string[] | undefined, target: string): boolean {
  return (parents ?? []).includes(target)
}

function optionalString(value: string): string | undefined {
  return value === '' ? undefined : value
}

/** Strictly validates and reorders a comment value as Go's payload struct does. */
export function canonicalCommentAppendPayload(operation: Operation): {
  payload: CommentAppendPayload
  value: JsonObject
} {
  if (operation.op !== 'comment/append' || operation.domain !== 'comment') {
    fail('comment payload requires comment/append operation')
  }
  if (operation.value === undefined) {
    fail('comment/append requires value')
  }
  const source = object(operation.value)
  const allowed = [
    'action', 'mode', 'comment_id', 'parent_id', 'body', 'format', 'evidence',
    'asserted_author', 'asserted_created_at',
  ] as const
  for (const key of Object.keys(source)) {
    if (!(allowed as readonly string[]).includes(key)) {
      fail(`unknown field ${JSON.stringify(key)}`)
    }
  }
  const has = (name: string): boolean => Object.prototype.hasOwnProperty.call(source, name)
  const action = stringValue(source['action'], 'action')
  const mode = stringValue(source['mode'], 'mode')
  if (!has('action') || !['create', 'edit', 'delete'].includes(action)) {
    fail('action must be create, edit, or delete')
  }
  if (!has('mode') || !['comment', 'note'].includes(mode)) {
    fail('mode must be comment or note')
  }
  const commentId = stringValue(source['comment_id'], 'comment_id')
  const parentId = stringValue(source['parent_id'], 'parent_id')
  const body = stringValue(source['body'], 'body')
  let format = stringValue(source['format'], 'format')
  const evidence = decodeEvidence(source['evidence'])
  const assertedAuthor = stringValue(source['asserted_author'], 'asserted_author')
  const assertedCreatedAt = integerValue(source['asserted_created_at'], 'asserted_created_at')

  switch (action) {
    case 'create':
      if (has('comment_id')) {
        fail('create forbids comment_id')
      }
      if (!has('body') || body.trim() === '' || utf8Length(body) > 64 << 10) {
        fail('create requires a non-whitespace body within the operation limit')
      }
      if (mode === 'note') {
        if (has('parent_id')) {
          fail('note create forbids parent_id')
        }
      } else if (has('parent_id') && (!isLowerHex(parentId, 32) || !directParent(operation.parents, parentId))) {
        fail('parent_id must be a lowercase event ID included directly in parents')
      }
      break
    case 'edit':
      if (mode !== 'comment') {
        fail('notes cannot be edited')
      }
      if (!has('comment_id') || !isLowerHex(commentId, 32) || !directParent(operation.parents, commentId)) {
        fail('edit comment_id must be a lowercase event ID included directly in parents')
      }
      if (has('parent_id')) {
        fail('edit forbids parent_id')
      }
      if (!has('body') || body.trim() === '' || utf8Length(body) > 64 << 10) {
        fail('edit requires a non-whitespace body within the operation limit')
      }
      break
    case 'delete':
      if (mode !== 'comment') {
        fail('notes cannot be deleted')
      }
      if (!has('comment_id') || !isLowerHex(commentId, 32) || !directParent(operation.parents, commentId)) {
        fail('delete comment_id must be a lowercase event ID included directly in parents')
      }
      for (const field of ['parent_id', 'body', 'format', 'evidence', 'asserted_author', 'asserted_created_at']) {
        if (has(field)) {
          fail(`delete forbids ${field}`)
        }
      }
      break
  }

  if (action !== 'delete') {
    if (has('format')) {
      if (format !== 'plain' && format !== 'markdown') {
        fail('format must be plain or markdown')
      }
    } else {
      format = 'plain'
    }
    if (evidence.length > MAX_COMMENT_EVIDENCE) {
      fail(`evidence exceeds ${MAX_COMMENT_EVIDENCE} artifacts`)
    }
    evidence.forEach(validArtifact)
  }

  const asserted = has('asserted_author') || has('asserted_created_at')
  if (asserted) {
    if (action !== 'create' || operation.import?.source_id === undefined || operation.import.source_id === '') {
      fail('asserted identity is allowed only for imported creates with source_id')
    }
    if (has('asserted_author') && assertedAuthor.trim() === '') {
      fail('asserted_author cannot be empty')
    }
    if (assertedCreatedAt !== undefined && assertedCreatedAt <= 0) {
      fail('asserted_created_at must be positive')
    }
  }

  const payload: CommentAppendPayload = {
    action: action as CommentAction,
    mode: mode as CommentMode,
    ...(optionalString(commentId) === undefined ? {} : { comment_id: commentId }),
    ...(optionalString(parentId) === undefined ? {} : { parent_id: parentId }),
    ...(optionalString(body) === undefined ? {} : { body }),
    ...(optionalString(format) === undefined ? {} : { format: format as CommentFormat }),
    ...(evidence.length === 0 ? {} : { evidence }),
    ...(optionalString(assertedAuthor) === undefined ? {} : { asserted_author: assertedAuthor }),
    ...(assertedCreatedAt === undefined ? {} : { asserted_created_at: assertedCreatedAt }),
  }
  const value: JsonObject = {
    action: payload.action,
    mode: payload.mode,
    comment_id: payload.comment_id,
    parent_id: payload.parent_id,
    body: payload.body,
    format: payload.format,
    evidence: payload.evidence?.map(encodeArtifact),
    asserted_author: payload.asserted_author,
    asserted_created_at: payload.asserted_created_at,
  }
  return { payload, value }
}
