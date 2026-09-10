import { describe, expect, it } from 'vitest'
import {
  AttachmentEnvelopeError,
  envelopeEqual,
  SchemaAttachmentEnvelopeV1,
  validateAttachmentEnvelopeV1,
  validateAttachmentEnvelopeV1Binding,
  validateAttachmentExpiryBinding,
  validateAttachmentNameBinding,
  type AttachmentEnvelopeV1,
} from './attachment-envelope'

const VALID_OWNER = 'b'.repeat(64)
const REPOSITORY = `30617:${VALID_OWNER}:attachment-tests`
const TEAM = `30910:${VALID_OWNER}:team:org:acme:fleet`
const VALID_DIGEST = 'd'.repeat(64)
const VALID_ID = 'c'.repeat(64)

function validEnvelope(overrides: Partial<AttachmentEnvelopeV1> = {}): AttachmentEnvelopeV1 {
  return {
    schema: SchemaAttachmentEnvelopeV1,
    repository: REPOSITORY,
    id: VALID_ID,
    team: TEAM,
    epoch: 7,
    plaintext_digest: VALID_DIGEST,
    name: '',
    expires_at: null,
    ...overrides,
  }
}

describe('validateAttachmentEnvelopeV1', () => {
  it('accepts a valid envelope', () => {
    expect(() => validateAttachmentEnvelopeV1(validEnvelope())).not.toThrow()
  })

  it('rejects a missing schema', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(validEnvelope({ schema: 'wrong.schema' })),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects a non-30617 repository', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(
        validEnvelope({ repository: `30618:${VALID_OWNER}:repo` }),
      ),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects a repository with uppercase pubkey', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(
        validEnvelope({ repository: `30617:${VALID_OWNER.toUpperCase()}:repo` }),
      ),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects a non-lowercase id', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(validEnvelope({ id: 'C'.repeat(64) })),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects a short id', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(validEnvelope({ id: 'ab' })),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects a non-30910 team', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(
        validEnvelope({ team: `30617:${VALID_OWNER}:team:org:fleet` }),
      ),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects a team without team: d-value prefix', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(
        validEnvelope({ team: `30910:${VALID_OWNER}:not-team:org:fleet` }),
      ),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects zero epoch', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(validEnvelope({ epoch: 0 })),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects negative epoch', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(validEnvelope({ epoch: -1 })),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects non-hex plaintext_digest', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(
        validEnvelope({ plaintext_digest: 'g'.repeat(64) }),
      ),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('accepts expires_at null', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(validEnvelope({ expires_at: null })),
    ).not.toThrow()
  })

  it('accepts positive expires_at', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(
        validEnvelope({ expires_at: 1_800_000_000 }),
      ),
    ).not.toThrow()
  })

  it('rejects negative expires_at', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(validEnvelope({ expires_at: -1 })),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects zero expires_at', () => {
    expect(() =>
      validateAttachmentEnvelopeV1(validEnvelope({ expires_at: 0 })),
    ).toThrow(AttachmentEnvelopeError)
  })
})

