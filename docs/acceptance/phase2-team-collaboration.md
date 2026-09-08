# Phase 2 team collaboration — acceptance evidence

**Status: DECLARED — Phase 2 team collaboration is complete.**

Six of the nine Phase 2 acceptance criteria pass with cited executable evidence.
Three are **PARTIAL by design**, and this report is written so that those three
cannot be read as passes: each names the thing that is true, the thing that is
not, and the executable assertion that will fail on the day the situation
improves — so the ledger corrects itself rather than aging into a claim nobody
rechecks.

This report follows the standard set by
[`phase1-beads-parity.md`](phase1-beads-parity.md): a criterion either names the
test that proves it or names the boundary that limits it, and no criterion is
passed by design. The two defects the gate itself caught are in §3, because a
phase gate that found nothing would have been evidence about the gate rather
than about the phase.

| Field | Value |
|---|---|
| Certified on | 2026-09-03 |
| Workstream | `nostrig-jfn` (Team acceptance suite), Phase 2 epic `nostrig-gdt` |
| Evidence commits | `4a84100` (the acceptance walk, item 1), `6500926` (workspace-independent facts digest, item 2), working tree (this report, item 3) |
| Suite | `test/acceptance/team/` — 11 files, hermetic tier plus a tagged live tier |
| Toolchain | `GO_TOOLCHAIN=go1.25.12` (`Makefile`); local certification run on go1.26.2 darwin/arm64 |
| Reproduce | `make acceptance-team` (hermetic, inside `make check`), `make acceptance-team-live` (Docker relays), `make check`, `make compat`, `make web-test` |

---

## 1. Criterion ledger

Nine criteria, in the order the master plan states them
([`../designs/nostrig-linear-beads-replacement-plan.md`](../designs/nostrig-linear-beads-replacement-plan.md)
§ "Phase 2 acceptance criteria").

### 1.1 A team can configure workflows, roles, projects, cycles, label groups, templates, and saved views entirely through signed state — **PASS**

`TestTeamConfiguresItselfEntirelyThroughSignedState`
(`test/acceptance/team/configuration_test.go`).

Every artifact is built by the production builder, signed by a real key, and put
through the real indexer; every assertion reads back through that family's own
production resolver rather than the payload the test built.

| Family | Published as | Read back through |
|---|---|---|
| Roles | owner-signed organization and team entities plus kind-1900 `security/grant` operations | `teampolicy.NewEffectivePermissionResolver` — evidence status, an allowed member, and an explicit `grant_absent` denial for a stranger |
| Workflows, including label groups | `BuildWorkflowConfigurationEntityEvent` | `workflow.Resolver.ResolveCurrent` and `ResolveRevision` (exact revision still addressable) |
| Projects | `BuildProjectEntityEvent`, parent and subproject | `project.Resolver.ResolveCurrent` and `List` |
| Cycles | `BuildCycleEntityEvent` | `cycle.Resolver.ResolveCurrent` |
| Templates | `BuildTemplateEntityEvent` | `Indexer.Template` |
| Saved views | `BuildSavedViewEntityEvent` in all three scopes | `Indexer.SavedView` per scope coordinate |

Label groups have no family of their own — they ship inside workflow
configuration — so the walk proves them where they actually live rather than
asserting the arrangement.

The configuration is then re-derived twice: by rebuilding the repository from
its own retained events, and by a second independent reader that has seen
nothing but the signed events. Both reach the same answers.

> This closed a real coverage gap rather than restating existing tests. Before
> this suite, no test carried a workflow, project, or cycle from signed
> ingestion through to that family's dedicated resolver; the resolver tests
> seeded projection rows directly, and the ingest tests stopped at the
> projection.

Live evidence: the same configuration published to three disposable relays and
recovered into a fresh workspace — `TestLiveTeamConfigurationSurvivesRealRelays`
(`test/acceptance/team/live_test.go`), `make acceptance-team-live`.

### 1.2 Removed members cannot decrypt future private events — **PARTIAL by design**

**What is proved**, end to end through the production machinery —
`TestRemovedMemberIsExcludedFromTheNextEpoch`
(`test/acceptance/team/epoch_test.go`):

* The next epoch's recipient set is *derived from projected signed state*
  (`teampolicy.RecipientsFromSnapshot` over the indexed team-policy snapshot),
  not chosen by whoever runs the rotation.
* A member removed by a signed `security/revoke` is absent from it.
* The removed member's own signer **cannot open** the next epoch's envelope —
  the attempt is made and it fails.
