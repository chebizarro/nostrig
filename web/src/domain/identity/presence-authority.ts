import { isLowerHex } from '../protocol/coordinates'

export interface PresenceVisibilityPrincipal {
  readonly rootPubkey: string
  readonly readable: boolean
  /** Signed revisions proving this principal's current visibility. */
  readonly evidenceEventIds: readonly string[]
}

export interface PresenceVisibilityEvidence {
  readonly complete: boolean
  readonly reason?: string
  readonly principals: readonly PresenceVisibilityPrincipal[]
}

export type PresenceAuthorityResult =
  | { readonly kind: 'accepted'; readonly recipients: readonly string[]; readonly evidenceEventIds: readonly string[] }
  | { readonly kind: 'refused'; readonly reason: 'incomplete-evidence' | 'no-recipients' | 'recipient-overflow' | 'invalid-evidence' }

/**
 * Derives the exact relay-visible recipient set from one complete signed
 * visibility cut. It never truncates and never substitutes an empty broadcast.
 */
export function derivePresenceRecipients(evidence: PresenceVisibilityEvidence): PresenceAuthorityResult {
  if (!evidence.complete) return { kind: 'refused', reason: 'incomplete-evidence' }
  const recipients = new Set<string>()
  const revisions = new Set<string>()
  for (const principal of evidence.principals) {
    if (!isLowerHex(principal.rootPubkey, 32) || principal.evidenceEventIds.length === 0 || principal.evidenceEventIds.some((id) => !isLowerHex(id, 32))) {
      return { kind: 'refused', reason: 'invalid-evidence' }
    }
    if (!principal.readable) continue
    recipients.add(principal.rootPubkey)
    for (const eventId of principal.evidenceEventIds) revisions.add(eventId)
  }
  if (recipients.size === 0) return { kind: 'refused', reason: 'no-recipients' }
  if (recipients.size > 32) return { kind: 'refused', reason: 'recipient-overflow' }
  return { kind: 'accepted', recipients: [...recipients].sort(), evidenceEventIds: [...revisions].sort() }
}
