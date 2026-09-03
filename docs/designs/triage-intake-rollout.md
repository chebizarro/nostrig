# Triage and intake rollout (`nostrig-n75`)

Phase 2 workstream for §10 "Triage and intake" of the Linear/Beads replacement plan: accept, decline, merge, snooze, route, forms, and basic SLA, entirely in signed Nostr state.

Items 1 and 2 of four are landed: the contract and submission surface, then the projections, discovery, authorization, and migration 0017. Items 3–4 land the triage decision commands and conversion, then the end-to-end acceptance suite and contract freeze.

## Item 1 — contract and submission surface

| Artifact | Where |
|---|---|
| `manifest.intake-request.v1` | `internal/protocol/intake_request.go` |
| `manifest.intake-configuration.v1` | `internal/protocol/intake_configuration.go` |
| Derived admission and NIP-13 evidence | `internal/protocol/intake_admission.go` |
| `manifest.intake-decision.v1` and the `triage` domain | `internal/protocol/intake_decision.go`, `internal/protocol/kinds.go` |
| Additive `intake` settings on `manifest.repository-policy.v1` | `internal/protocol/repository_policy.go` |
| Entity and operation validation dispatch | `internal/protocol/validate.go` |
| Event builders and cancellable proof-of-work grinding | `internal/nostr/intake.go` |
| Per-relay publication of an already-signed event | `internal/nostr/publisher.go` |
| `manifest intake submit|validate` | `cmd/manifest/intake_cli.go` |
| bd non-exposure rule | `cmd/bd/intake_exposure_test.go` |
| Protocol contract §4.9 and §5.6 | `docs/protocol/manifest-task-collaboration-protocol.md` |

## Settled: triage transitions are kind-1900 operations, not entity successor revisions

This was the load-bearing decision, and two arguments settle it. The first is structural rather than a preference.

**A triager cannot publish a successor revision of the request at all.** An intake request is authored by its requester, who may be an outside non-writer, so its coordinate is `30910:<requester>:intake:<repository>:<intake-id>` and kind-30910 replaceability is keyed on `(kind, author, d)`. There is no revision at that address a triager could write. This is the same shape as the argument that made `view-user-intent` a separate entity rather than a field of `saved-view`: a shared artifact has one signed revision and many readers, and one reader's state must never be a rewrite of everybody else's.

**A decision is an audit fact, and a replaceable entity keeps only the latest one.** Who decided, when, against which revision, and why is the evidence triage exists to produce. Relays drop predecessors of a replaceable event, so `new → snoozed → declined → accepted` would reduce to `accepted` with the rest unrecoverable. This is exactly why project health became an append-only `project-health/append` stream rather than a field on the project.

Alternatives weighed and rejected:

- **A triager-authored replaceable record keyed on the triager.** Two triagers deciding concurrently would each hold their own coordinate with no total order between them, and the audit sequence still vanishes.
- **A repository-owner-authored replaceable "canonical triage record"**, by analogy with role-grant snapshots. Snapshots work for *current authorization state*, where only the latest answer matters. Intake's stated requirement includes decision history, so this cannot be the authority. It remains available later as a **rebuildable checkpoint** over the operation stream, with an explicit source frontier — a cache, never a source.

Consequently: operation domain `triage`, with `triage/accept`, `triage/decline`, `triage/merge`, `triage/snooze`, `triage/route`, and `triage/admission-set`; typed value `manifest.intake-decision.v1`; exactly one intake-request target, following the `project-health/append` precedent. Projected triage state is the deterministic fold of that stream, and it lives only in the projection.

## Settled: the proposal/accepted distinction is structural, not enforced

The first draft put `triage_state`, `disposition`, `linked_task`, and `merged_into` in `manifest.intake-request.v1` as fields that a "proposal gate" refused. That was rejected in review, correctly: a document labelled `manifest.intake-request.v1` should always be a valid intake request, and producing read-side JSON under the same schema with fields the wire validator rejects gives one supposedly frozen schema two incompatible meanings.

