import { coordinateParts } from '../domain/protocol/coordinates'

export type { Coverage, FreshnessEvidence, GapReason } from '../domain/store/evidence'
export type { QueueEntrySummary, RelayHealthView, StorageDiagnostics, StorageResetMode } from '../worker/messages'
export type { QueryOutcome } from './session'

/**
 * The owner pubkey a repository coordinate names, for presentation.
 *
 * This exists so a `.tsx` surface can show who signs repository-wide state
 * without importing `domain/protocol` (which product-boundaries.test.ts
 * forbids of Preact modules) and without hand-parsing the coordinate with
 * `split(':')[1]`, which the certified `coordinateParts` is exactly the
 * primitive for. The repository coordinate a snapshot carries is Worker-
 * validated, so the parse does not fail here.
 */
export function repositoryOwner(repository: string): string {
  return coordinateParts(repository).author
}
