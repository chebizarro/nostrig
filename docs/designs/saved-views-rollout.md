# Saved views rollout

Status: **complete.** All four work items landed; `nostrig-r2y` is done.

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

## Item 3 — registry, authorization, native commands (landed)

**Authorization.** `internal/coordination/saved_view.go` implements both index-time seams, and the two scopes are governed by different rules on purpose.

| Scope / family | Rule |
|---|---|
| personal view | authorship, and nothing else: the signer must be the owner the coordinate names, or a key resolver-certified delegation proves is acting for that owner |
| team view | a complete, active grant for this repository **and this exact team** whose method scope admits the action's method, with an administrative effective role |
| repository view | the repository owner, or the same administrative grant resolved repository-wide |
| view intent | owner-only, in every case, including a Slack-channel target |

The repository owner is deliberately *not* admitted to another principal's personal view. Repository authority is the power to decide what the repository does, not the power to rewrite what somebody has saved for themselves; admitting it would make "personal" a label rather than a rule. In the other direction, personal authorship never bootstraps shared authority, because the two actions resolve to two different methods (`view/create` and `view/share`) and a grant naming one does not admit the other. A root revision must additionally name its own author as owner: opening an identity in somebody else's name is a claim rather than a fact.

Delivery-target authority for a Slack channel is not decided here. Nothing delivers yet, and an authority rule for a channel this contract does not deliver to would be a rule with no observable meaning; it belongs with the workstream that gives it one.

**Registry and publication.** Eleven methods land: `view/create|share|update|delete` and `view/get|list|run`, plus `view/favorite|unfavorite|subscribe|unsubscribe` for the intent family. All publication methods are `OfflineQueueNever` — their CAS basis is the projected current revision, which only exists at submission time. The preparers in `saved_view_mutation.go` and `view_user_intent_mutation.go` verify the caller's signature, require both concurrency tokens (the RPC's `expected_event_id` and the payload's own `previous_event_id`) to name the projected revision, refuse a successor stamped at or before the revision it replaces, treat an exact resubmission as idempotent, and republish the caller's bytes unchanged. The service never authors a view.

The command chooses the transition, not the payload: a share cannot be published under create authority or the other way round, and the same rule is checked twice — once at the wire, before authorization, and once at preparation.

**Reads and visibility.** `view/get` and `view/list` enforce personal ownership strictly: a listing filters before it returns, and a read of somebody else's personal view is refused exactly as a read of one that does not exist, because telling a caller that it exists but is not theirs is itself a disclosure. Team views resolve against the team's own grants when the service runs on signed grants; in legacy static mode repository read authority governs, as it does for every other team-scoped read. The whole signed payload travels in a read, because a relay-direct client needs the AST rather than a rendering of it.

**`view run` — the Nostr-first proof point.** `internal/viewquery/runner.go` executes one authorized revision against one active generation, through either of two paths:

- **indexed**: the compiled query narrows the candidates, and the reference evaluator decides membership over them. Skipping the rest is sound exactly because item 2's compiler guarantees its candidate set is a superset of the matches — a task it excludes is a *proven* non-match rather than an unexamined one.
- **reference** (`manifest view run --reference`): every materialized task is evaluated with no index assistance at all. This is the path a browser has.

A graph question always takes the reference path: an edge from a task the filter excludes is still the edge that decides a match, so narrowing first would answer it from a partial graph. Every task whose own projection is unsettled stays in the evaluated set on both paths, so the two agree about what is *not* known as well as about what is. `TestIndexedAndReferencePathsProduceTheSameAnswer` holds both paths to the same matches and the same evidence result digest; `TestIncompleteTasksAreUnknownOnBothPaths` does the same over a corpus with an unsettled task the prefilter would otherwise have dropped.

The facts a run evaluates are all materialized state — the task's own canonical checkpoint, the lexical document the index already derived from it, the edges the task itself records, and the entity catalogs — which is what lets a client holding the same checkpoints reproduce the snapshot without the index. A run refuses rather than truncating past `MaxRunCandidates`, and refuses outright when the view's own revision is unsettled unless the caller passed `--allow-incomplete`.

**CLI.** `manifest view validate|create|update|delete|get|list|run`, signing natively or through NIP-46 exactly as the cycle and workflow commands do, with the stable `manifest.view-command-result.v1` and `manifest.view-validation.v1` envelopes. One `create` opens all three scopes and chooses the method from the scope the document signs — `view/create` for a personal view, `view/share` for a shared one — so the two grant scopes stay distinct while an author types one command. `delete` builds the tombstone from the coordinate, which already carries the scope, the owner, and the id; it needs only the policy pin and the compare-and-swap token, because the wire form is complete state rather than a delta.