The wire schema therefore **has no such fields at all**. There is no shape a requester can sign that asserts a triager accepted them. `internal/protocol/intake_test.go` proves this twice: once by tampering with entity data for each decided field, and once by reflecting over the struct so a future field addition has to face the test rather than slip past the JSON cases.

## Settled: admission is derived; spam is quarantined, never dropped

Nothing in the contract lets anybody *state* that a submission is spam. Disposition is the conclusion of an owner-signed rule applied to a signed event, so a relay-direct client and a server-side projector agree without trusting each other.

Three outcomes stay distinct, because collapsing them turns a temporary indexing gap into a permanent accusation: **invalid** (refused structurally), **unresolved** (an error — "I could not tell" and "this is spam" must not land in the same field), and **quarantined** (valid, evaluable, and failed the rule). `manifest intake validate` reports validity, evidence resolution, and admission as three separate answers, and never describes quarantine as invalidity.

Baseline admission is evaluated against the policy revision **in force when the request is projected**, not the revision the request pins. Otherwise an outsider could keep an obsolete permissive policy alive indefinitely by continuing to name it after the owner closed intake; and conversely, a later revision must not retroactively quarantine requests made under the old one.

`triage/admission-set` is frozen now, not deferred, because the operation vocabulary is closed: a reader of this revision refuses names it does not know, so adding an operation later is a forward-incompatible change for every deployed reader. It exists because "accept implies admission" is not an adequate override — a triager needs to release a false-positive quarantine *without* creating a task, and to quarantine an allowlisted submission that turned out to be abuse. It establishes no triage state.

Quarantine's limits are stated in the contract rather than implied: it is not deletion and not confidentiality. A quarantined request is a public kind-30910 event with public tags, no protocol can promise a relay retained it, and "invisible to others" can only mean omitted from ordinary queries.

## Settled: no in-place correction, enforced by a content-bound identity

`previous_event_id` was dropped. Nostr replacement is selected by `created_at`, not by a named predecessor, so an in-place correction would make the exact revision a triager decided unavailable from the relays that dropped it — destroying the audit property this family exists to have.

Dropping it was not sufficient, and the implementation review caught why: with a *chosen* `intake_id`, "a correction is a new identity" was only a convention, and nothing stopped a submitter from publishing different words at the same coordinate. So `intake_id` became **the SHA-256 of the canonical request with the field empty**. Different words are now a different coordinate, which makes displacing a decided request impossible rather than discouraged, and makes republishing byte-identical content idempotent. The earlier objection to a derived ID — "it would change identity every time a requester fixed a typo" — was made under the assumption that corrections happen in place; once they do not, that behaviour is exactly what is wanted.

Every decision additionally pins `intake_event_id`, and `ValidateIntakeDecisionPins` is the chokepoint item 2 must call to bind those pins to resolved revisions. Structural validation can only prove a pin is well-formed hex; proving it belongs to the coordinate beside it needs an index, and a decision applied to one request while audited against another fails silently.

**Residual limitation, stated rather than hidden:** a relay may still prune a decided revision. No protocol can prevent that; what the contract does guarantee is that no *author action* can, and that a projection reports an unresolvable pin as unresolved rather than applying the decision to different content.

## Settled: SLA configuration is its own entity

Service-level windows moved out of the repository policy into an owner-signed `intake-configuration` entity (`d=intake-config:<encoded-repository>:current`). Keeping them in the policy would have contradicted the precedent the workflow-configuration entity already set: routine operational configuration must not force a revision of the owner-signed authorization anchor that every authorization decision is then re-pinned against. What stays in the policy is the authorization half — who may submit at all.

Owner signature is a structural check, not a lookup: a kind-30617 coordinate names its owner, so a configuration signed by anybody else is refused without consulting an index, and a triager cannot set the windows they will be measured against. The coordinate is therefore fully determined by the repository, which is what lets a relay-direct client fetch it without first discovering who may write it.

**A requester does not choose their SLA.** A named `sla_policy` must be the configuration default and must pin the configuration revision it was read from.

**A request naming no SLA has no deadline**, deterministically — it does not inherit whichever default is current. The review caught this as a rebuild-determinism bug: falling back would make the derived deadline depend on which configuration revision an evaluator held, so two projectors would disagree about one signed request. Nothing is dodged by omitting it, because an SLA is the repository's commitment to the requester rather than an obligation on them.

