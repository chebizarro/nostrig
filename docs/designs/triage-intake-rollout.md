# Triage and intake rollout (`nostrig-n75`)

Phase 2 workstream for §10 "Triage and intake" of the Linear/Beads replacement plan: accept, decline, merge, snooze, route, forms, and basic SLA, entirely in signed Nostr state.

**Complete.** Four items: the contract and submission surface; the projections, discovery, authorization, and migration 0017; the triage decision commands and intake→task conversion; and the end-to-end acceptance suite with the contract freeze.

`manifest.intake-request.v1`, `manifest.intake-configuration.v1`, and `manifest.intake-decision.v1` are frozen in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md) §4.9 and §5.6. The deliberate revision-2 addition `triage/withdraw` uses only `manifest.intake-decision.v2`; V1 remains closed.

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

Baseline admission is evaluated against the policy revision **in force when the request is projected**, not the revision the request pins. Otherwise an outsider could keep an obsolete permissive policy alive indefinitely by continuing to name it after the owner closed intake.

Disposition is therefore **recomputed rather than frozen at submission, and that cuts both ways on purpose**: closing intake re-quarantines requests already stored, and reopening it re-admits them. That is tested directly (`TestRefreshIntakeAdmissionRecomputesDisposition`). An earlier draft of this document claimed the opposite — that a later revision must not retroactively quarantine older requests — which contradicted the implementation; the implementation is right and the claim was wrong.

`triage/admission-set` is frozen now, not deferred, because the operation vocabulary is closed: a reader of this revision refuses names it does not know, so adding an operation later is a forward-incompatible change for every deployed reader. It exists because "accept implies admission" is not an adequate override — a triager needs to release a false-positive quarantine *without* creating a task, and to quarantine an allowlisted submission that turned out to be abuse. It establishes no triage state.

Quarantine's limits are stated in the contract rather than implied: it is not deletion and not confidentiality. A quarantined request is a public kind-30910 event with public tags, no protocol can promise a relay retained it, and "invisible to others" can only mean omitted from ordinary queries.

## Settled: no in-place correction, enforced by a content-bound identity

`previous_event_id` was dropped. Nostr replacement is selected by `created_at`, not by a named predecessor, so an in-place correction would make the exact revision a triager decided unavailable from the relays that dropped it — destroying the audit property this family exists to have.

Dropping it was not sufficient, and the implementation review caught why: with a *chosen* `intake_id`, "a correction is a new identity" was only a convention, and nothing stopped a submitter from publishing different words at the same coordinate. So `intake_id` became **the SHA-256 of the canonical request with the field empty**. Different words are now a different coordinate, which makes displacing a decided request impossible rather than discouraged, and makes republishing byte-identical content idempotent. The earlier objection to a derived ID — "it would change identity every time a requester fixed a typo" — was made under the assumption that corrections happen in place; once they do not, that behaviour is exactly what is wanted.

Every decision additionally pins `intake_event_id`, and `ValidateIntakeDecisionPins` is the chokepoint item 2 must call to bind those pins to resolved revisions. Structural validation can only prove a pin is well-formed hex; proving it belongs to the coordinate beside it needs an index, and a decision applied to one request while audited against another fails silently.

**Residual limitation, stated rather than hidden:** a decided revision can still become unfetchable. A relay may prune it, and — the case an earlier draft of this document wrongly denied — an author may re-*sign* the same payload, producing the same coordinate with a new event ID and a later `created_at` that wins replaceable resolution and can push the pinned revision out. What the content-bound identity guarantees is narrower and still worth having: different *words* cannot displace a decided revision, because different words are a different coordinate. Replaying the same signed event is idempotent; re-signing identical words is a new revision. In every unresolvable case a projection reports the pin unresolved rather than applying the decision to different content.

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

- Repository owners and holders of the signed **triager** role see everything; everyone else sees admitted only. The triager role inherits from nothing — being an admin, an operator, or a maintainer makes somebody none of the things a triager is — and the repository owner is the one exception, because an owner is an implicit writer everywhere else in this protocol.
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

