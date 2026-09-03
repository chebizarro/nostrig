# Saved views rollout

Status: **protocol and reference semantics landed; projection, registry, commands, and subscription intent pending.**

Bead: `nostrig-r2y` (Phase 2, saved views/search). This document tracks the rollout of the saved-view family across its four sequential work items. It is updated as each item lands; nothing below describes an intention, only what is in the tree.

## Why the view is the authority

A saved view is signed state, and the index is disposable. That ordering is not a preference — the web client is a relay-only Nostr peer, so it fetches view events directly from relays and has to answer them without a server. If the semantics lived in SQL, the browser could not reproduce them; if they lived in an API, the view would not be a Nostr artifact at all.

So the contract is: the payload carries a bounded declarative AST, the reference evaluator in `internal/savedview` is the semantics, and every optimization — SQL compilation, FTS candidates, cached projections — must agree with it or fall back to it. A golden corpus in `internal/savedview/testdata/v1` is what makes "a TypeScript port means the same thing" checkable rather than asserted.

## Item 1 — protocol and reference semantics (landed)

**Wire contract.** `manifest.saved-view.v1` and `manifest.view-user-intent.v1` are frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §5.4. Both are closed typed kind-30910 payloads decoded strictly by `ValidateCollaborationEntityEvent`, so an untyped or unknown-field payload is now a refusal rather than an accepted unknown.

| Piece | Where |
|---|---|
| View schema, AST, bounds, canonicalization, digests | `internal/protocol/saved_view.go` |
| Per-user favorite/subscription intent | `internal/protocol/view_user_intent.go` |
| Entity type and namespace registration | `internal/protocol/kinds.go` |
| Typed kind-30910 dispatch | `internal/protocol/validate.go` |
| Reference evaluator, facts, evidence | `internal/savedview/{types,canonical,evaluator}.go` |
| Cross-language golden vectors | `internal/savedview/testdata/v1/*.json` |

**Settled decisions worth knowing before reading the code.**

- *Scope is inside the identity.* The generic entity ID is `<scope>.<view-id>`, so scope is inside `d` and inside the coordinate. Personal and repository views share the repository anchor; without the prefix, one author's personal `triage` and repository-wide `triage` would be one replaceable event governed by two different authorization rules.
- *No anchor exception.* Because each scope's token is also its anchor, the generic rule — one `a` tag exactly equal to content `scope` — holds unchanged. Personal views are still discovered in the repository round a client already runs.
- *Favorites are not view state.* They live in the owner-authored intent entity. A favorite inside a shared view would make marking your own favorite a rewrite of everyone else's view.
- *Deletion is terminal.* A tombstone carries no question and accepts no successor; recreating means a new stable ID. There is no restore in v1.
- *Unknown is a value.* Evaluation is three-valued. Incomplete task projections, incomplete graph snapshots, and undecryptable text produce unknown, which is reported — never rounded to "does not match".
- *One instant, one zone.* Relative date bounds are resolved once against an explicitly supplied evaluation instant in the view's IANA zone. The golden corpus includes a spring-forward day, where the local day is 23 hours long, precisely because a UTC shortcut passes every test that avoids one.
- *One tokenizer.* Full-text terms are stored already normalized by `internal/search`, which the protocol package imports rather than reimplements. A second tokenizer would be a second definition of "matches".

**Rules that hold the design in place.**

- `internal/savedview/purity_test.go` fails if the evaluator's import graph ever reaches an index, a store, a service, or SQL. The evaluator must remain runnable wherever the signed bytes are.
- `internal/dependency/saved_view_relations_test.go` fails if the graph relation vocabulary and the view relation vocabulary drift apart.
- `cmd/bd/view_exposure_test.go` fails if any view command or flag appears in the bd compatibility shim. Beads has no view vocabulary; a shim would invent a mapping no Beads corpus could round-trip.

**Not in this item, by design.** No index schema, no projection, no discovery filter change, no registry method, no CLI, no authorization decision. Publishing, projecting, running, and subscribing land in items 2 through 4.

## Item 2 — query optimization, projections, discovery, rebuild (pending)

Planned: AST→`indexstore.TaskQuery`/`SearchQuery` capability analysis with explicit fallback, project/cycle/team facts on the query document, `0014_saved_views.sql`, indexer fold and discovery at both anchors, SQL/reference parity tests.

## Item 3 — registry, authorization, native commands (pending)

Planned: caller-signed `view/create|share|update|delete|get|list|run` with expected-event CAS, personal/team/repository authority resolved against signed grants, `manifest view` CLI with NIP-46 signing and versioned envelopes.

## Item 4 — subscription intent and membership deltas (pending)

Planned: signed favorite/subscribe intent through the registry and CLI, plus deterministic generation-to-generation entering/leaving evidence for `nostrig-8pq`. Notification delivery, inbox state, and Slack delivery stay out of this bead.

## Rollback

Item 1 adds no storage and no migration. Rolling it back is reverting the commit: existing signed events of the two new families are simply unknown typed entities to an older binary, exactly as they were before the freeze.
