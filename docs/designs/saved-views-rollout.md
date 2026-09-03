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

## Item 2 — query optimization, projections, discovery, rebuild (landed)

**Storage.** Migration `0014_saved_views.sql` adds four generation-scoped, disposable tables — `saved_view_revisions`, `saved_view_projections`, `view_user_intent_revisions`, `view_user_intent_projections` — and nothing else. It performs no backfill and does not touch a task, team, grant, workflow, project, or cycle table: an existing index gains view state by rebuilding, not by translation. All four are in `generationScopedProjectionTables`, so a generation reset clears them, and all four cascade from `repository_generations`.

| Piece | Where |
|---|---|
| Records, keys, queries, canonical digests | `internal/indexstore/saved_view.go` |
| SQLite reads/writes | `internal/indexstore/sqlite/saved_view.go` |
| Migration | `internal/indexstore/sqlite/migrations/0014_saved_views.sql` |
| Per-identity folds and ingest | `internal/indexer/saved_view.go` |
| Rebuild re-derivation | `internal/indexer/rebuild.go` |
| AST → index query compiler | `internal/viewquery/compiler.go` |

**Settled decisions worth knowing before reading the code.**

- *One key per family, and they are different shapes.* A view is keyed by `(repository, scope_token, entity_id)` — the components of its `d` value minus the author — so two authors claiming one addressable identity are competing roots of one row, exactly as a relay would resolve them. An intent is keyed by `(repository, owner, intent_id)`, because every principal's intent about one view carries the *same* `d`: there the replaceable identity is genuinely `(author, d)`, and two owners are two rows.
- *Deletion stays terminal in the index.* A tombstone is the current revision, is excluded from ordinary listings, is retained and addressable, and a successor of it is refused with `view_succession_invalid` rather than resurrecting the identity.
- *Personal views need no discovery round of their own.* Their scope token is the repository, so round one of the existing bootstrap already carries them; the scope prefix inside the entity id keeps them from colliding with repository-wide views. Team views are fetched at the discovered-team anchor. Intents are repository-anchored in every case, including intents about team views, so a reader sees its own favorites without waiting on team discovery. `EntityBootstrapRounds` is unchanged.
- *No new task columns.* `TaskQuery` gained `ProjectIDs` and `TeamIDs`, applied before pagination over the projected checkpoint — exactly how the landed `CycleIDs` predicate already worked. Adding columns and backfilling every query document would have been a migration risk taken for an unproven selectivity win; the answer is identical either way, and a saved view that filters by project must not be told the predicate is unsupported.
- *Status is compared normalized on both sides.* Predicate values are required canonical lowercase, and the index stores a normalized status column, so the reference evaluator now trims and lowercases the task's status before comparing. Without that, a view filtering `status in ["open"]` matched in SQL and missed in the browser for a task recorded as `"Open"`.

**The agreement guarantee.** `viewquery.Compile` reports one of three capabilities and the stable reasons behind it:

| Capability | Meaning |
|---|---|
| `exact` | the compiled query selects exactly the reference matches over settled facts |
| `prefilter` | it selects a superset; every candidate must be evaluated before it is reported |
| `reference-only` | nothing narrowing could be extracted soundly; the candidate set is the repository |

Nothing beneath an `or` or a `not` is ever used to narrow — a disjunct is not a necessary condition — and an unexpressible predicate degrades the plan instead of being dropped or weakened. `internal/viewquery/parity_test.go` holds this to a generated corpus: 240 random ASTs over 60 tasks, plus single-edit mutants of one view, each checked for *no lost match* and, when the plan claims exactness, *set equality* against `savedview.Evaluate`. The corpus is required to produce all three capabilities, so it cannot quietly stop testing the interesting half.

That harness immediately earned itself: `SearchTasks` was silently ignoring the scope predicates in `SearchQuery.Filter`, so a text search combined with a cycle, project, or team filter returned rows the equivalent listing would have excluded. That is a landed defect predating saved views (`CycleIDs` was already affected); it is fixed in `internal/indexstore/sqlite/search.go` with the same pre-pagination filter the listing path uses.

**Rebuild.** Views and intents are re-derived from retained inputs by the same folds live ingestion runs, and both join `RepositoryProjectionSnapshot`, so a rebuild that reached a different current revision — or lost a tombstone — cannot compare equal to the generation it replaces. `TestSavedViewProjectionIsPermutationIndependent` and `TestSavedViewRebuildReproducesTheLiveProjection` are the acceptance criteria.

**Not in this item, by design.** Authorization is still fail-closed: `SavedViewAuthorizer` and `ViewUserIntentAuthorizer` are optional seams, and an indexer configured without them leaves view entities unresolved rather than admitting them. The policy implementation, the registry methods, and the CLI land in item 3.

**Rollback.** Migration 14 is additive and stores only disposable projections. There is no down migration: rollback means stopping writers, restoring a schema-13 backup or deleting the index, running the older binary, and rebuilding. A schema-13 binary refuses a schema-14 index rather than ignoring unknown tables.

## Item 3 — registry, authorization, native commands (pending)

Planned: caller-signed `view/create|share|update|delete|get|list|run` with expected-event CAS, personal/team/repository authority resolved against signed grants, `manifest view` CLI with NIP-46 signing and versioned envelopes.

## Item 4 — subscription intent and membership deltas (pending)

Planned: signed favorite/subscribe intent through the registry and CLI, plus deterministic generation-to-generation entering/leaving evidence for `nostrig-8pq`. Notification delivery, inbox state, and Slack delivery stay out of this bead.

## Rollback

Item 1 adds no storage and no migration. Rolling it back is reverting the commit: existing signed events of the two new families are simply unknown typed entities to an older binary, exactly as they were before the freeze.
