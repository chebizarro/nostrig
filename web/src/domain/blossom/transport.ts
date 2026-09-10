import { nip44 } from 'nostr-tools'
import { sha256 } from '@noble/hashes/sha256'
import { bytesToHex } from '@noble/hashes/utils'
import {
  attachmentEnvelopeError,
  envelopeEqual,
  validateAttachmentEnvelopeV1,
  validateAttachmentEnvelopeV1Binding,
  type AttachmentEnvelopeV1,
} from '../protocol/attachment-envelope'
import { padmeBucket } from '../protocol/padme'
import { stripBlossomExtension } from '../taskmodel/blossom'
import type { Signer, UnsignedEvent } from '../auth/signer'
import type { NostrEvent } from '../wire/nostr-event'

const schemaSealedAttachmentV1 = 'manifest.sealed-attachment.v1'

interface SealedAttachmentV1 {
  schema: string
  envelope: AttachmentEnvelopeV1
  plaintext: string
}

interface BlobDescriptor {
  url: string
  sha256: string
  size: number
  type: string
  uploaded: number
}

export interface Reference {
  url: string
  sha256: string
  size_bytes: number
  envelope: AttachmentEnvelopeV1
  name: string
  expires_at: number | null
}

export type Descriptor = Reference

function sha256Hex(data: Uint8Array): string {
  return bytesToHex(sha256(data))
}

function bytesToBase64(bytes: Uint8Array): string {
  let binary = ''
  for (let i = 0; i < bytes.length; i++) {
    binary += String.fromCharCode(bytes[i]!)
  }
  return btoa(binary)
}

function base64ToBytes(b64: string): Uint8Array {
  const binary = atob(b64)
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i)
  }
  return bytes
}

function copyOptionalInt64(value: number | null): number | null {
  return value === null ? null : value
}

const KIND_BLOSSOM_AUTH = 24242

export class BlossomClient {
  readonly serverURL: string
  readonly signer: Signer

  constructor(serverURL: string, signer: Signer) {
    if (!serverURL.trim()) {
      throw new Error('blossom server URL is required')
    }
    let u: URL
    try {
      u = new URL(serverURL.trim())
    } catch {
      throw new Error(`blossom server URL is not valid: ${JSON.stringify(serverURL)}`)
    }
    if (u!.protocol !== 'http:' && u!.protocol !== 'https:') {
      throw new Error(`blossom server URL is not valid: ${JSON.stringify(serverURL)}`)
    }
    if (!u!.host) {
      throw new Error(`blossom server URL has no host: ${JSON.stringify(serverURL)}`)
    }
    this.serverURL = serverURL.trim().replace(/\/$/, '')
    this.signer = signer
  }

  async upload(
    envelope: AttachmentEnvelopeV1,
    plaintext: Uint8Array,
    key: Uint8Array,
  ): Promise<Reference> {
    validateAttachmentEnvelopeV1(envelope)

    const plaintextHash = sha256Hex(plaintext)
    if (envelope.plaintext_digest !== plaintextHash) {
      throw new Error(
        `blossom upload: plaintext digest mismatch (expected ${envelope.plaintext_digest}, got ${plaintextHash})`,
      )
    }

    if (key.length !== 32 || key.every((b) => b === 0)) {
      throw new Error('blossom upload: epoch key material is required')
    }

    const frame: SealedAttachmentV1 = {
      schema: schemaSealedAttachmentV1,
      envelope: {
        ...envelope,
        expires_at: copyOptionalInt64(envelope.expires_at),
      },
      plaintext: bytesToBase64(plaintext),
    }

    const frameJSON = JSON.stringify(frame)
    const ciphertext = nip44.encrypt(frameJSON, key)
    const ciphertextBytes = new TextEncoder().encode(ciphertext)
    const ciphertextHash = sha256Hex(ciphertextBytes)

    const descriptor = await this.uploadBlob(ciphertextBytes)

    if (descriptor.sha256 !== ciphertextHash) {
      throw new Error(
        `blossom upload: sha256 mismatch (expected ${ciphertextHash}, got ${descriptor.sha256})`,
      )
    }

    const referenceURL = stripBlossomExtension(descriptor.url)
    let parsedURL: URL
    try {
      parsedURL = new URL(referenceURL)
    } catch {
      throw new Error(
        `blossom upload: server URL ${JSON.stringify(descriptor.url)} is not parseable`,
      )
    }
    if (
      parsedURL.protocol !== 'http:' &&
      parsedURL.protocol !== 'https:'
    ) {
      throw new Error(
        `blossom upload: server URL ${JSON.stringify(descriptor.url)} must be HTTP(S)`,
      )
    }
    if (!parsedURL.host) {
      throw new Error(
        `blossom upload: server URL ${JSON.stringify(descriptor.url)} has no host`,
      )
    }
    const pathBase = referenceURL.split('/').pop()
    if (pathBase !== ciphertextHash) {
      throw new Error(
        `blossom upload: server URL ${JSON.stringify(descriptor.url)} is not a content-addressed URL ending in ${ciphertextHash}`,
      )
    }

    const sealedEnvelope: AttachmentEnvelopeV1 = {
      ...envelope,
      expires_at: copyOptionalInt64(envelope.expires_at),
    }

    return {
      url: referenceURL,
      sha256: descriptor.sha256,
      size_bytes: padmeBucket(ciphertextBytes.length),
      envelope: sealedEnvelope,
      expires_at: copyOptionalInt64(envelope.expires_at),
      name: envelope.name,
    }
  }