## Item 3 — triage decisions, conversion, read commands

| Artifact | Where |
|---|---|
| Decision preparer, frontier CAS, method/operation pairing | `internal/taskfabric/triage_mutation.go` |
| Accept conversion (two-child group) | `internal/taskfabric/triage_accept.go` |
| `intake/list`, `intake/show`, visibility | `internal/taskfabric/intake_query.go` |
| Registry, dispatch, repository resolution | `internal/taskfabric/{methods,dualwrite,serve,authz,relay}.go` |
| `intake_request_refs` mutation surface | `internal/protocol/task_fields.go`, `internal/taskfabric/rich_handlers.go` |
| `manifest triage accept\|decline\|merge\|snooze\|route` | `cmd/manifest/triage_cli.go` |
| `manifest intake list\|show` | `cmd/manifest/intake_cli.go` |

### Settled: the transactional shape of a conversion

Accepting is **two signed statements, and only one of them is the service's to make.** The task is created through the ordinary signed task-creation path — the same operations, the same checkpoint, the same compatibility event any other task gets — because a task that came from an intake is not a different kind of task, and giving it a private creation path is how a second, unreduced meaning for "created" gets in. The acceptance is the triager's own signed decision, republished byte for byte.

They travel as one durable mutation group, **task first and acceptance last**, following both landed precedents: `cycle/rollover` publishes the closing revision last because seeing it implies everything it names was durably planned ahead of it, and `task/supersede` publishes the replacement before the close for the same reason. Like supersede, the intent carries `Bundles` without a `Group`, so `SaveBundleGroup` persists both children whole before either publishes.

**The ordering is the whole argument.** If the acceptance published first and the creation failed, the intake would read `accepted` with a `linked_task` naming a task that does not exist — a dangling reference burned into an audit trail whose entire purpose is to be trustworthy. Task-first leaves the opposite failure: a created task whose back-link names a request still `new`. That is visible, repairable, and a retry republishes the byte-identical acceptance. One is an inconsistency; the other is a lie.

Relay publication is not atomic and this does not pretend otherwise. What the journal guarantees is that both children are persisted before either is published, and that a retry resumes byte-identical children rather than deciding again.

The client mints the canonical task ID, exactly as `bd create` already does — so the decision can name the task it creates before either exists, and the two children can be prepared together. The command refuses when the decision's `linked_task` and the command's `task_id` disagree.

### Settled: how the task links back

`intake_request_refs` was already a materialized OR-set field with **no command surface at all** — no create parameter, no update parameter, no compiler path. Item 3 added `TaskFieldIntakeRequestRefs` to the protocol vocabulary, `set_intake_refs`/`add_intake_refs`/`remove_intake_refs` to the rich set-delta handler, and the parameters to `task/create` and `task/update`.

The back-link is filled **by the service from the decision itself**, not accepted from the caller: the task and the decision must name each other, and a caller-supplied link is one more thing that can disagree.

### Settled: what "route may enqueue" means

A queue holds task IDs and a routed request has no task yet, so routing cannot enqueue anything at the moment it happens. Routing records the destination in signed state; the acceptance that finally produces a task places it there through **`task/create`'s own `queue` parameter** — the same machinery every other creation uses, with `manifest triage accept` defaulting to the intake's routed queue. Queues stay ordered containers of work and never become the triage lifecycle, which is the standing rule.

### Settled: decisions extend the OBSERVED frontier

`PrepareTriageDecision` is optimistic concurrency over the decision stream, and the CAS is against the **observed** frontier rather than the applied one. Parenting onto the applied head alone would fork past a branch this workspace has merely failed to resolve, and the next reader would see two concurrent heads where the author believed there was one. A stream still holding pending decisions is refused outright (`unsettled_triage_frontier`): its evidence may change what the stream says, so deciding now would be deciding against a state nobody can read.

The preparer additionally refuses a decision whose pinned revision it cannot resolve. Admitting one would report success for a decision that then sits pending in the projection forever.

### Registry discipline (nostrig-xuf)

