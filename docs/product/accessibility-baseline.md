# Accessibility baseline

**Status:** committed · **Level:** WCAG 2.1 AA · **Owner:** Manifest web product

This is the product commitment the `accessibility-baseline` acceptance criterion
measures against (`docs/acceptance/phase3-replacement-acceptance.md`, row 8). It
states the level we promise, the surface it covers, what it deliberately does
not cover, and where the promise is enforced. It is a commitment, not a report:
the evidence that we meet it today lives in `web/e2e/accessibility.spec.ts`.

## The commitment

The **owner-facing web application meets WCAG 2.1 Level AA.** Concretely, for
every covered route:

- **Automated conformance.** The rendered page carries no `axe-core` violation
  at the WCAG 2.0/2.1 A and AA rule levels — correct roles and names, sufficient
  colour contrast, labelled controls, valid landmark structure, no duplicate or
  missing ids. This is checked at two viewports (see Scope).
- **Keyboard operability.** Every view is reachable and operable by keyboard
  alone. A "Skip to content" link is the first tab stop, focus moves to
  `#main-content` on activation, focus is restored across navigation, and route
  changes are announced to assistive technology without a full-page reload.
- **Reduced motion is honoured.** When the operator opts into reduced motion (or
  the OS requests it), animated surfaces — presence, relay-health, pending-move
  ghosts — settle to a static, still-legible state and remain axe-clean.
- **Installability.** The app ships a valid web app manifest with icons and a
  registered service worker, so it is installable as a PWA and usable offline.

"Meets AA" is scoped to what these guards can prove plus the keyboard and
reduced-motion journeys below; it is not a claim about assistive-technology
vendor defects or content an operator's own data introduces at runtime.

## Scope — what "owner-facing" means, in code

Every route in this application is **owner-facing**: the whole product renders
inside one `ProductShell` for the repository operator and their collaborators.
The boundary is not a matter of judgement — it is the set returned by
`ownerFacingRoutePaths()` in `web/src/app/router.ts`, i.e. every path the router
serves without a path parameter (the `/` root alias excluded, because it renders
identically to `/tasks`).

The sweep covers **23 routes** — the manifest in `web/src/app/a11y-routes.ts` —
each rendered at **1280px** (desktop) and **360px** (mobile). It includes every
owner-facing index route, a representative section per section family
(`/admin/customer-ops`, `/settings/connection`, …), and a representative detail
route per entity family (`/projects/example`, `/customers/acme`, …). Beyond the
per-viewport axe sweep, the suite also proves the **keyboard-only shell journey**
and **explicit reduced-motion** behaviour, the **realtime surfaces under reduced
motion**, and **PWA installability**.

### Deliberate exclusions, and why

- **The `/` root alias** — renders identically to `/tasks`, which is swept.
- **Per-entity detail pages** (`/tasks/:id`, `/triage/:id`, …) — the static axe
  sweep uses one representative id per family; the parameterised task view is
  additionally exercised by the keyboard and reduced-motion journeys, which drive
  real navigation into `/tasks/:id`.
- **Every admin and settings *section* individually** — sections share one shell
  (`AdminScreen`, `SettingsView`); the sweep certifies the index plus one
  representative section. `/settings/identity` is exercised through the
  keyboard and reduced-motion journeys (the signer-connection flow) rather than
  the static per-viewport pass.

Narrowing the sweep below the owner-facing set defined above is a change to this
commitment, not a test edit — the fence in Enforcement makes that explicit.

## Non-goals

This baseline does **not** promise:

- **The guest / public surface as a distinct target.** A non-owner identity sees
  the *same* routes under authorization-limited data (see
  `web/e2e/guest-visibility.spec.ts`), rendered by the same components this
  baseline already covers; we do not separately certify every authorization
  variant of each page.
- **Third-party or handed-off content.** The app-install consent redirect to
  another origin and remote-signer (NIP-46 bunker) UIs live outside this app's
  DOM and are the responsibility of those origins.
- **Any particular animation meeting a motion bar.** The promise is that reduced
  motion is honoured, not that a specific effect is certified; the product ships
  no motion-heavy demo surface.
- **Localisation.** The app is English-only today; there is no translated or
  right-to-left surface to certify.

## Enforcement

The commitment is kept from silently decaying by a two-sided fence in
`web/src/app/a11y-routes.test.ts` (a unit test, so it runs on every
`make web-check`). It asserts that (1) every owner-facing route the router
declares appears in the axe-sweep manifest — so a new top-level route cannot land
without joining the sweep at both viewports — and (2) every path in the manifest
still resolves to a real route — so the sweep cannot quietly pass against renamed
or deleted paths. Adding an owner-facing route without a sweep entry fails
`make web-check` with a message naming the missing route and the file to edit.
The manifest the test guards, `web/src/app/a11y-routes.ts`, is the same list the
end-to-end sweep iterates, so the document, the fence, and the executed sweep
cannot drift apart.