* Replaying the envelope it legitimately held returns `Duplicate` and no key
  material, so a removed member gains nothing by re-presenting what it had.
* The member who stayed opens epoch 2 normally, so exclusion is a property of
  the removed member rather than a rotation that failed for everyone.
* The exclusion survives re-derivation: a rebuilt projection recomputes the same
  recipient set.

**What is not proved, because it is not yet true.** Task, memory, attachment,
notification, and search *content* is not encrypted under the epoch key. Today
"future private events" means the epoch key itself and the two families that are
actually sealed. Epoch-key distribution is plumbing; each consumer workstream
must adopt it before the sentence means more.

Revocation is forward-only by design: a removed member keeps whatever it already
decrypted. That is stated in the protocol, not a limitation this walk found.

Inherited by Phase 3 as the content-encryption consumers (§4).

### 1.3 A local deny policy cannot expand on-Nostr authorization — **PASS**

`TestLocalOverlayCannotExpandOnNostrAuthorization`
(`test/acceptance/team/authorization_test.go`), driven through the exported
`taskfabric.Handler.AuthorizeMethod` seam that ContextVM dispatch and the HTTP
facade both consume.

The acceptance tier differs from the unit proof
(`TestOverlayCanOnlyNarrow`, `internal/taskfabric/signed_authz_test.go`) in the
way that matters: there the signed decision is a Go literal, here it is derived
by the production resolver from grants that were actually signed and actually
indexed.

* **Baseline** — the signed grant is honoured with no overlay, resolving to the
  maintainer role `team-lead` maps to. Without this the file could pass by
  denying everything.
* **Every restriction bites** — deny-all, role, repository, method, and field
  ceilings each refuse a request the signed grant alone would allow.
* **Broadening is ineffective** — an overlay naming the admin role, an extra
  method, or a second repository changes nothing.
* **Default-deny reaches an unlisted principal**, and a **stranger cannot be
  admitted locally**: an overlay is a set of ceilings, and there is no floor to
  raise.
* **A local allow cannot outrun an on-Nostr revocation.** The overlay is left
  untouched while the signed state changes; the previously-authorized principal
  is then refused. This is the property the criterion exists for.

### 1.4 Board, list, cycle, and project clients recover subscription gaps before claiming freshness — **PASS**

`TestClientsRecoverSubscriptionGapsBeforeClaimingFreshness`
(`test/acceptance/team/freshness_test.go`), against a real in-process websocket
relay, because the difference between "answered and had nothing" and "never
answered" exists only in the connection lifecycle.

* With a subscription dropped before EOSE, `localindex.Refresh` **refuses by
  default** with `indexstore.ErrHistoryIncomplete` — the client does not have to
  remember to check.
* A caller that explicitly opts into a qualified answer gets one that says so in
  every field: `Incomplete`, `CompatibilityNotUpdatedIncomplete`, and coverage
  carrying open gaps.
* The reads a board is built from decline to answer: `cycle.Resolver` and
  `project.Resolver` with `RequireComplete` return unresolved rather than an
  answer that looks authoritative.
* The gap is then **recovered** against the same relay, and only then do the
  same reads qualify.

Two behaviours the walk pinned because they are easy to assume backwards:

* An incomplete refresh **does** activate a generation. A client with partial
  history is better off reading it than reading nothing — which is exactly why
  completeness has to travel with the read rather than with the existence of a
  generation.
* A gap is recorded **per relay**. Recovery must come from the relay that
  dropped you; satisfying the query from a different relay leaves the original
  gap open, and the client is right to keep refusing. `fakerelay.Recover`
  (`internal/testsupport/fakerelay/fakerelay.go`) exists to model exactly that.

### 1.5 Notification retries do not create duplicate inbox entries — **PASS**

`TestNotificationRetriesNeverDuplicateAnInboxEntry`
(`test/acceptance/team/notifications_test.go`).

`nostrig-8pq` proved coalescing for a repeated worker run and for constructed
deliveries from two named workers. The acceptance tier closes the one gap that
mattered: here there are genuinely **two independent workers**, separately keyed,
each with its own cursor, each of which really scans the feed and really
publishes. A shared cursor made the earlier "second worker" a no-op, which is
why that proof had to construct its deliveries by hand.

At-least-once taken seriously: two workers publish, all four wraps are delivered
in an unhelpful order, both workers run again, everything is re-delivered, and
the recipient independently derives the same notification with no worker
involved. The inbox holds **exactly one entry** throughout; it carries both
workers as provenance (`InnerEventIDs`), both `Received` and `LocallyDerived`,
and one unchanged idempotency key — before and after a full rebuild.

