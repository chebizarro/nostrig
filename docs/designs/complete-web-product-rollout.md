# Complete web product rollout (e54.1–e54.7)

Status: complete. The web client is a Nostr-first browser peer: product data is discovered as signed events over configured relays, verified/materialized in the semantic Worker, and rendered by Preact only with Worker-qualified evidence. No browser product path depends on an HTTP API, CLI, daemon, or localhost fallback.

## What landed

- **e54.1 — Product shell:** closed product routes, semantic navigation/breadcrumbs, skip link, focus restoration, route announcements, qualified view states, reduced-motion/focus tokens, and axe coverage.
- **e54.2 — Task workspace:** one-generation task workspace, causal/materializer-ordered timeline, checkpoint history boundary, inspectable conflicts, and typed resolution planning against existing mutation methods.
- **e54.3 — Boards:** workflow-revision and certified saved-view boards, qualified counts and unresolved states, accessible pointer/keyboard moves, and materialization-before-move presentation.
- **e54.4 — Roadmap:** the test-only Go roadmap exporter and byte-certified pure TypeScript `deriveRoadmap`, with one result shared by chart, table, project, and cycle views.
- **e54.5 — Triage:** the test-only Go intake-fold exporter, strict shared operation-envelope decoding, outsider discovery without an author filter, visibility-before-counts, typed triage actions, and accessible intake views.
- **e54.6 — Administration:** Worker-qualified signed-policy/grant authority, visibility-before-counts, registry-typed grant/revoke/workflow/template actions, and accessible administration panels.
- **e54.7 — Local closure:** versioned local settings, ordered relay defaults, production `wss://` enforcement, abortable reconfiguration, ephemeral signer secrets, freshness/appearance/storage/application-shell/queue settings panels, source boundary tests, and complete-product accessibility/network acceptance.

## Certified web corpora added in Phase 3

Two Go test-only exporters are consumed in place by pure TypeScript implementations:

1. `internal/project/testdata/web/v1/roadmap.json`
2. `internal/intake/testdata/web/v1/intake-fold.json`

The earlier materializer, saved-view, notification, task-template, mutation-contract, and dependency-edge fixtures remain byte-pinned. Service-worker caching covers versioned static assets only; offline reads remain qualified from retained IndexedDB relay evidence and are never upgraded by cache availability.

## Local settings and storage boundary

`LocalClientSettings` contains local repository/coordinator/relay selection, signer mode, freshness horizon, theme, and reduced-motion preference. Local preferences cannot grant signed repository authority. The canonical relay defaults remain ordered as `wss://relay.sharegap.net`, then `wss://nos.lol`; normalization deduplicates without reordering. Production accepts only secure relay WebSockets; development/test accepts plaintext only for loopback.

NIP-46 connect secrets, signer handles, decrypted payloads, and private keys remain in memory. A bunker URL is persisted only when it has no `secret` parameter. Diagnostic export is redacted. Projection reset rebuilds disposable projections and preserves verified raw events and the durable signed queue; observed-evidence reset deletes raw evidence/coverage/inbox/projections but preserves the queue; full local reset explicitly deletes the queue as well. Every destructive choice requires separate confirmation.

## Deliberate omissions

This workstream does not add project/cycle editing to administration, integration administration, notification-worker configuration, epoch-key management, OAuth, local ACL authority, optimistic semantic materialization, a new event schema, an HTTP data path, or a service-worker data cache. Those remain separate workstreams. Relay publication acknowledgement alone never changes a product projection; the newly signed event must be observed and materialized.

## Acceptance gates

The close gate is `make web-test web-build`, the hermetic Playwright suite (including complete-product, accessibility, network denial, and offline shell), `go build ./...`, `go test ./...`, and `make compat`. Corpus digests must be identical before and after the work.