Deadlines and breach are derived deterministically from the submission's signed instant and the pinned window, with checked addition. **They are protocol-time targets and claim nothing more:** the signed instant is chosen by an outsider, so it can be backdated or future-dated, and a derived deadline is not evidence that a repository received or answered anything within a real-world commitment. Contractual compliance would need a trusted receipt event, and the contract explicitly does not imply one.

## Settled: submission publishes directly to relays

`manifest intake submit` signs and publishes the kind-30910 event straight to relays rather than through the coordination service's signed-command registry. An outside contributor is exactly the caller with no grant, so routing submission through a registry that requires one would make `anyone` and `proof-of-work` modes unusable, and would leave the only path into a repository's queue running through somebody who already has write access. Triage *decisions* are authorized acts by triagers and arrive with the registry in item 3.

Two consequences the CLI handles explicitly:

- **Per-relay results.** `PublishSigned` reports each relay separately instead of stopping at the first refusal. Partial acceptance is success with warnings: republishing the same signed event is idempotent, while minting a second request would be a duplicate somebody has to triage. Total refusal is a failure.
- **Proof of work is ground before signing, against a declared author.** The event ID commits to the public key, so grinding against an unset one would destroy the work the moment the event was signed — which is why an authorless grind is refused rather than attempted. Grinding is cancellable and leaves no signed or published artifact behind. `BuildManifestCollaborationEntityEventAs` exists so the submitter is declared up front: a misattributed request is refused before it spends a signature, or before it spends the work.

## Corrections applied after the item-1 implementation review

Beyond the two above, the review found and this item fixed: `IntakeSLABreached` reporting a breach before the deadline had passed; `ValidateIntakeNonceTags` skipping a malformed one-element `["nonce"]` tag instead of refusing it; the `supersedes_intake` self-reference check comparing `d` values, which would have refused one submitter the right to supersede another's request that derived the same digest (moved to event validation, where full coordinates are comparable); `EvaluateIntakeAdmission` accepting a policy struct with no way to check it belonged to the repository (now `AppliedRepositoryPolicyV1`, which states and checks that claim and records the revision in the decision); `BuildIntakeDecisionOperation` silently overwriting a caller-stated frontier digest rather than verifying it; and, in the CLI, a total relay refusal printing a success row before exiting non-zero, `--requester-ref` being silently ignored when it disagreed with the document, and the policy preview accepting trailing JSON.

## Item 2 — projections, discovery, authorization, migration 0017

| Artifact | Where |
|---|---|
| Pure triage fold (relay-direct runnable) | `internal/intake/{types,fold}.go` + purity test |
| Records, queries, digests | `internal/indexstore/intake.go` |
| Schema | `internal/indexstore/sqlite/migrations/0017_intake.sql`, `internal/indexstore/sqlite/intake.go` |
| Ingest, refold, admission refresh | `internal/indexer/intake.go` |
| Seams, discovery round, dispatch, rebuild | `internal/indexer/{interfaces,authorization,filter,verify,rebuild,rebuild_compare}.go` |
| Submission + triager authorization | `internal/coordination/intake.go` |
| Quarantine visibility read rule | `internal/coordination/intake_visibility.go` |
| Resolver wiring | `internal/localindex/policy.go` |

### Settled: the admission-policy snapshot

Admission is derived from the policy revision in force. The first design consulted the cached policy resolver per row; review killed it. A TTL expiring halfway through a rebuild would judge some requests under the old policy and some under the new one, with **no corpus change for the rebuild comparison to notice** — one generation quietly holding two policy epochs.

So `intake_policy_snapshots` records the exact revision once per `(repository, generation)`, and every fold in the pass reads that immutable value. `RefreshIntakeAdmission` takes the repository gate exclusively, installs the new snapshot, and refolds; the first-use path uses insert-if-absent so two concurrent ingests cannot install different revisions. A resolver that cannot answer leaves the previous snapshot in place rather than erasing it — erasing it would turn a transient relay problem into a repository-wide "admission unresolved", which reads to a triager exactly like a repository that has closed intake.