**Not in this item, by design.** `view/favorite|subscribe` have registry methods, authorization, and publication, but no CLI surface: they land with the membership-delta work that gives a subscription something to consume. Notification delivery, inbox state, and Slack delivery remain out of this bead entirely.

## Item 4 — subscription intent and membership deltas (landed)

**Intent CLI.** `manifest view favorite|subscribe <view-coordinate>`, both with `--disable` to withdraw, signing the owner's own `manifest.view-user-intent.v1` entity natively or through NIP-46 and publishing it through the registry methods item 3 landed. A subscription requires `--view-event-id`: it pins the exact revision it subscribed to, because a membership delta is only meaningful against one question. A withdrawal requires `--expected-event-id`, because turning off something that was never on is not a statement anybody made. A Slack target takes only `--slack-channel`, an opaque reference — there is no flag on either command that could carry a webhook or a token.

Because the entity carries complete state, each command has flags to restate the other half (`--favorite` on subscribe, `--keep-subscription-*` on favorite), and the service **refuses** a successor that would change the half its action is not about (`view_intent_favorite_changed`, `view_intent_subscription_changed`). Preserving it silently would mean the service authoring bytes nobody signed; refusing tells the caller to say what they meant.

**Membership deltas.** `savedview.EvaluateMembershipDelta` is pure: two `EvaluationInput`s in, one `manifest.view-membership-delta.v1` artifact out, no index and no clock. `viewquery.Runner.MembershipDelta` supplies the two sides from two explicitly named index generations, read inside one transaction so a generation cannot be activated or reset between the halves of one comparison. A generation the workspace does not hold is a refusal rather than a fallback to the active one — silently comparing two states that were never adjacent is how a delta comes to name tasks that never moved.

The artifact and its rules are frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §5.4. In short: sorted `entered`/`left` task IDs, an `unchanged` count, both sides' generation/instant/input/result digests, and a digest of the whole thing; both sides must answer the same revision with byte-identical payloads; both must be exhaustive, with no `allow_incomplete` escape; neither may be paged; time may stand still but not run backwards. Recomputation is byte-identical, which is what lets a consumer verify a delta rather than trust it.

**The `nostrig-8pq` boundary, stated plainly.** This workstream produces evidence and delivers nothing. There is no recipient, channel, schedule, delivery status, or cursor in the delta artifact; `view/membership-delta` accepts no delivery parameter and has no CLI command; and nothing in `internal/savedview` or `internal/viewquery` can send anything — the reference package's import graph is held to protocol and the tokenizer by a rule test. Deciding *whether* a task entering a view should notify somebody, *who* to tell, *when*, and *what happens if it fails* is entirely the notification workstream's, and it consumes this artifact to do it. `TestMembershipDeltaNamesEnteringAndLeavingTasks` asserts the artifact's field set so the boundary cannot erode by accident, and `TestMembershipDeltaMethodProducesEvidenceAndNothingElse` asserts the method's parameter set for the same reason.

**End-to-end acceptance.** `TestSavedViewEndToEndAcceptance` runs the whole bead: a signed view is prepared by the service and projected by the indexer; the projected revision is run through both the compiled path and the pure reference path and the two agree down to the result digest; one principal publishes a subscription intent pinned to that exact revision and it projects; a task changes so the membership changes in a second generation; and the delta names `entered=[t-2]`, `left=[t-1]`, `unchanged=1`, reproducibly, against the same revision the subscription pinned.

## Rollback

Migration 14 (item 2) is additive and stores only disposable projections; there is no down migration. Rolling back means stopping writers, restoring a schema-13 backup or deleting the index, running the older binary, and rebuilding. A schema-13 binary refuses a schema-14 index rather than ignoring unknown tables. Items 1, 3, and 4 add no storage: reverting them leaves existing signed events of the two families as unknown typed entities to an older binary, exactly as they were before the freeze.

## Status

`nostrig-r2y` is complete. Deferred to separate beads, unchanged from the plan: notification delivery, worker cursors, and inbox/read/snooze state (`nostrig-8pq`); Slack API delivery and credentials; the web UI and its TypeScript port (this bead supplies its golden vectors and its reference path); private-entity encryption beyond the existing client-side decrypted-search rules; any bd command or vocabulary; AI/natural-language filter generation; and any second search engine or backend.