### 1.6 Triage can accept, decline, merge, snooze, route, and convert intake into a canonical task — **PASS**

The narrative proof is `TestIntakeStoryEndToEnd`
(`internal/taskfabric/intake_acceptance_test.go`, `nostrig-n75`): an outside
contributor's signed submission, owner-signed admission, quarantine visibility,
all five decisions, conversion through the ordinary signed creation path, and
rebuild equivalence over the whole story.

This suite deliberately does not restate it — restating a 600-line narrative
produces a second thing to keep true, not a second proof. It adds the
phase-gate check that story cannot make about itself:
`TestEveryTriageDecisionFoldsToItsOwnObservableOutcome`
(`test/acceptance/team/triage_test.go`) proves the five decisions remain five
**distinct, individually observable** outcomes when they arrive as ordinary
signed events at an ordinary indexer with no service in the loop — asserted as a
property, so a regression collapsing two decisions into one disposition fails
here. Accept carries its converted task; merge carries its target; snooze
carries its wake time; route carries its queue. Admission resolves against a
named policy revision, and the whole set re-derives identically after a rebuild.

### 1.7 Cycle rollover and project rollups are deterministic and reproducible from indexed state — **PASS**

`TestRolloverAndRollupsAreDeterministicAndReproducible` and
`TestACoordinatorAcceptsACloseDerivedInAnotherWorkspace`
(`test/acceptance/team/rollover_test.go`).

The criterion contains two claims that can fail apart, so they are proved apart:

* **Deterministic** — computing twice over the same indexed state gives the same
  answer, compared as a rendered whole (manifest digest, moved and skipped sets,
  the successor's entire canonical payload, the closing revision, and both
  rollups) rather than as a chosen field.
* **Reproducible from indexed state** — the same index after re-deriving its own
  history, and independent readers holding only the signed events in arrival
  orders no relay promised, all reach the same answer.

The scenario is deliberately not degenerate: two unfinished tasks move, one
finished task is skipped, and the parent project's recursive policy rolls its
subproject up to four tasks counted once each.

The cross-workspace proof is the production shape of this criterion and the one
the landed `nostrig-zx0` suite could not see: two separate SQLite indexes ingest
the same signed events and rebuild **independently**, and a close derived in one
is accepted by the other through the real `taskfabric.CycleClosePreparer` — which
still refuses inflated velocity figures, so acceptance is verification rather
than a check that stopped running. This criterion is the one that caught the
defect in §3.2.

Only the generation identifier is normalized out of the comparison, and it is
provenance by construction. The close snapshot's facts digest is **not**
normalized: since `6500926` a moving digest is a regression rather than a
documented boundary.

### 1.8 Private task titles and labels do not appear in public relay tags — **PARTIAL by design**

`TestPrivateTitlesAndLabelsAreAbsentFromPublicTagsButNotEncrypted`
(`test/acceptance/team/privacy_test.go`).

This is the criterion most easily reported dishonestly, because the sentence is
about *tags* while the thing anyone wants is confidentiality. The suite settles
both, separately:

* **The literal criterion HOLDS on the native V3 path.** A task's title enters
  no tag; neither does its label, nor its identifier. The tag set is structural
  only — schema, domain, operation, repository, policy — proved with a positive
  control so "no tag contains the title" cannot pass against an event with no
  tags.
* **The substance DOES NOT hold.** A task's title travels in **plaintext event
  content**; any relay that stores the event can read it. Asserted directly, so
  it is a fact rather than a caveat.
* **On the `bd` compatibility path, labels ARE public `t` tags**, by design,
  because that path exists to be readable by Beads-shaped tooling. Named here so
  nobody later discovers it and calls it a regression.
* **Two families really are sealed**, and the suite proves it rather than
  asserting it: notification delivery and team epoch-key distribution disclose
  nothing on the wire but the single recipient they are addressed to.

**The fail-if-improved assertion.** The plaintext-title check fails with the
message *"task content encryption may have landed, in which case the ledger entry
for criterion (h) must be upgraded from PARTIAL"*. The day content encryption
lands, this test fails and this section must be rewritten. That is the intended
failure.

### 1.9 A team can export its complete canonical and projected state without access to the hosted UI provider — **PARTIAL by design**

