export const SchemaAttachmentEnvelopeV1 = 'manifest.attachment-envelope.v1'

export interface AttachmentEnvelopeV1 {
  schema: string
  repository: string
  id: string
  team: string
  epoch: number
  plaintext_digest: string
  name: string
  expires_at: number | null
}

export class AttachmentEnvelopeError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'AttachmentEnvelopeError'
  }
}

const ErrAttachmentEnvelope = new AttachmentEnvelopeError(
  'attachment envelope could not be opened',
)

export function attachmentEnvelopeError(): AttachmentEnvelopeError {
  return ErrAttachmentEnvelope
}

function isHex64(value: string): boolean {
  return value.length === 64 && /^[0-9a-f]{64}$/.test(value)
}

function isLowerHex64(value: string): boolean {
  return isHex64(value) && value === value
}

function coordinateKind(value: string): number | undefined {
  const allParts = value.split(':')
  if (allParts.length < 3) {
    return undefined
  }
  const kind = Number(allParts[0]!)
  if (
    !Number.isInteger(kind) ||
    String(kind) !== allParts[0] ||
    kind < 30000 ||
    kind >= 40000
  ) {
    return undefined
  }
  if (!isHex64(allParts[1]!)) {
    return undefined
  }
  return kind
}

function dValuePart(value: string): string {
  const firstColon = value.indexOf(':')
  if (firstColon === -1) return ''
  const secondColon = value.indexOf(':', firstColon + 1)
  if (secondColon === -1) return ''
  return value.slice(secondColon + 1)
}

function validateRepositoryCoordinate(value: string): true | string {
  const kind = coordinateKind(value)
  if (kind !== 30617) {
    return 'repository coordinate must use kind 30617'
  }
  return true
}

function validateTeamEntityCoordinate(value: string): true | string {
  const kind = coordinateKind(value)
  if (kind !== 30910) {
    return 'must be a kind 30910 team coordinate'
  }
  const dValue = dValuePart(value)
  if (!dValue.startsWith('team:')) {
    return 'must be a canonical team coordinate'
  }
  return true
}

export function validateAttachmentEnvelopeV1(
  envelope: Readonly<AttachmentEnvelopeV1>,
): void {
  if (envelope.schema !== SchemaAttachmentEnvelopeV1) {
    throw new AttachmentEnvelopeError(
      `attachment envelope schema must be ${SchemaAttachmentEnvelopeV1}`,
    )
  }
  {
    const result = validateRepositoryCoordinate(envelope.repository)
    if (result !== true) {
      throw new AttachmentEnvelopeError(`attachment envelope repository: ${result}`)
    }
  }
  if (!isLowerHex64(envelope.id)) {
    throw new AttachmentEnvelopeError(
      'attachment envelope id must be a lowercase event ID',
    )
  }
  {
    const result = validateTeamEntityCoordinate(envelope.team)
    if (result !== true) {
      throw new AttachmentEnvelopeError(`attachment envelope team: ${result}`)
    }
  }
  if (!Number.isInteger(envelope.epoch) || envelope.epoch <= 0) {
    throw new AttachmentEnvelopeError('attachment envelope epoch must be positive')
  }
  if (!isLowerHex64(envelope.plaintext_digest)) {
    throw new AttachmentEnvelopeError(
      'attachment envelope plaintext_digest must be lowercase SHA-256 hex',
    )
  }
  if (envelope.expires_at !== null) {
    if (!Number.isInteger(envelope.expires_at) || envelope.expires_at! <= 0) {
      throw new AttachmentEnvelopeError(
        'attachment envelope expires_at must be positive Unix seconds',
      )
    }
  }
}

function equalOptionalInt64(
  left: number | null,
  right: number | null,
): boolean {
  if (left === null || right === null) {
    return left === null && right === null
  }
  return left === right
}

export function validateAttachmentExpiryBinding(
  referenceExpiresAt: number | null,
  envelopeExpiresAt: number | null,
): void {
  if (!equalOptionalInt64(referenceExpiresAt, envelopeExpiresAt)) {
    throw new AttachmentEnvelopeError(
      'attachment reference and envelope expires_at must be set together and agree',
    )
  }
}

export function validateAttachmentNameBinding(
  referenceName: string,
  envelopeName: string,
): void {
  if (referenceName !== envelopeName) {
    throw new AttachmentEnvelopeError(
      'attachment reference and envelope names must agree',
    )
  }
}

export function validateAttachmentEnvelopeV1Binding(
  envelope: Readonly<AttachmentEnvelopeV1>,
  referenceExpiresAt: number | null,
  referenceName: string,
): void {
  validateAttachmentEnvelopeV1(envelope)
  validateAttachmentExpiryBinding(referenceExpiresAt, envelope.expires_at)
  validateAttachmentNameBinding(referenceName, envelope.name)
}

export function envelopeEqual(
  a: Readonly<AttachmentEnvelopeV1>,
  b: Readonly<AttachmentEnvelopeV1>,
): boolean {
  return (
    a.schema === b.schema &&
    a.repository === b.repository &&
    a.id === b.id &&
    a.team === b.team &&
    a.epoch === b.epoch &&
    a.plaintext_digest === b.plaintext_digest &&
    a.name === b.name &&
    equalOptionalInt64(a.expires_at, b.expires_at)
  )
}