  async download(
    reference: Reference,
    key: Uint8Array,
  ): Promise<Uint8Array> {
    const err = attachmentEnvelopeError()
    try {
      validateAttachmentEnvelopeV1Binding(
        reference.envelope,
        reference.expires_at,
        reference.name,
      )
    } catch {
      throw err
    }

    if (
      reference.sha256.length !== 64 ||
      reference.sha256 !== reference.sha256.toLowerCase()
    ) {
      throw err
    }
    const decoded = hexToBytes(reference.sha256)
    if (!decoded || decoded.length !== 32) {
      throw err
    }

    const stored = await this.downloadBlob(reference.sha256)
    const actualCiphertextHash = sha256Hex(stored)
    if (actualCiphertextHash !== reference.sha256) {
      throw err
    }

    if (key.length !== 32 || key.every((b) => b === 0)) {
      throw err
    }

    let opened: string
    try {
      opened = nip44.decrypt(new TextDecoder().decode(stored), key)
    } catch {
      throw err
    }

    let frame: SealedAttachmentV1
    try {
      frame = JSON.parse(opened) as SealedAttachmentV1
    } catch {
      throw err
    }

    if (
      frame.schema !== schemaSealedAttachmentV1 ||
      !envelopeEqual(frame.envelope, reference.envelope)
    ) {
      throw err
    }

    const plaintext = base64ToBytes(frame.plaintext)
    if (sha256Hex(plaintext) !== reference.envelope.plaintext_digest) {
      throw err
    }

    return plaintext
  }

  private async createAuthEvent(
    content: string,
    extraTags: (readonly string[])[],
  ): Promise<NostrEvent> {
    const now = Math.floor(Date.now() / 1000)
    const unsigned: UnsignedEvent = {
      kind: KIND_BLOSSOM_AUTH,
      created_at: now,
      tags: [
        ['expiration', String(now + 60)],
        ...extraTags,
      ],
      content,
    }
    return this.signer.sign(unsigned)
  }

  private async authorizationHeader(
    content: string,
    extraTags: (readonly string[])[],
  ): Promise<string> {
    const signed = await this.createAuthEvent(content, extraTags)
    return `Nostr ${btoa(JSON.stringify(signed))}`
  }

  private async uploadBlob(data: Uint8Array): Promise<BlobDescriptor> {
    const sha256hex = sha256Hex(data)
    const auth = await this.authorizationHeader('Upload blob', [
      ['t', 'upload'],
      ['x', sha256hex],
      ['size', String(data.length)],
    ])

    const response = await fetch(`${this.serverURL}/upload`, {
      method: 'PUT',
      headers: {
        'Content-Type': 'application/octet-stream',
        Authorization: auth,
      },
      body: Buffer.from(data),
    })
    if (!response.ok) {
      const reason = await response.text().catch(() => '')
      throw new Error(
        `upload returned an error (${response.status}): ${reason}`,
      )
    }
    return (await response.json()) as BlobDescriptor
  }

  private async downloadBlob(sha256hex: string): Promise<Uint8Array> {
    const auth = await this.authorizationHeader('Download blob', [
      ['t', 'get'],
      ['x', sha256hex],
    ])

    const response = await fetch(`${this.serverURL}/${sha256hex}`, {
      headers: { Authorization: auth },
    })
    if (!response.ok) {
      throw new Error(
        `${sha256hex} is not present: ${response.status}`,
      )
    }
    return new Uint8Array(await response.arrayBuffer())
  }
}

function hexToBytes(hex: string): Uint8Array | undefined {
  if (!/^[0-9a-fA-F]+$/.test(hex) || hex.length % 2 !== 0) {
    return undefined
  }
  const bytes = new Uint8Array(hex.length / 2)
  for (let i = 0; i < hex.length; i += 2) {
    bytes[i / 2] = Number.parseInt(hex.slice(i, i + 2), 16)
  }
  return bytes
}