`TestTeamExportsItsStateWithNoHostedProvider`
(`test/acceptance/team/export_test.go`). The criterion contains two nouns with
different answers, and reporting one number for both would be the dishonest
move.

* **Canonical state — PASS, and strongly.** There is no provider to lose access
  to: the events are on relays. A brand-new workspace holding an empty index, a
  repository coordinate, and a relay address recovers the whole configured team,
  and its roles, workflow, projects, and cycles all resolve. Proved hermetically
  and again live against Docker relays.
* **Projected state — PARTIAL, with stronger declared coverage.** The legacy
  Beads JSONL export remains deterministic and fail-closed. The Phase 3
  `manifest export --format interchange|csv` path now carries tasks, projects,
  cycles, workflows, saved views, templates, customers, conversation links,
  SLA policies, routing rules, and dashboards from an explicit generation and
  evidence frontier. Its embedded export manifest reports `bounded_incomplete`
  and names the still-unrepresented team-policy, notification, intake,
  analytics-result, and project-health families; absence is never presented as
  an empty complete family.

**The former fail-if-improved assertion fired and was upgraded.** The acceptance
now requires the project, cycle, saved-view, and template coordinates to appear,
and separately requires every remaining omitted family to be named. Criterion
(i) stays PARTIAL because the declaration still contains real omissions, not
because the improvements are ignored.

Inherited by Phase 3 as projected-export completeness (§4).

---

## 2. Summary

| # | Criterion | Status | Boundary |
|---|---|---|---|
| 1 | Configure workflows/roles/projects/cycles/label groups/templates/saved views through signed state | **PASS** | — |
| 2 | Removed members cannot decrypt future private events | **PARTIAL by design** | Task/memory/attachment/notification/search content is not encrypted; the epoch key is |
| 3 | A local deny policy cannot expand on-Nostr authorization | **PASS** | — |
| 4 | Clients recover subscription gaps before claiming freshness | **PASS** | — |
| 5 | Notification retries do not duplicate inbox entries | **PASS** | — |
| 6 | Triage accept/decline/merge/snooze/route/convert | **PASS** | — |
| 7 | Cycle rollover and project rollups deterministic and reproducible | **PASS** | — |
| 8 | Private task titles and labels not in public relay tags | **PARTIAL by design** | Literally true on the native path; content is plaintext, so it is not confidentiality |
| 9 | Export complete canonical and projected state with no hosted provider | **PARTIAL by design** | Canonical: yes, relay-direct. Projected: expanded Phase 3 families with explicit `bounded_incomplete` omissions |

**Declaration: Phase 2 team collaboration is complete.** Six criteria pass with
cited executable evidence. The three partials are partial for one reason each,
every reason is a deliberate deferral recorded before this walk began rather
than a discovery made during it, and each is held by an assertion that fails
when the deferral is lifted.

The declaration rests on that distinction. A phase is not declared because every
sentence in it came true; it is declared because every sentence has a known
truth value and a named owner for the part that is still false.

No criterion in this table is passed by design, and no partial is presented as a
pass.

---

## 2.1 Phase close

**Phase 2 is complete.** Ten workstreams landed the phase, and this suite is the
eleventh that gates them:

| Workstream | Bead | Landed |
|---|---|---|
| Organization/team policy | `nostrig-2xg` | Team hierarchy, grants, delegated keys, bounded delegation, revocation, group-key epoch plumbing |
| Configurable workflows | `nostrig-a93` | Signed state/category/priority/label-group configuration with coordinator enforcement |
| Projects/initiatives/milestones | `nostrig-ecy` | Entities, append-only health stream, task-side membership, rollups, roadmap order |
| Cycles | `nostrig-zx0` | Timebox entities, sequence chain, scalar membership, signed velocity facts, resumable rollover |
| Saved views/search | `nostrig-r2y` | Filter AST with a reference evaluator, AST→SQL parity, sharing, subscriptions, membership deltas |
| Notification/inbox | `nostrig-8pq` | Derived inbox, idempotency keys, gift-wrapped delivery, preferences, worker |
| Triage and intake | `nostrig-n75` | Non-writer submission, admission and quarantine, five triage decisions, conversion |
| Templates/recurrence | `nostrig-bhx` | Issue/project/intake-form templates, revision-pinned provenance, deterministic recurrence |
| Collaboration API | `nostrig-4e9` | GraphQL facade, NIP-98, prepared and caller-signed mutations, SSE generation subscriptions |
| Local-first web foundation | `nostrig-820` | Relay-only TypeScript peer, certified semantic substrate, checkpoint-first reads, offline queue |
| **Team acceptance suite** | **`nostrig-jfn`** | **This gate: all nine criteria, hermetic and live** |

