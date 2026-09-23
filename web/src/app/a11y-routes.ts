/**
 * The accessibility sweep manifest: the owner-facing routes the axe sweep
 * renders at 1280px and 360px in `web/e2e/accessibility.spec.ts`.
 *
 * This is the single source of truth for what the WCAG 2.1 AA baseline
 * (`docs/product/accessibility-baseline.md`) promises to keep axe-clean. Two
 * fences in `a11y-routes.test.ts` keep it honest:
 *
 *   1. Every owner-facing base path the router declares
 *      (`ownerFacingRoutePaths()`) appears here — so a new top-level route
 *      cannot land without joining the sweep.
 *   2. Every path here resolves to a real route (`matchRoute`) — so the sweep
 *      never chases a renamed or deleted path and quietly passes.
 *
 * Section and detail paths (e.g. `/settings/connection`, `/projects/example`)
 * are listed explicitly rather than enumerated: the sweep certifies a
 * representative path per section family, and the deliberate section-level
 * exclusions are recorded in the baseline document.
 */
export const A11Y_SWEEP_ROUTES: readonly string[] = [
  '/tasks',
  '/board',
  '/roadmap',
  '/projects',
  '/projects/example',
  '/cycles',
  '/cycles/example',
  '/dashboards',
  '/dashboards/example',
  '/inbox',
  '/triage',
  '/customers',
  '/customers/acme',
  '/admin',
  '/admin/customer-ops',
  '/settings',
  '/settings/connection',
  '/settings/evidence',
  '/settings/appearance',
  '/settings/storage',
  '/settings/service-worker',
  '/settings/queue',
  '/outbox',
]
