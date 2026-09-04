/** @vitest-environment jsdom */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/preact'
import { useState } from 'preact/hooks'
import { afterEach, describe, expect, it } from 'vitest'
import type { ProductRoute } from '../../app/router'
import { ProductShell } from './ProductShell'

afterEach(cleanup)

function Harness() {
  const [route, setRoute] = useState<ProductRoute>({ name: 'tasks' })
  const label = route.name === 'board' ? 'Board' : 'Tasks'
  return (
    <ProductShell route={route} onNavigate={setRoute} status={<span>offline</span>}>
      <section><h2 data-route-heading>{label}</h2><button type="button">Action</button></section>
    </ProductShell>
  )
}

describe('ProductShell keyboard navigation', () => {
  it('provides a skip link to the main landmark', () => {
    render(<Harness />)
    const skip = screen.getByRole('link', { name: 'Skip to content' })
    expect(skip).toHaveAttribute('href', '#main-content')
    expect(document.querySelector('main')).toHaveAttribute('id', 'main-content')
  })

  it('navigates without reload and marks the current route', async () => {
    render(<Harness />)
    fireEvent.click(screen.getByRole('link', { name: 'Board' }))
    expect(screen.getByRole('heading', { name: 'Board' })).toBeVisible()
    expect(screen.getByRole('link', { name: 'Board' })).toHaveAttribute('aria-current', 'page')
    await waitFor(() => expect(screen.getByTestId('route-announcer')).toHaveTextContent('Navigated to Workflow board'))
  })

  it('restores focus to the route heading after navigation', async () => {
    render(<Harness />)
    fireEvent.click(screen.getByRole('link', { name: 'Board' }))
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Board' })).toHaveFocus())
  })
})