The gate earned its place: it found two defects on shipped paths that ten
workstreams of testing had not (§3), both from one blindness — a verifier and
the thing it verified sharing a workspace in the test and never in production.
Neither was found by adding a new kind of test; both were found by refusing to
let the caller and the verifier be the same process.

What Phase 3 inherits is in §4.

---

## 3. What the gate caught

A phase gate that found nothing would be evidence about the gate. This one found
two defects, both in the same class: **a verifier and the thing it verified
shared a workspace in the test, and could not in production.**

### 3.1 Cycle member scan exceeded the store's query limit — fixed in `4a84100`

`cycle.MaxCycleMemberScan` is 10,000, and the SQLite store refuses any task
query with a limit above 500. `IndexstoreTaskSnapshotSource.CycleMembers`
therefore **always failed** against a real index — meaning `cycle close` and
`cycle rollover` were broken on both shipped paths: `taskfabric.Serve`
(`internal/taskfabric/relay.go`) and `manifest cycle`
(`cmd/manifest/cycle_membership_cli.go`).

No landed test caught it because every cycle test used a stub snapshot source.
The scan is now paged at the store's own page size while `MaxCycleMemberScan`
keeps its meaning as a bound on the whole snapshot, so the refusal semantics for
an over-large cycle are unchanged.

### 3.2 Close verification was coupled to a workspace-local generation — fixed in `6500926`

The close snapshot's `facts_digest` covered `evidence_generation`, and
`VerifyCloseFacts` **also compared it directly**, and `VerifyRolloverPlan`
compared the whole canonical closing payload — which contains it. Three coupling
points, so fixing any one would have left the defect live.

A generation identifier is `rebuild-<corpus digest>-<nanoseconds>`. A
coordinator maintains its own index and rebuilds on its own schedule, so its
generation **never** equals a caller's. Every caller-signed `cycle/close` and
`cycle/rollover` was therefore refused by every real coordinator, with
`rollover_plan_mismatch`. The `nostrig-zx0` tests passed because one workspace
played both the caller and the verifier.

The fix pins the reading on content that was already in the payload: the
evidence frontier with its digest, plus each fact's own final frontier digest —
event IDs every workspace derives identically. The generation stays as
provenance and is compared by nobody.

