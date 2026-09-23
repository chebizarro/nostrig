import { describe, expect, it } from 'vitest'
import { A11Y_SWEEP_ROUTES } from './a11y-routes'
import { matchRoute, ownerFacingRoutePaths } from './router'

// The two-sided fence that keeps the accessibility baseline honest. See
// docs/product/accessibility-baseline.md and a11y-routes.ts.
describe('accessibility sweep coverage', () => {
  it('sweeps every owner-facing route the router declares', () => {
    const swept = new Set(A11Y_SWEEP_ROUTES)
    const missing = ownerFacingRoutePaths().filter((path) => !swept.has(path))
    expect(
      missing,
      `owner-facing route(s) declared in router.ts but missing from the axe sweep — ` +
        `add them to web/src/app/a11y-routes.ts (they run at 1280px and 360px): ${missing.join(', ')}`,
    ).toEqual([])
  })

  it('sweeps only paths the router still serves', () => {
    const unroutable = A11Y_SWEEP_ROUTES.filter((path) => matchRoute(path) === null)
    expect(
      unroutable,
      `axe sweep path(s) that no longer resolve to a route — ` +
        `remove or fix them in web/src/app/a11y-routes.ts: ${unroutable.join(', ')}`,
    ).toEqual([])
  })
})
