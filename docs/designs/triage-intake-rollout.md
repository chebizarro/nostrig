# Triage and intake rollout (`nostrig-n75`)

Phase 2 workstream for §10 "Triage and intake" of the Linear/Beads replacement plan: accept, decline, merge, snooze, route, forms, and basic SLA, entirely in signed Nostr state.

Item 1 of four landed the contract and the submission surface. Items 2–4 land projections/discovery/authorization with migration 0017, the triage decision commands and conversion, and the end-to-end acceptance suite plus contract freeze.

## What item 1 landed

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

## Corrections applied after the implementation review

Beyond the two above, the review found and this item fixed: `IntakeSLABreached` reporting a breach before the deadline had passed; `ValidateIntakeNonceTags` skipping a malformed one-element `["nonce"]` tag instead of refusing it; the `supersedes_intake` self-reference check comparing `d` values, which would have refused one submitter the right to supersede another's request that derived the same digest (moved to event validation, where full coordinates are comparable); `EvaluateIntakeAdmission` accepting a policy struct with no way to check it belonged to the repository (now `AppliedRepositoryPolicyV1`, which states and checks that claim and records the revision in the decision); `BuildIntakeDecisionOperation` silently overwriting a caller-stated frontier digest rather than verifying it; and, in the CLI, a total relay refusal printing a success row before exiting non-zero, `--requester-ref` being silently ignored when it disagreed with the document, and the policy preview accepting trailing JSON.

## Deferred, with reasons

- **Requester withdrawal.** A requester withdrawing their own request is a real lifecycle event, and `declined` is not the same statement. It is not landed because expressing it would need either a requester-authored kind-1900 operation — which breaks the stated boundary that submission is the *one* family a non-writer may author — or a new triager operation that misattributes the act. Adding an operation later is forward-incompatible for deployed readers, so this needs a decision rather than a default. **Filed for the orchestrator to track.**
- **Template definition conformance.** Structural pin validation only. Validating form keys and values against a template's DEFINITIONS belongs to `nostrig-bhx`, is advisory here, and must be evaluated against the pinned revision or reported unresolved — never by falling back to the current template.
- **SLA breach as a notification source family.** Deliberately not added, respecting the `nostrig-c33` source-cut boundary. Breach is evaluator-computable from signed state today; making it a notification source is a separate decision about the notification rule vocabulary.
- **Merge-destination reverse discovery.** A decision tags the intake it decided, so forward lookup is cheap. Reverse lookup ("what merged into this?") is an item 2 projection concern.
- **Multiple selectable SLA policies.** The configuration can declare up to 16, but only the default is selectable until an owner-signed rule says which requester gets which window.

## Rolling-upgrade constraints

Both are fail-closed, and both mean readers upgrade before writers publish:

1. Policy decoding is strict, so a policy carrying the additive `intake` object is **refused** by binaries predating this revision. Upgrade readers before publishing the first policy that opens intake.
2. The operation vocabulary is closed, so `triage/*` operations are refused by binaries predating this revision. Upgrade readers before triage decisions enter a repository.

## Quality gates (item 1)

`go build ./...`, `go test ./...`, `go test -race -gcflags=all=-d=checkptr=0` on `internal/protocol`, `internal/nostr`, `cmd/manifest`, and `cmd/bd`, and `make compat` — all green. No migration and no schema-version change in this item; migration 0017 lands with the projections in item 2.