This is a **conformance fix, not a contract change**: the normative definition
in [`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md)
§5.3.3 defines `facts_digest` as covering the canonical facts and aggregates and
promises that any reader replaying the same events recomputes the same figures.
The generation was never in that definition. No field was added, removed, or
given a second meaning, so the frozen cycles contract needs no new schema name;
the digest *value* changes, and the affected population is limited to closes
published by a workspace that was also its own verifier, since no cross-workspace
close could ever have been accepted. Recorded in
[`../designs/cycles-rollout.md`](../designs/cycles-rollout.md).

**The defect class is swept.** `evidence_generation` is the only workspace-local
generation identifier in any signed protocol payload. The `expected_generation`
request parameters (hierarchy, epic close, molecule lifecycle) were checked and
cleared: they are optimistic-concurrency tokens a caller obtains from the same
authority it presents them to, and a wrong guess is retryable rather than
impossible.

### 3.3 One stub removed from the suite itself

Re-running the walk exposed the same blindness in the harness: the acceptance
authorizer did not implement `IntakePolicyResolver`, so intake admission never
resolved and every disposition was empty — meaning criterion 1.6's
rebuild-equality fingerprint was comparing nothing to nothing and reporting
agreement. It is now wired to a real applied policy revision, and the test
asserts both the disposition and the policy revision it was derived against.

---

## 4. What Phase 3 inherits

Nothing in this list blocks the Phase 2 declaration. Each is a deferral recorded
in a bead, and the two that limit a criterion are named in §1.

**Limits a Phase 2 criterion.**

* **Content encryption consumers** (criterion 1.2, and the substance of 1.8).
  Task, memory, attachment, notification, and search content must adopt the
  team epoch key before "removed members cannot decrypt future private events"
  means more than the key itself. The epoch machinery is landed and proved; no
  consumer has adopted it.
* **Projected-export completeness** (criterion 1.9). The interchange export
  carries the Beads-shaped families only. Carrying workflow, project, cycle,
  saved-view, template, and team-policy state is the named extension point —
  `FullExportExtension` exists and no CLI supplies one.

**Open beads carried forward.**

| Bead | P | Subject |
|---|---:|---|
| `nostrig-7ul` | 1 | Port the task materializer fold to TypeScript against the Go vector corpus |
| `nostrig-3u1` | 2 | Port the saved-view evaluator to TypeScript |
| `nostrig-nu8` | 2 | Port notification derivation to TypeScript |
| `nostrig-k6d` | 2 | Port task-template and recurrence evaluation to TypeScript |
| `nostrig-c33` | 2 | Notification source-cut facts for project-health/grant/view rules landed; SLA breach remains a versioned timer-source/scheduler follow-up because v1 pins a real source event |
| `nostrig-mui` | 3 | Cycle close aggregates measure at the close cutoff, not cycle start |
| `nostrig-pxu` | 3 | Concurrent intake conversions across coordinators: frontier preflight is not a CAS |
| `nostrig-re1` | 3 | Intake epoch/crash edges |
| `nostrig-wjd` | 3 | Intake requester withdrawal: needs an authorization-model decision |
| `nostrig-kr1` | 3 | Cross-family entity ingest concerns |
| `nostrig-0ww` | 3 | Project command coverage line-items |
| `nostrig-i0z` | 3 | Webhook adapter security surface |
| `nostrig-4i8` | 3 | Flaky: coverage-withholding test races reason classification |

The four evaluator ports (`7ul`, `3u1`, `nu8`, `k6d`) are the web client's
upgrade path from checkpoint-first reading to operation folding, recorded in
[`../designs/web-semantic-certification.md`](../designs/web-semantic-certification.md).

`nostrig-z47`, originally carried by this ledger, is resolved: the canonical
`GateResponseV1` wire value now materializes into the task quality-gate summary
in Go and TypeScript, with the complete response retained in the gate stream.

**External and human-gated, unchanged by this phase.**

* `nostrig-jzr` — upstream go-nostr race. Closed locally by the patched fork in
  `third_party/fiatjaf.com/nostr`; what stays external is the upstream filing,
  which needs an operator's nostr key
  ([`../designs/gonostr-subscription-race.md`](../designs/gonostr-subscription-race.md)).
* `nostrig-5ms` — GRASP access and an outdated `ngit` on the operator host.
* `nostrig-gi3` — adopt cascadia-go contextvm.
* The `bd` binary naming and trademark review, which gates distribution and no
  criterion here ([`../legal/bd-binary-name-review.md`](../legal/bd-binary-name-review.md)).

---

## 5. Certification scope and non-scope

**In scope.** The nine criteria above, proved through real signed events, the
real indexer, the real preparers, the real resolvers, and the real dispatch
authorization seam, over a real SQLite index — plus a live tier against relay
software nobody wrote for this test.

**Deliberately not claimed.**

* The live tier does **not** run `taskfabric.Serve`, and does not exercise
  ContextVM dispatch or NIP-46 signing. Those boundaries have their own live
  harnesses (`test/acceptance/three_agent_live_test.go`, `make acceptance-live`);
  duplicating them here would have produced a slower copy rather than new
  evidence. `live_test.go` says so in its own header.
* The hermetic tier admits every event at the indexer's authorization seam. Who
  may write what is decided in `internal/coordination` and `internal/taskfabric`,
  and criterion 1.3 proves the authorization ceiling adversarially through the
  real seam. Admitting every event elsewhere keeps *does this compose* separate
  from *who signed it*.
* Browser behaviour is `make web-test` and `make web-e2e-live`, not this suite.

---

## 6. Reproducing this report

```sh
make acceptance-team        # the hermetic walk; also runs inside `make check`
make acceptance-team-live   # the same walk against three disposable Docker relays
make check                  # test, vet, race, api-contract, acceptance-team
make compat                 # bd compatibility gate
make web-test               # relay-only web client
```

`make acceptance-team` is part of `make check`, so the walk runs on every push
through the CI `quality` job: a phase gate that only ran on demand would not be
a gate. The live tier is a separate `team-acceptance-live` job
(`.github/workflows/ci.yml`) on `workflow_dispatch` and the nightly schedule,
independent of every other job so a relay container that fails to start can
never block quality — the same arrangement `compat-live` uses. It retains
`build/team-acceptance-live/**`.

`scripts/run-team-acceptance-live.sh` **fails rather than skips** when Docker or
the relays are missing, and treats a skipped Go test as a failure: a live tier
that silently skipped would report success for a run that certified nothing.