Five methods are registered because five handlers exist. **`triage/admission-set` is deliberately absent**: the operation is frozen in the protocol vocabulary from item 1, but nothing on this surface builds one, and a registered name with no command behind it is the exact defect that rule exists to prevent. Two tests hold the line from both ends — the registry's own reachability rule, and a CLI test asserting no method exists for a verb with no command.

Each method's descriptor pins its operation, and both `resolveAuthorizationRepo` and the dispatch check that the signed decision matches. Without that the five method scopes would be interchangeable at the wire, and a grant naming only `triage/snooze` would authorize a decline.

### Read commands

`intake/list` and `intake/show` are **service reads, not local index reads**. What a caller may see of a repository's quarantine is decided against their authenticated key, and only the service has one; a local read would return whatever the machine happens to hold under a name that promises otherwise. The rule is item 2's, applied here: triagers and repository owners see everything, everyone else sees admitted plus their own, widening the disposition requires triager authority while narrowing never does, and an invisible intake has the same shape as a nonexistent one.

Evidence travels on every row and reads fail closed without `--allow-incomplete`. SLA **breach is computed at the instant of the read** and never returned from storage, for the reason item 2 gives.

### Corrections applied after the item-3 implementation review

- `checkIntakeState` validated only the subject pin. A merge naming a survivor revision that does not exist, or exists at another coordinate, was published and then sat pending in the fold forever — worse than a refusal, because it becomes a head every later decision has to descend from. The preparer now resolves the survivor and runs the same `ValidateIntakeDecisionPins` the fold runs, which also catches a decision signed before the revision it claims to have decided.
- The unsettled-frontier check tested the whole pending set rather than the heads being extended. It now requires every observed head to have applied — refusing less over irrelevant history, and refusing correctly when a head is unapplied for some other reason.
- A decision pinning a policy revision other than the one admission was derived against is now refused (`stale_policy_revision`). Publishing it would be judged by the indexer under a different policy, and the signature is over the stale pin, so no retry repairs it.
- An explicit `disposition` filter now means what it says: `admitted` clears the own-submission widening (which was silently returning the caller's own quarantined rows), and `quarantined` is narrowed to the caller rather than refused — a caller may always ask what became of what they submitted, and never what became of anybody else's.
- `intakeReadRule` passed `intake/list` to the permission resolver while serving `intake/show`; it now passes the method actually being served.
- **Not a defect, checked:** the review flagged the CLI never embedding a grant in the signed operation. Triager authority resolves by *signer* at the indexer (`DecideTriageDecision` passes `Signer: event.PubKey`), exactly as project health does, so a grant-less decision from a granted triager projects normally. No `--grant` flag was added; unused surface is the defect the registry discipline exists to prevent.

### Landed follow-up: concurrent conversion frontier CAS

`nostrig-pxu` closes the conversion race at the executor boundary. The projection check remains a freshness preflight, but `triage/accept` now carries an executor-only reservation over `(repository, intake coordinate, previous frontier digest)`. Command-journal V6 acquires that reservation under the journal's inter-process file lock in the same durable write that records both immutable children. The winner's task-first group becomes publishable; every other command against that frontier receives `triage_frontier_reserved` while its proposed task remains only a dry-run plan.

Reservations are permanent and survive command-retention pruning: after any task-first child may have reached a relay, releasing the frontier would make duplication possible again. Exact replay by the winning command remains idempotent. V5 completed acceptances seed reservations from their persisted signed decision and task-first group during upgrade; V5 in-flight journals fail closed rather than resume work planned outside the CAS boundary.

The single coordination epoch remains the deployment boundary. Replicated processes acting as that one coordinator MUST share the same durable command-journal path/filesystem; independently stored coordinators are not one serialized epoch and remain unsupported by the coordination contract.

### Landed follow-up: SLA breach as a notification timer source

`nostrig-2ms` adds the deliberate evaluator-V2 vocabulary and `manifest.notification-timer-source.v1`. The timer source is derived from this workstream's current admitted projection and pins the policy, configuration, request event, and response or resolution deadline. At evaluation time the worker carries the projection's complete `SLAStatus`, including settlement and satisfaction facts, into the pure evaluator; it does not recompute SLA semantics. The durable `timer_id` is scheduler identity only. The unchanged notification `source_event_id` is always the real retained intake request event, so the four-field idempotency contract keeps honest provenance. A worker-owned SQLite sidecar schedules the first second strictly after each deadline and retries unsettled evidence rather than notifying from a guess.

## Item 4 — end-to-end acceptance and freeze

The workstream's acceptance criterion is one narrative, in `internal/taskfabric/intake_acceptance_test.go`, rather than a suite of unit tests: every piece already passed on its own, and what was worth proving is that they compose.

`TestIntakeStoryEndToEnd` walks the whole story:

1. **An outsider submits.** Two keys with no grant and no writer entry build and sign genuine kind-30910 requests, exactly as the CLI builds and signs them. Under `allowlist` mode one is admitted and one is quarantined — and the quarantined one keeps its request, its author, and its reason code, because quarantine is not deletion.
2. **Visibility holds in every direction.** A principal holding the **signed triager grant** sees both — through the grant path, not the repository owner's implicit authority, so an implementation that had lost grant resolution would not pass. The owner also sees both. An uninvolved caller and an ordinary submitter each see only the admitted one, because the triager role inherits from nothing. The submitter of the quarantined request sees their own; otherwise a quarantine is a black hole nobody can ask about.
3. **Route then accept.** Routing records a destination; accepting supersedes it and leaves no stale wake-up or queue behind, because state-specific fields come from the state winner and nowhere else.
4. **Decline, snooze, and merge each land**, and merging leaves the *survivor* untouched: a merge says where the work went, not that the destination changed.
5. **The frozen moderation override is exercised.** `triage/admission-set` ships no CLI command by design, but freezing an operation has to mean something: a signed one is authorized, ingested, and folded. It releases the quarantined request to ordinary readers, leaves the triage state alone, and keeps the baseline visible beside the override — so the override reads as an override rather than as a rewrite of the rule.
6. **The whole story rebuilds** to identical projections, with the activation-blocking intake comparison non-empty and equivalent. The fingerprint covers the retained request and configuration revisions and the policy snapshot, not only the folded rows: a rebuild that kept just the current winners would leave every projection identical and then fail the next decision pinning a revision it had quietly dropped.

`TestIntakeStoryAcceptanceCreatesALinkedTask` proves the conversion is **prepared** correctly through the real dual-write handler: two children in order, the first carrying a checkpoint, a compatibility event, and operations like any other task, the second being byte-for-byte the triager's own acceptance. The task names the request in `intake_request_refs`; once the acceptance is folded the request names the task in `linked_task`; and `intake/list --linked-task` finds the request from the task, which is the question a triage view actually asks. Executing the durable group and reading the materialised task back is the executor's own tested path — what is specific to this workstream is that the two children are the right two, in the right order.

`TestIntakeStorySLADeadlinesAreDerivedFromSignedConfiguration` publishes an owner-signed configuration, pins it from a request, and checks the deadlines are exactly the signed instant plus the signed windows. It then publishes a **second** configuration revision with shorter windows — without which resolving the pin and resolving the current winner would be indistinguishable — and proves the existing request keeps the deadlines it pinned while a later request pinning the new revision gets the new ones. Breach is asserted through the read command at two different instants, an in-window answer clears it and names the decision that did, and a request naming no policy acquires no deadline.

**What the suite deliberately stubs**, said plainly rather than left to be inferred: a submission is handed to the indexer directly rather than travelling a relay, because publication is `PublishSigned`'s business and is tested there; and the authorizer admits every event, because whether a given key may submit or decide is settled in `internal/coordination`. What this suite is about is the path a request takes from an outsider's key to a task, and the owner-signed policy that decides its disposition along the way.

## Deferred, with reasons

- **Requester withdrawal.** Landed by `nostrig-wjd` as the deliberate revision-2 `triage/withdraw` operation carrying only `manifest.intake-decision.v2`. It is the narrow second non-writer act: exact request authorship substitutes for no other authority, the payload carries a fixed reason and no narrative or grant, and `manifest intake withdraw` publishes it directly only after reading complete indexed evidence and extending the observed frontier. The fold establishes terminal `withdrawn` state without changing admission disposition or undoing an already-created task.
- **Template definition conformance.** Structural pin validation only. Validating form keys and values against a template's DEFINITIONS belongs to `nostrig-bhx`, is advisory here, and must be evaluated against the pinned revision or reported unresolved — never by falling back to the current template.
- **SLA breach as a notification source family.** Landed by `nostrig-2ms` as a versioned timer source under evaluator V2. The timer has its own durable identity while the delivery continues to pin the real intake request event.
- **Concurrent conversions.** Landed by `nostrig-pxu` as the executor-owned, command-journal V6 frontier reservation described above.
- **Epoch and crash edges** in the admission refresh and the persist/refold window. **Filed as `nostrig-re1`.**
- **Merge-destination reverse discovery.** A decision tags the intake it decided, so forward lookup is cheap. Reverse lookup ("what merged into this?") is an item 2 projection concern.
- **Multiple selectable SLA policies.** The configuration can declare up to 16, but only the default is selectable until an owner-signed rule says which requester gets which window.

## Rolling-upgrade constraints

All are fail-closed, and all mean readers upgrade before writers publish:

1. Policy decoding is strict, so a policy carrying the additive `intake` object is **refused** by binaries predating this revision. Upgrade readers before publishing the first policy that opens intake.
2. The operation vocabulary is closed by revision. Binaries predating intake refuse the original `triage/*` operations; revision-1 readers refuse the revision-2 `triage/withdraw` name and `manifest.intake-decision.v2` payload. Upgrade every reader/indexer before enabling withdrawal writers. Rolling back across that boundary requires disabling withdrawal publication and rebuilding after returning to a V2-capable binary; an old reader cannot safely reinterpret retained withdrawal events.
3. Migration 0017 takes the index to schema version 17. It is additive and disposable — six generation-scoped tables, no backfill, no existing table touched — but an older binary will not maintain the new projections, so a rollback means ignoring the intake state and rebuilding after returning to the newer binary.
4. Command-journal V6 adds permanent intake-conversion reservations. Drain or explicitly reconcile every V5 in-flight command before upgrading; completed V5 acceptances are migrated by reconstructing the reservation from their immutable signed groups. An older process cannot share a journal after V6 opens it, so replicated coordinator processes switch together and continue using one shared durable path.
5. The read-side plan gains one repository-anchored round, so a daemon holds one more subscription and a sync performs one more scan per relay. Existing rounds' filter digests are unchanged, which is what preserves every landed cursor and coverage row.

## Quality gates (all four items)

`go build ./...`, `go test ./...`, `go test -race -gcflags=all=-d=checkptr=0` on the touched packages, and `make compat` — all green for every item. Item 2 landed migration 0017 and moved the index schema version to 17, with the compatibility goldens updated to match; items 1, 3, and 4 carry no migration.

## What this workstream deliberately does not do

Stated here so nobody has to infer it from an absence:

- **Intake content is public.** A request's title and form values are on every relay that stored them. Quarantine visibility is a read rule over ordinary queries, not confidentiality, and the code says so in as many words.
- **Template definitions are not validated.** A form pins an exact template revision and an unpinned reference is refused, but conformance to that template's definitions belongs to `nostrig-bhx` and is advisory here.
- **Nothing notifies anybody.** Neither a triager on arrival nor anyone on an SLA breach; that is `nostrig-c33`'s source-cut question.
- **Queues do not carry the lifecycle.** They stay ordered containers of tasks.
- **Requester withdrawal is a versioned native-only surface.** It is intentionally absent from the bd shim and the role-gated taskfabric method registry.
- **Conversions are not atomic across coordinators.** Filed as `nostrig-pxu`; the refresh and crash edges are `nostrig-re1`.