The projection records `applied_policy_event_id`, and rebuild comparison includes it: two generations that disagreed because they used different policy revisions have shown a mixed epoch, not fold nondeterminism, and the difference must be attributable.

### Settled: breach is derived at read time, never stored

`SLAStatus` carries deadlines and the events that answered them. It does **not** carry `breached`. A generation folded at 09:59 would record "not breached" and a rebuild of the identical signed corpus at 10:01 would record "breached", so activation comparison would fail for no reason but the clock. `RespondBreachedAt(instant)` derives it, and returns false while the SLA is unsettled — a pending decision may be the very acceptance that answered in time. Settlement depends only on pending decisions that could *affect* an SLA dimension, so a pending moderation does not suppress a real breach.

### Settled: three outcomes, mapped onto the existing seam

- **invalid** → structural refusal (item 1).
- **unresolved** → `AuthorizationUnresolved` ⇒ `IngestQuarantined` + gap + retryable. No projected disposition at all.
- **quarantined** → `AuthorizationAllowed` ⇒ `IngestApplied`, projected `disposition='quarantined'`.

`DecideIntakeRequest` therefore never *denies* a failed admission: denial would drop the submission from projection, which is dropping it under a politer name. Triage decisions are the opposite — an authorized act, so a signer without triager authority is denied outright.

Note the naming hazard, since the index already had one: the indexer's **ingest quarantine** means "verified, retained, unresolved authorization, retryable". Intake's **disposition quarantine** means "valid, authorized to store, failed the owner's admission rule". They are different layers and the code keeps them apart.

### Settled: discovery names no authors

`IntakeRepositoryAnchoredEntities` is its own `FilterSet`, so the landed repository round's digest — and therefore its cursor and coverage row — does not move. The filter constrains kind and `t` topics and **nothing else**: every other kind-30910 family is written by somebody the repository already knows, and an intake request is written by whoever is asking. A round that constrained authors would make the one family that exists for outsiders discoverable only for insiders. Asserted directly in `TestIntakeDiscoveryNamesNoAuthors`.

### Settled: quarantine visibility is a service read rule

The index **stores everything**, admitted and quarantined alike. Filtering at write time would make a quarantine unrecoverable and destroy the one thing it is for — being listable by a triager who wants to release a false positive. The rule lives in `internal/coordination`, where a caller identity exists.

- Triagers and repository owners see everything; everyone else sees admitted only.
- **A submitter always sees their own**, whatever the disposition. Without it a quarantine is a black hole and an outside contributor can never learn why their request went nowhere. The objection — that it tells a spammer they were caught — does not survive contact with reality: they already learn that from nothing happening, and can read the relay directly.
- The carve-out is **one store predicate** (`disposition = admitted OR submitter = caller`), applied before ordering and limiting. Two queries would each apply their own limit, return overlapping rows in incompatible orders, and leak the withheld population through their own totals.
- "Admitted" is only trusted when a triager decided it or the baseline actually resolved; an admitted-on-unresolved-evidence row is the index not knowing either way.
- The store's disposition filter has an **invalid zero value**. A default would look like safety while silently omitting quarantined rows from a rebuild, an audit, or a triager's queue.

**This is not confidentiality, and the code says so.** The events are public on every relay that stored them, and a local index is readable by whoever owns the machine. What the rule buys is that ordinary queries do not surface unmoderated submissions to people who did not ask to moderate anything.

### Corrections applied after the item-2 implementation review

- `writeIntakeDecisionDispositions` rebuilt each decision row from the fold's reduced view, erasing the policy, grant, and authorization evidence of a signed operation on **every** refold. It now updates the stored row's fold-owned fields only.
- Breach was in the projection digest and derived from a per-coordinate `now()` call — not rebuild-equivalent. Removed from the schema and the fold.
- Refolds loaded every request and decision in the repository per event, making an open submission surface quadratic in retained requests — a cost an outsider can inflict deliberately. Now: local rows by coordinate, then indexed lookups for only the pins and parents actually referenced.
- Evidence arriving at another coordinate did not release dependents. `refoldIntakeDependents` refolds by exact reference (subject pin, merge survivor), using the indexes rather than a sweep.
- First-use snapshot install raced under a read lock; now insert-if-absent.
- SLA satisfaction could predate the current revision, letting a request re-signed at 200 report itself answered at 150. Satisfaction is now measured against the selected revision.
- Proof-of-work extraction turned a missing source event into "no proof supplied", which would quarantine a submission that did the work. It is an integrity error now.
- Fixed en route: `localindex.NewIndexedPolicyAuthorizer` built the team-policy resolver but never attached it for notifications, leaving every non-owner notification delivery permanently unresolved.

