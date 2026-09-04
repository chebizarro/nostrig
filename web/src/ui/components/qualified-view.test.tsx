/** @vitest-environment jsdom */
import { cleanup, render, screen } from '@testing-library/preact'
import { afterEach, describe, expect, it } from 'vitest'
import type { FreshnessEvidence } from '../../domain/store/evidence'
import { QualifiedView, type QualifiedViewState } from './qualified-view'
import { formatAxeViolations, runAxe } from '../../test/a11y'

afterEach(cleanup)

const evidence: FreshnessEvidence = {
  coverage: 'bounded_incomplete',
  reasons: ['never-observed'],
  relays: [],
  relaysAnswering: [],
  filterDigests: [],
  lastSuccessAt: null,
  highWaterCreatedAt: null,
}

const states: readonly { state: QualifiedViewState<string>; text: string }[] = [
  { state: { kind: 'loading', evidence }, text: 'Waiting for the semantic worker' },
  { state: { kind: 'ready', evidence: { ...evidence, coverage: 'complete', reasons: [] }, value: 'result' }, text: 'rendered result' },
  { state: { kind: 'proven-empty', evidence: { ...evidence, coverage: 'complete', reasons: [] } }, text: 'completed this exact query' },
  { state: { kind: 'nothing-proven', evidence }, text: 'not proof that no results exist' },
  { state: { kind: 'stale-offline', evidence: { ...evidence, coverage: 'stale', offline: true }, value: null }, text: 'Offline' },
  { state: { kind: 'pending-parent', evidence, value: 'result' }, text: 'parent events' },
  { state: { kind: 'bounded-incomplete', evidence, value: null }, text: 'evidence boundary' },
  { state: { kind: 'unauthorized', evidence }, text: 'not authorized' },
  { state: { kind: 'not-found', evidence }, text: 'did not find' },
  { state: { kind: 'fatal-storage', evidence, message: 'Indexed storage could not be opened.' }, text: 'could not be opened' },
]

describe('QualifiedView', () => {
  it('has no axe violations for qualified status messaging', async () => {
    render(<QualifiedView state={{ kind: 'nothing-proven', evidence }} />)
    const results = await runAxe(screen.getByTestId('qualified-view'))
    expect(results.violations, formatAxeViolations(results)).toEqual([])
  })

  it.each(states)('renders the $state.kind state visibly and programmatically', ({ state, text }) => {
    render(
      <QualifiedView state={state}>
        {state.kind === 'ready' ? () => <p>rendered result</p> : null}
      </QualifiedView>,
    )
    const boundary = screen.getByTestId('qualified-view')
    expect(boundary).toHaveAttribute('data-qualified-state', state.kind)
    expect(boundary).toHaveTextContent(text)
    expect(boundary).toHaveAccessibleName()
    expect(boundary).toHaveAttribute('role', state.kind === 'fatal-storage' ? 'alert' : 'status')
  })
})
