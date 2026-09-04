import type { ComponentChildren } from 'preact'
import type { FreshnessEvidence } from '../../domain/store/evidence'

interface QualifiedBase {
  readonly evidence: FreshnessEvidence
}

export type QualifiedViewState<T> =
  | (QualifiedBase & { readonly kind: 'loading' })
  | (QualifiedBase & { readonly kind: 'ready'; readonly value: T })
  | (QualifiedBase & { readonly kind: 'proven-empty' })
  | (QualifiedBase & { readonly kind: 'nothing-proven' })
  | (QualifiedBase & { readonly kind: 'stale-offline'; readonly value: T | null })
  | (QualifiedBase & { readonly kind: 'pending-parent'; readonly value: T })
  | (QualifiedBase & { readonly kind: 'bounded-incomplete'; readonly value: T | null })
  | (QualifiedBase & { readonly kind: 'unauthorized' })
  | (QualifiedBase & { readonly kind: 'not-found' })
  | (QualifiedBase & { readonly kind: 'fatal-storage'; readonly message: string })

const labels: Readonly<Record<QualifiedViewState<unknown>['kind'], string>> = {
  loading: 'Loading relay-qualified results',
  ready: 'Relay-qualified result',
  'proven-empty': 'Proven empty',
  'nothing-proven': 'Nothing proven',
  'stale-offline': 'Stale or offline result',
  'pending-parent': 'Pending parent events',
  'bounded-incomplete': 'Bounded incomplete result',
  unauthorized: 'Unauthorized',
  'not-found': 'Not found',
  'fatal-storage': 'Local storage failure',
}

function detail<T>(state: QualifiedViewState<T>): string | null {
  switch (state.kind) {
    case 'loading': return 'Waiting for the semantic worker to qualify this view.'
    case 'ready': return null
    case 'proven-empty': return 'The configured relays completed this exact query and returned no results.'
    case 'nothing-proven': return 'No relay has completed this query. This is not proof that no results exist.'
    case 'stale-offline': return state.evidence.offline === true
      ? 'Offline: showing the last proven local result; it has not been re-checked.'
      : 'Showing a stale local result; it has not been re-checked while current.'
    case 'pending-parent': return 'Some events cannot be folded until their parent events are observed.'
    case 'bounded-incomplete': return 'The result is usable only within the evidence boundary shown for this query.'
    case 'unauthorized': return 'The connected identity is not authorized to view this result.'
    case 'not-found': return 'A complete qualified query did not find this item.'
    case 'fatal-storage': return state.message
  }
}

export function QualifiedView<T>({
  state,
  children,
}: {
  state: QualifiedViewState<T>
  children?: ComponentChildren | ((value: T) => ComponentChildren)
}) {
  const message = detail(state)
  const hasValue = 'value' in state && state.value !== null
  const rendered = typeof children === 'function'
    ? hasValue ? children(state.value as T) : null
    : children ?? null
  const fatal = state.kind === 'fatal-storage'

  return (
    <div
      class={`qualified-view qualified-view-${state.kind}`}
      data-testid="qualified-view"
      data-qualified-state={state.kind}
      role={fatal ? 'alert' : 'status'}
      aria-label={labels[state.kind]}
    >
      {message !== null && <p class="qualified-view-message"><strong>{labels[state.kind]}.</strong> {message}</p>}
      {rendered}
    </div>
  )
}

export function qualifiedEmptyState(evidence: FreshnessEvidence): QualifiedViewState<never> {
  if (evidence.coverage === 'complete') return { kind: 'proven-empty', evidence }
  if (evidence.coverage === 'stale') return { kind: 'stale-offline', evidence, value: null }
  if (evidence.reasons.includes('never-observed')) return { kind: 'nothing-proven', evidence }
  return { kind: 'bounded-incomplete', evidence, value: null }
}