### Known limitations, stated rather than hidden

- **Crash mid-refresh.** `RefreshIntakeAdmission` writes projections per coordinate. A crash partway leaves some rows folded under the new snapshot and some under the old. Every fold is idempotent and re-derivable, so the next refresh or rebuild repairs it, and `applied_policy_event_id` makes the mixed state visible rather than silent. Making the whole repository atomic needs a staged-generation write path; **filed as follow-up**.
- **Crash between revision persist and refold.** The revision is stored and the projection is not; the next related event or a rebuild repairs it. A materialization-pending marker would close it; **filed as follow-up**.
- **Denied or authorization-pending parents look missing.** `KnownDecisionIntake` is built from projected decisions, so a parent retained but never materialized is classified `missing_parent` (a wait) rather than invalid ancestry. Conservative, but permanently unsettled; **filed as follow-up**.
- **Upgrade recovery.** An index that ran an item-1 binary holds intake events retained as "unsupported typed entity". Ingest short-circuits on events it has already seen, so **rediscovery does not fix them** — a generation rebuild does, because it replays the retained corpus rather than re-fetching. Migration 0017 does no backfill by design; the recovery is `manifest sync`'s rebuild.

## Deferred, with reasons

- **Requester withdrawal.** A requester withdrawing their own request is a real lifecycle event, and `declined` is not the same statement. It is not landed because expressing it would need either a requester-authored kind-1900 operation — which breaks the stated boundary that submission is the *one* family a non-writer may author — or a new triager operation that misattributes the act. Adding an operation later is forward-incompatible for deployed readers, so this needs a decision rather than a default. **Filed for the orchestrator to track.**
- **Template definition conformance.** Structural pin validation only. Validating form keys and values against a template's DEFINITIONS belongs to `nostrig-bhx`, is advisory here, and must be evaluated against the pinned revision or reported unresolved — never by falling back to the current template.
- **SLA breach as a notification source family.** Deliberately not added, respecting the `nostrig-c33` source-cut boundary. Breach is evaluator-computable from signed state today; making it a notification source is a separate decision about the notification rule vocabulary.
- **Merge-destination reverse discovery.** A decision tags the intake it decided, so forward lookup is cheap. Reverse lookup ("what merged into this?") is an item 2 projection concern.
- **Multiple selectable SLA policies.** The configuration can declare up to 16, but only the default is selectable until an owner-signed rule says which requester gets which window.

## Rolling-upgrade constraints

All are fail-closed, and all mean readers upgrade before writers publish:

1. Policy decoding is strict, so a policy carrying the additive `intake` object is **refused** by binaries predating this revision. Upgrade readers before publishing the first policy that opens intake.
2. The operation vocabulary is closed, so `triage/*` operations are refused by binaries predating this revision. Upgrade readers before triage decisions enter a repository.
3. Migration 0017 takes the index to schema version 17. It is additive and disposable — six generation-scoped tables, no backfill, no existing table touched — but an older binary will not maintain the new projections, so a rollback means ignoring the intake state and rebuilding after returning to the newer binary.
4. The read-side plan gains one repository-anchored round, so a daemon holds one more subscription and a sync performs one more scan per relay. Existing rounds' filter digests are unchanged, which is what preserves every landed cursor and coverage row.

## Quality gates (items 1 and 2)

`go build ./...`, `go test ./...`, `go test -race -gcflags=all=-d=checkptr=0` on the touched packages, and `make compat` — all green for both items. Item 1 carried no migration; item 2 lands migration 0017 and moves the index schema version to 17, with the compatibility goldens updated to match.
