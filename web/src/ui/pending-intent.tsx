import type { PendingIntentOverlay } from '../app/pending-intents'

const wording: Readonly<Record<PendingIntentOverlay['phase'], string>> = {
  signed: 'signed locally',
  publishing: 'publishing to relays',
  published: 'published; outcome not yet known',
  acknowledged: 'acknowledged; awaiting local observation',
  conflicted: 'conflicted; inspect the outbox outcome',
  rejected: 'rejected; inspect the outbox outcome',
}

export function PendingIntentReceipt({ intent }: { intent: PendingIntentOverlay }) {
  return (
    <p class="notice" role="status" data-testid="pending-intent" data-phase={intent.phase}>
      Pending receipt: {intent.label} — {wording[intent.phase]}. Certified state is unchanged.
    </p>
  )
}
