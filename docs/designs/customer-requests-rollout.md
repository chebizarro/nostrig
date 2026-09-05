# Customer requests / SLA rollout (nostrig-4k5)

The workstream that makes customer-facing work a first-class, signed,
replayable part of the repository: a customer directory, external conversation
references, per-tier SLA policies with honest breach alerts, tier-driven
routing, service-verified reports, and a browser surface that validates and
projects all of it. Six items, landed in order, each on the disciplines the
earlier phases froze.

## Schema names

All under existing kinds — no new Nostr kind anywhere in the workstream.

| Schema | Kind | Lineage | Item |
|---|---|---|---|
| `manifest.customer.v1` | 30910 | `customer:<repo>:<id>`, per-customer revision chain | 1 ([customer-directory-rollout.md](customer-directory-rollout.md)) |
| `manifest.conversation-origins.v1` | 30910 | `conversation-origins:<repo>:current`, owner-signed | 2 ([conversation-links-rollout.md](conversation-links-rollout.md)) |
| `manifest.conversation-mutation.v1` | 1900 (`conversation` domain) | link/unlink observed-remove set per target | 2 |
| `manifest.sla-policy.v1` | 30910 | `sla-policy:<repo>:current`, owner-or-admin | 3 ([sla-policy-rollout.md](sla-policy-rollout.md)) |
| `manifest.notification-timer-source.v2` | derived fact (not an event) | customer-tier timer identity, v1 frozen | 3 |
| `manifest.notification-rules.v3` | evaluator revision | four customer-SLA rules | 3 |
| `manifest.routing-rule.v1` | 30910 | `routing-rules:<repo>:current`, ordered, first-match-wins | 4 ([routing-rules-rollout.md](routing-rules-rollout.md)) |
| `manifest.customer-report.v1` | derived report (never published) | window question over retained history | 5 ([customer-report-rollout.md](customer-report-rollout.md)) |

Index migrations 19–22; catalog and mutation-contract goldens regenerated at
each step. Registry methods: `customer/*` (5), `conversation/origins-set`,
`conversation/link|unlink|list`, `sla/policy-set|policy-get`,
`routing/rules-set|rules-get`, applied through the ordinary caller-signed
coordinator path with CAS.

## Boundaries — who derives what

These are deliberate divisions of labour, not gaps:

- **Breach derivation is worker-only.** The notification worker owns the
  durable timer sidecar, the complete-snapshot reconciliation that cancels
  superseded clocks by key, and the idempotent alert submission under the
  frozen four-field key. The browser VALIDATES the sla-policy entity and
  DISPLAYS clock states at a named render cut (certified fold + signed policy,
  explicitly qualified on screen); it never derives or publishes an alert. The
  V3 rule vocabulary ships to the browser as display vectors only.
- **Attainment reports are CLI-only.** `manifest customer report` is a
  one-transaction read over retained canonical history with per-relay coverage
  consulted and a facts digest a verifier recomputes. A browser cannot see
  relay coverage the same way and does not pretend to: the customers screen
  shows per-customer request lists with qualified clock states and states
  plainly that full attainment reports come from the CLI derivation.
- **Routing application is the development-automation principal.** An ordinary
  granted robot signing ordinary `triage/route` operations through the
  exact-artifact journal — never a silent mutation, never a new actor.
- **Conversation references are references.** No component — coordinator,
  indexer, worker, CLI, or browser — ever dereferences a conversation URL.

## Web surface (item 6)

The corpus debt flagged in items 2–4 is paid: Go-owned vectors under
`internal/protocol/testdata/web/v1/` (`conversation-fold.json`,
`customer-entities.json`) certify the TS conversation fold and the typed
validators for all four entity families byte- and error-identically, read in
place, with purity and arrival-permutation tests. The Go conversation fold was
extracted into `protocol.FoldConversationHistory` so the indexer and the
vector generator share one implementation by construction.

Surface: a grants-gated customer directory (`/customers`, visibility before
counts — an ungranted identity learns neither rows nor how many exist),
customer detail with linked requests and qualified SLA clocks, tier and clock
badges plus safe outbound conversation anchors (`rel="noopener noreferrer"`,
`target="_blank"`) on triage, an admin **Customer operations** panel driving
`routing/rules-set`, `sla/policy-set`, and `conversation/origins-set` as typed
registry actions under CAS, and the honest reports panel described above.
Existing corpora unchanged; entity filter digest regenerated on both sides in
lock-step; axe-clean on the new routes at both viewports.

## Deferrals

- **Email/support-tool conversation ingestion → `nostrig-8h5`.** This
  workstream ships references and origins policy; ingesting external thread
  content is a separate trust boundary.
- **Business-hours/calendar SLA windows → a NEW schema name** (for example
  `manifest.sla-policy-business-hours.v1`). V1 targets are calendar seconds by
  frozen rule; a calendar-dependent deadline would need the calendar itself to
  be signed state.
- **Web materialization of breach facts** stays worker-only as stated above —
  a future item that wanted browser-side derivation would port the V3
  evaluator and v2 timer sources under the certification discipline, not relax
  the boundary.
