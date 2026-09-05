import type { Coverage, FreshnessEvidence, GapReason } from '../app/view-models'
import { QualifiedView, qualifiedEmptyState } from './components/qualified-view'

/**
 * How a view says what it knows.
 *
 * Every list in this app renders a count, and a count without a verdict is a
 * claim the user cannot check. So the verdict travels with the data and is
 * rendered next to it -- not in a status bar somewhere, and not as a colour
 * alone.
 *
 * `bounded_incomplete` is a designed state, not an error. Under checkpoint-first
 * reading it is the *expected* verdict for a task, and styling it as a failure
 * would train people to ignore the one signal that tells them what they are
 * looking at.
 */

const COVERAGE_LABEL: Readonly<Record<Coverage, string>> = {
  complete: 'complete',
  stale: 'stale',
  bounded_incomplete: 'partial',
}

const COVERAGE_MEANING: Readonly<Record<Coverage, string>> = {
  complete: 'Everything the configured relays hold for this query. Not everything that exists.',
  stale: 'Last proven while connected. Nothing has been re-checked since.',
  bounded_incomplete: 'Some part of this answer is unproven. The gaps are listed below.',
}

const GAP_MEANING: Readonly<Record<GapReason, string>> = {
  'never-observed': 'no relay has answered this query yet',
  'no-eose': 'a relay never said it had reached the end of its store',
  'relay-error': 'a relay reported an error',
  'relay-disconnected': 'a relay disconnected; this answer stays partial until its replacement subscription reaches end of stored events',
  'relay-closed-subscription': 'a relay closed the subscription before answering',
  'relay-unreachable': 'a relay could not be reached',
  'rejected-events': 'a relay sent something this client refused, so the rest of its answer is unproven',
}

export function CoverageBadge({ coverage }: { coverage: Coverage }) {
  return (
    <span class={`badge badge-${coverage}`} data-testid="coverage" data-coverage={coverage}>
      {COVERAGE_LABEL[coverage]}
    </span>
  )
}

export function EvidencePanel({
  evidence,
  subject,
}: {
  evidence: FreshnessEvidence
  subject: string
}) {
  return (
    <details class="evidence" data-testid="evidence-panel" data-coverage={evidence.coverage}>
      <summary>
        <CoverageBadge coverage={evidence.coverage} /> <span>{subject}</span>
      </summary>
      <p>{COVERAGE_MEANING[evidence.coverage]}</p>
      {evidence.reasons.length !== 0 && (
        <ul data-testid="evidence-gaps">
          {evidence.reasons.map((reason) => (
            <li key={reason}>
              <code>{reason}</code> — {GAP_MEANING[reason]}
            </li>
          ))}
        </ul>
      )}
      <dl>
        <dt>relays asked</dt>
        <dd>{evidence.relays.length === 0 ? 'none' : evidence.relays.join(', ')}</dd>
        <dt>relays that answered</dt>
        <dd>{evidence.relaysAnswering.length === 0 ? 'none' : evidence.relaysAnswering.join(', ')}</dd>
        <dt>queries</dt>
        <dd>{evidence.filterDigests.length === 0 ? 'none' : `${evidence.filterDigests.length} filter set(s)`}</dd>
        <dt>last proven</dt>
        <dd>
          {evidence.lastSuccessAt === null
            ? 'never'
            : new Date(evidence.lastSuccessAt).toISOString()}
        </dd>
      </dl>
    </details>
  )
}

/**
 * A count that cannot be read as exhaustive unless it is.
 *
 * "3 tasks" and "3 tasks so far" are different statements, and the difference is
 * the whole point of this application.
 */
export function QualifiedCount({
  count,
  noun,
  coverage,
}: {
  count: number
  noun: string
  coverage: Coverage
}) {
  const plural = count === 1 ? noun : `${noun}s`
  return (
    <span data-testid="qualified-count">
      {count} {plural}
      {coverage === 'complete' ? '' : coverage === 'stale' ? ' (as last proven)' : ' so far'}
    </span>
  )
}

/**
 * The empty state, which has to distinguish two very different facts: nothing
 * was found, and nothing was looked for or proven. Presenting the second as the
 * first is how an outage becomes "the project has no tasks".
 */
export function EmptyState({
  evidence,
  nothingObserved,
  nothingMatched,
}: {
  evidence: FreshnessEvidence
  nothingObserved: string
  nothingMatched: string
}) {
  const unproven = evidence.coverage !== 'complete'
  return (
    <div class="empty" data-testid="empty-state" data-unproven={String(unproven)}>
      <QualifiedView state={qualifiedEmptyState(evidence)}>
        <p>{unproven ? nothingObserved : nothingMatched}</p>
      </QualifiedView>
    </div>
  )
}
