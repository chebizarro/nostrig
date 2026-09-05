import { sha256Hex } from '../wire/digest'

const GENERATED_BRANCH_PREFIX = 'manifest/'
export const MAX_BRANCH_NAME_BYTES = 120
const encoder = new TextEncoder()

export interface BranchNameInput {
  readonly repository: string
  readonly canonicalTaskId: string
  readonly title: string
  readonly certifiedDisplayAlias?: string | null
}

export interface GeneratedBranch {
  readonly name: string
  readonly referenceSlug: string
  readonly identity8: string
}

export function generateBranchName(input: BranchNameInput): string {
  if (input.repository === '') throw new Error('repository is required')
  if (input.canonicalTaskId === '') throw new Error('canonical task ID is required')
  const reference = input.certifiedDisplayAlias === undefined || input.certifiedDisplayAlias === null || input.certifiedDisplayAlias === ''
    ? 'task'
    : input.certifiedDisplayAlias
  validateBranchAtom(reference)
  let title = titleSlug(input.title)
  const identity = branchIdentity8(input.repository, input.canonicalTaskId)
  const available = MAX_BRANCH_NAME_BYTES - (GENERATED_BRANCH_PREFIX.length + encoder.encode(reference).length + 2 + identity.length)
  if (available < 1) throw new Error('certified display alias leaves no room for a title slug')
  if (title.length > available) {
    title = title.slice(0, available).replace(/-+$/g, '')
    if (title === '') {
      title = 'work'
      if (title.length > available) throw new Error('certified display alias leaves no room for the default title slug')
    }
  }
  const name = `${GENERATED_BRANCH_PREFIX}${reference}-${title}-${identity}`
  validateGitBranchName(name)
  return name
}

export function parseGeneratedBranch(name: string): GeneratedBranch {
  validateGitBranchName(name)
  if (!name.startsWith(GENERATED_BRANCH_PREFIX)) throw new Error('generated branch must start with manifest/')
  const body = name.slice(GENERATED_BRANCH_PREFIX.length)
  const cut = body.lastIndexOf('-')
  if (cut <= 0 || cut === body.length - 1) throw new Error('generated branch is missing its identity suffix')
  const referenceSlug = body.slice(0, cut)
  const identity8 = body.slice(cut + 1)
  if (!/^[0-9a-f]{8}$/.test(identity8)) throw new Error('generated branch identity must be 8 lowercase hexadecimal characters')
  if (!referenceSlug.includes('-')) throw new Error('generated branch is missing its title slug')
  return { name, referenceSlug, identity8 }
}

function branchIdentity8(repository: string, canonicalTaskId: string): string {
  const values = [encoder.encode(repository), encoder.encode(canonicalTaskId)]
  const size = values.reduce((total, value) => total + 4 + value.length, 0)
  const framed = new Uint8Array(size)
  const view = new DataView(framed.buffer)
  let offset = 0
  for (const value of values) {
    view.setUint32(offset, value.length, false)
    offset += 4
    framed.set(value, offset)
    offset += value.length
  }
  return sha256Hex(framed).slice(0, 8)
}

function titleSlug(title: string): string {
  let result = ''
  let separator = true
  for (const char of title) {
    const code = char.codePointAt(0) as number
    if (code >= 65 && code <= 90) {
      result += String.fromCharCode(code + 32)
      separator = false
    } else if ((code >= 97 && code <= 122) || (code >= 48 && code <= 57)) {
      result += char
      separator = false
    } else {
      if (!separator && result.length > 0) result += '-'
      separator = true
    }
  }
  result = result.replace(/^-+|-+$/g, '')
  return result === '' ? 'work' : result
}

function validateBranchAtom(value: string): void {
  if (value === '' || value === '.' || value === '..') throw new Error('empty, dot, and dot-dot spellings are forbidden')
  if (value.includes('/')) throw new Error('branch component cannot contain a slash')
  validateGitSpelling(value)
}

function validateGitBranchName(name: string): void {
  if (name === '') throw new Error('branch name must be nonempty valid UTF-8')
  if (encoder.encode(name).length > MAX_BRANCH_NAME_BYTES) throw new Error(`branch name exceeds ${MAX_BRANCH_NAME_BYTES} UTF-8 bytes`)
  if (name.startsWith('/') || name.endsWith('/') || name.includes('//')) throw new Error('branch name contains an empty path segment')
  for (const segment of name.split('/')) {
    if (segment === '' || segment === '.' || segment === '..' || segment.startsWith('.')) throw new Error('branch name contains a forbidden path segment')
    validateGitSpelling(segment)
  }
}

function validateGitSpelling(value: string): void {
  if (value.includes('@{') || value.includes('\\') || value.includes('..')) throw new Error('branch name contains a forbidden Git spelling')
  if (value.endsWith('.') || value.toLowerCase().endsWith('.lock')) throw new Error('branch name has a forbidden Git suffix')
  for (const char of value) {
    const code = char.codePointAt(0) as number
    if (code < 0x20 || code === 0x7f || ' ~^:?*['.includes(char)) throw new Error('branch name contains a forbidden Git character')
  }
}