describe('validateAttachmentEnvelopeV1Binding', () => {
  it('accepts matching null expiry and empty name', () => {
    const envelope = validEnvelope({ expires_at: null, name: '' })
    expect(() =>
      validateAttachmentEnvelopeV1Binding(envelope, null, ''),
    ).not.toThrow()
  })

  it('accepts matching positive expiry and name', () => {
    const expires = 1_800_000_000
    const envelope = validEnvelope({ expires_at: expires, name: 'report.pdf' })
    expect(() =>
      validateAttachmentEnvelopeV1Binding(envelope, expires, 'report.pdf'),
    ).not.toThrow()
  })

  it('rejects expiry mismatch (reference only)', () => {
    const envelope = validEnvelope({ expires_at: null })
    expect(() =>
      validateAttachmentEnvelopeV1Binding(envelope, 1_800_000_000, ''),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects expiry mismatch (envelope only)', () => {
    const envelope = validEnvelope({ expires_at: 1_800_000_001 })
    expect(() =>
      validateAttachmentEnvelopeV1Binding(envelope, null, ''),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects expiry mismatch (different values)', () => {
    const envelope = validEnvelope({ expires_at: 1_800_000_000 })
    expect(() =>
      validateAttachmentEnvelopeV1Binding(envelope, 1_800_000_001, ''),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects name mismatch (reference only)', () => {
    const envelope = validEnvelope({ name: '' })
    expect(() =>
      validateAttachmentEnvelopeV1Binding(envelope, null, 'report.pdf'),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects name mismatch (envelope only)', () => {
    const envelope = validEnvelope({ name: 'report.pdf' })
    expect(() =>
      validateAttachmentEnvelopeV1Binding(envelope, null, ''),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects name mismatch (different values)', () => {
    const envelope = validEnvelope({ name: 'report.pdf' })
    expect(() =>
      validateAttachmentEnvelopeV1Binding(envelope, null, 'other.txt'),
    ).toThrow(AttachmentEnvelopeError)
  })
})

describe('validateAttachmentExpiryBinding', () => {
  it('accepts both null', () => {
    expect(() => validateAttachmentExpiryBinding(null, null)).not.toThrow()
  })

  it('accepts both the same value', () => {
    expect(() =>
      validateAttachmentExpiryBinding(1_800_000_000, 1_800_000_000),
    ).not.toThrow()
  })

  it('rejects reference only', () => {
    expect(() => validateAttachmentExpiryBinding(1, null)).toThrow(
      AttachmentEnvelopeError,
    )
  })

  it('rejects envelope only', () => {
    expect(() => validateAttachmentExpiryBinding(null, 1)).toThrow(
      AttachmentEnvelopeError,
    )
  })
})

describe('validateAttachmentNameBinding', () => {
  it('accepts both empty', () => {
    expect(() => validateAttachmentNameBinding('', '')).not.toThrow()
  })

  it('accepts matching names', () => {
    expect(() =>
      validateAttachmentNameBinding('log.txt', 'log.txt'),
    ).not.toThrow()
  })

  it('rejects mismatched names', () => {
    expect(() =>
      validateAttachmentNameBinding('log.txt', 'data.csv'),
    ).toThrow(AttachmentEnvelopeError)
  })

  it('rejects reference-only name', () => {
    expect(() => validateAttachmentNameBinding('log.txt', '')).toThrow(
      AttachmentEnvelopeError,
    )
  })
})

describe('envelopeEqual', () => {
  it('returns true for identical envelopes', () => {
    const a = validEnvelope()
    const b = validEnvelope()
    expect(envelopeEqual(a, b)).toBe(true)
  })

  it('returns false when repository differs', () => {
    const a = validEnvelope()
    const b = validEnvelope({
      repository: `30617:${'e'.repeat(64)}:other-repo`,
    })
    expect(envelopeEqual(a, b)).toBe(false)
  })

  it('returns false when id differs', () => {
    const a = validEnvelope()
    const b = validEnvelope({ id: 'f'.repeat(64) })
    expect(envelopeEqual(a, b)).toBe(false)
  })

  it('returns true when expires_at matches (both null)', () => {
    const a = validEnvelope({ expires_at: null })
    const b = validEnvelope({ expires_at: null })
    expect(envelopeEqual(a, b)).toBe(true)
  })

  it('returns true when expires_at matches (both same value)', () => {
    const a = validEnvelope({ expires_at: 1_800_000_000 })
    const b = validEnvelope({ expires_at: 1_800_000_000 })
    expect(envelopeEqual(a, b)).toBe(true)
  })

  it('returns false when expires_at differs (one null)', () => {
    const a = validEnvelope({ expires_at: null })
    const b = validEnvelope({ expires_at: 1_800_000_000 })
    expect(envelopeEqual(a, b)).toBe(false)
  })
})