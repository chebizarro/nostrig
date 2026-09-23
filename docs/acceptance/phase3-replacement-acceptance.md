# Phase 3 Linear-class product — replacement acceptance

**Status: DECLARED — Phase 3 is complete.**

Eleven workstreams built the phase and a twelfth gates it. All eight of the
plan's Phase 3 acceptance criteria are audited with cited executable evidence:
six PASS, two PARTIAL, none unproven. Every category the plan committed to
replacing is enumerated and its evidence resolved. Every certified Go↔TypeScript
contract is resolved at both ends.

This report follows the standard set by
[`phase1-beads-parity.md`](phase1-beads-parity.md) and
[`phase2-team-collaboration.md`](phase2-team-collaboration.md): a claim either
names the test that proves it or names the boundary that limits it, and nothing
is passed by design. The three defects this workstream itself found are in §5,
because a phase gate that found nothing would be evidence about the gate rather
than about the phase.

| Field | Value |
|---|---|
| Certified on | 2026-09-07 |
| Workstream | `nostrig-x7v` (Replacement acceptance), Phase 3 epic `nostrig-h6j` |
| Items | `nostrig-u7yf` inventory · `nostrig-ym26` daily journey · `nostrig-y1wj` criteria audit · `nostrig-udpj` convergence audit · `nostrig-dwmx` this report |
| Suites | `test/acceptance/replacement/` (rules), `.../dailyjourney/` (the week), `.../convergence/` (cross-language) |
| Toolchain | `GO_TOOLCHAIN=go1.25.12` (`Makefile`); certification run on go1.26.2 darwin/arm64 |
| Reproduce | `make acceptance-replacement` (one gate, inside `make check`), `make check`, `make compat`, `make web-test` |

This document is the outer table of contents. Each section links the sub-ledger
that carries the detail, so a reader can confirm the phase in one sitting and
descend only where they want to.

---

## 1. The four ledgers

| # | Ledger | Question it answers | Result |
|---|---|---|---|
| 1 | [Replacement inventory](phase3-replacement-inventory.md) | Is every category the plan promised to replace delivered, and what proves it? | **36 categories** — 16 PASS, 18 PARTIAL, 2 GAP; 195 resolved citations |
| 2 | [Daily journey](../../test/acceptance/replacement/dailyjourney) | Can one team actually operate a week on this? | **PASS** — 95 signed events, one projection digest, re-derived from its own events |
| 3 | [Criteria audit](phase3-criteria-audit.md) | Does every sentence in the plan's acceptance list still hold? | **8/8 audited** — 6 PASS, 2 PARTIAL, 0 GAP |
| 4 | [Cross-language convergence](phase3-cross-language-convergence.md) | Do the Go and TypeScript cores still agree, and where do they deliberately not? | **13 certified contracts** — 2 three-way, 11 two-way, 1 Go-only surface |

The four are not four views of one assertion. They fail apart, which is why
there are four: a category can be delivered and its criterion still unproven, a
criterion can hold in isolation and fail in a week, and a week can pass in Go
while the browser derives something else. Rule tests hold them mutually
consistent — evidence cited by one and unknown to another fails.

---

## 2. The eight criteria

Stated in the order the plan states them
([`../designs/nostrig-linear-beads-replacement-plan.md`](../designs/nostrig-linear-beads-replacement-plan.md)
§ "Phase 3 acceptance criteria"). Detail and citations in the
[criteria audit](phase3-criteria-audit.md).

| # | Criterion | Status | Boundary |
|---|---|---|---|
| 1 | A team can operate daily without Linear for issues, projects, cycles, views, triage, notifications, integrations, analytics, and administration | **PASS** | — |
| 2 | Web and CLI clients converge after offline changes and display unresolved conflicts | **PARTIAL** | Each surface proven on its own side against one shared certified contract; no single scenario runs a browser and a Go process together (`nostrig-b32c`) |
| 3 | Imports preserve original identifiers and can be reversed through signed inverse operations | **PASS** | — |
| 4 | API applications cannot exceed their referenced grant scopes | **PASS** | — |
| 5 | Git integration avoids update loops through revision and origin tracking | **PASS** | — |
| 6 | Analytics can be rebuilt from canonical history and declares incomplete relay coverage | **PASS** | — |
| 7 | Hosted service loss does not prevent reconstruction from team-selected relays and backups | **PASS** | — |
| 8 | Accessibility, keyboard navigation, and responsive PWA behavior meet the documented product baseline | **PARTIAL** | Behaviour proven broadly; the *documented baseline* does not exist (`nostrig-7a3f`) |

**Neither partial is a broken mechanism.** Criterion 2's two halves are each
proven and their conjunction is not. Criterion 8 is a documentation gap: what a
user gets today is strong, what the product has committed to is unwritten. Both
are owned, both are filed, and neither is presented as a pass.

---

## 3. The compressed week

The daily journey is the criterion-1 proof and the phase's only end-to-end
narrative: one team, one repository, one week, in order against one corpus.

| Day | What happens | What it proves |
|---|---|---|
| 1 | The owner configures thirteen families through their own production preparers | Administration is entirely signed state; it survives rebuild and an entity-stream-reversed independent reader |
| 2 | A triager (CLI), a member (NIP-07 browser signer) and an installed integration all file work | The surface leaves no trace in state, only in the signature; each principal is admitted for exactly what it holds; the app's out-of-profile call is refused with the coordinator's exact published wording; a signer the policy does not name is refused at ingest |
| 3 | An outsider with no grant submits; a triager admits, attributes to a customer, the signed rules route by tier, the SLA approaches and then breaches | Intake is reachable without a grant; routing reads signed state and matches nothing without the attribution; approaching and breached stay distinct; the breach arrives sealed and coalesces on retry |
| 4 | Work moves from two surfaces, comments land, a merged magic word closes a task, green CI closes another, the dashboard renders | A planned action is never authority until the exact signed operation folds; a mention plans nothing; an incomplete CI matrix plans nothing; the dashboard sees the day |
| 5 | The cycle closes with velocity facts, the analytics trend copies them, rollover names the successor | The numbers are the tasks' own — inflating one by a single task is refused; editing a task after the close does not move the closed cycle's history |
| Extra | A Linear batch is imported, reversed, and the week exported | Reversal is fail-closed on unproven coverage; every pre-import task is byte-identical afterwards; the export declares what it omits |
| Close | The whole week re-derives | 95 signed events converge to one projection digest, from a rebuild and from a reader holding only the events |

Two boundaries are stated in the suite rather than implied: there is no
coordinator process or relay (the transport is owned by the live tiers), and
there is no browser (relay-only boot is proven by the e54 Playwright suite; the
member is modelled by a signer that never yields its key).

---

## 4. Cross-language convergence

Manifest is two implementations of one set of semantics, and there is no server
to arbitrate between them. Thirteen frozen corpora hold them together; the
[convergence ledger](phase3-cross-language-convergence.md) resolves each at both
ends.

The honest scoping matters more than the count. **Three-way agreement is claimed
only where three independent implementations exist** — saved views (pure
evaluator, SQL compiler, TypeScript port) and notifications (pure evaluator,
TypeScript port, and the worker whose deliveries must coalesce with a
client's). For analytics the CLI is *not* a third implementation; it calls the
Go library, and counting a transport would have inflated the evidence.
Customer reports are Go-only by the documented 4k5.6 boundary, and the absence
of a port is asserted rather than assumed.

---

## 5. What this workstream caught

A phase gate that found nothing would be evidence about the gate. This one
found three defects on shipped paths, and the first two share the Phase 2 gate's
class exactly: **two authorities that had to agree, and nobody had made them.**

### 5.1 The `triager` role authorized no triage method — fixed

`internal/coordination` admits a triage decision only from the repository owner
or a holder of the signed `triager` role. The method registry admitted
`triage/*` to admin, operator and maintainer alone — and `GrantRoleTriager`
narrowed onto `RoleDispatcher`, which none of those descriptors listed. So a
triager was refused `method_denied` by the coordinator, while an administrator
who was not also a triager passed the coordinator and had every indexer refuse
the event it signed. **The only principal who could complete a triage end to end
was the repository owner.**

Fixed by giving the signed role its own service role, following the
`RoleNotificationWorker` precedent: `RoleTriager`, mapped alongside
`RoleDispatcher` because acceptance converts through the ordinary `task/create`
path. The published API contract moved additively — `"triager"` joined
`allowed_roles` on exactly seven methods, no counts changed — and was
regenerated and acknowledged. Regression tests state the property in both
directions, including that a plain dispatcher still cannot triage.

### 5.2 Five resolver seams were attached only by unit tests — fixed

`localindex.NewIndexedPolicyAuthorizerWithFetcher` is the read-side authorizer
composition used by the daemon, the local index and backup restore. It never
attached the workflow **revision** resolver, nor the permission resolver for
workflow configuration, templates, projects/conversation links, or delegated
keys. Consequence: **a workflow-pinned task operation could never be folded**,
and non-owner projects, templates and delegated keys stayed permanently
unresolved. Fail-closed, so nothing was ever wrongly admitted — and quiet,
because an unresolved event is retried forever and looks like a slow relay.

The same file's own comments record this class being fixed twice before, for
cycles and for notifications. It was fixed a third time, and pinned:
`AttachedResolvers()` plus a wiring test that fails if any seam goes unattached.

### 5.3 A fresh reader cannot sync a repository older than five minutes — **filed in this walk, PATCHED after it** (`nostrig-sx5v`, P1)

> **Status: fixed.** This section is preserved as the finding the walk made,
> because a gate's value is what it caught. The fix landed after the phase
> closed and is described at the end of this section and in §7.

Ingest re-authorized grant-resolved families through
`teampolicy.EffectivePermissionResolver.Resolve` with `CommandAt =
event.CreatedAt`, and `decide()` applies an unconditional skew bound against the
wall clock. Reproduced exactly:

```
historical event, wall clock   -> denied,  reason=clock_skew
same event, clock at the event -> allowed
```

For a live subscriber the bound is correct and load-bearing: a command is a
request to act *now*, and a replayed old command must not be admitted. At ingest
the event is not a command — it is a historical fact, and the question that
matters is whether the grant was active at the event's own instant, which the
resolver already answers separately.

Consequence: a **new** workspace syncing a repository from relays refuses every
grant-resolved event older than five minutes — triage decisions, non-owner
cycles, shared saved views, notification deliveries, templates, projects,
conversation links, delegated-key operations. The repository's history cannot be
reproduced by a reader that was not already running.

No existing suite catches it, and the reasons are instructive: rebuild replays
*stored* decisions rather than re-authorizing; the Phase 2 team walk proves
relay-only recovery but with a permissive ingest authorizer; the ops-hardening
walk uses the real authorizer but its corpus is owner-signed, and the owner takes
a shortcut before the resolver is consulted.

**It was filed rather than patched deliberately.** The fix is a design decision
with security weight — separating ingest-time authorization ("was this allowed
when it was signed") from dispatch-time authorization ("is this allowed now") —
and weakening a live-dispatch bound at the end of an acceptance item is not a
call to make unilaterally.

**How it was fixed.** `teampolicy.PermissionRequest` gained a closed
`AuthorityCheckKind` with no valid zero value. `AuthorityCheckIngestHistorical`
evaluates every temporal predicate at the event's own signed instant and never
reads the wall clock — not for skew, and not for "has this grant lapsed since",
which would have made the same signed history fold differently depending on the
day a reader synced it. `AuthorityCheckDispatchLive` keeps the skew window and
the still-live-now requirement exactly as they were. A request naming neither is
`unresolved` with `authority_check_unspecified`, so no call site inherits a
hidden default; the assignment of all 29 shipped sites (20 ingest, 9 dispatch) is
written down and enforced by an audit test that fails on any new unlisted site.

The walk's own workaround is gone with it: `independentReader` no longer steps
the resolver's clock to each event's `created_at`, and replays the week-dated
corpus under the real wall clock instead. Reverting the ingest exemption makes it
fail with `status="rejected" reason="authorization_denied"`, so this walk is now
the end-to-end regression test for the defect it found.

### 5.4 A cross-ledger drift, caught by the rule that exists for it

When the criteria audit first ran its consistency rule, **25 pieces of evidence
the audit rests on were unknown to the inventory**. The inventory was genuinely
thinner than the criteria evidence. All 25 were routed to the categories they
belong to. This is the smallest finding here and the most characteristic: the
rule that caught it exists because two ledgers describing one repository will
drift unless something refuses to let them.

---

## 6. Summary

| Ledger | Result | Unproven? |
|---|---|---|
| Inventory | 36 categories: 16 PASS, 18 PARTIAL, 2 GAP | No — both GAPs are filed and cite their honest refusal |
| Daily journey | One week, 95 events, one digest | No |
| Criteria audit | 8/8: 6 PASS, 2 PARTIAL | No — every criterion cites live evidence |
| Convergence | 13 contracts resolved at both ends | No |

**Declaration: Phase 3 is complete.** Every criterion has a known truth value
and a named owner for the part that is still false. That is the standard Phase 1
and Phase 2 were declared against, and it is the standard applied here: a phase
is not declared because every sentence in it came true, but because every
sentence has been checked and the false parts are owned.

Two GAPs, two PARTIAL criteria and eighteen PARTIAL categories are carried
forward. The one P1 defect has since been fixed. All of them are in the plan's
consolidated deferrals table
([`../designs/nostrig-linear-beads-replacement-plan.md`](../designs/nostrig-linear-beads-replacement-plan.md)
§ "Consolidated deferrals"), each with a bead and a proposed disposition.

---

## 7. What comes after

**`nostrig-sx5v` was the one item that should not wait for a phase boundary**, and
it did not: it is **fixed**. It was a P1 correctness defect on the sync path,
filed with an exact reproduction and a shaped fix, and it was patched
immediately after the phase closed by splitting ingest-time from dispatch-time
authorization (§5.3). Everything else in the deferrals table is scope,
documentation, or a decision; that was the only thing that *was* broken.

The remaining deferrals divide into four honest kinds, and the plan's table says
which each one is: **scope** deliberately not built (multi-region replication —
declined by design in favour of [Fork-Per-Region](../designs/multi-region-fork-model.md),
SAML, the TypeScript SDK, the hosted Postgres backend), **inheritance** carried
from Phase 2 (content encryption), **documentation** owed (the accessibility
baseline), and **defects found and not yet fixed** (`nostrig-rvzz`,
`nostrig-yj2a`, `nostrig-mb1p`).

---

## 8. Reproducing this report

```bash
make acceptance-replacement   # the whole x7v suite as one gate
make check                    # includes the above
make compat                   # the bd compatibility gate
make web-test                 # the TypeScript ends of the certified corpora

go test ./test/acceptance/replacement -update   # regenerate the three sub-ledgers' tables
```

The three sub-ledgers carry generated tables rendered from their manifests
(`inventory.json`, `criteria.json`, `certifications.json`) and hand-written
narrative around them. This document is entirely hand-written: it is the summary
a reader is owed, and a generator cannot say why a limit is the right limit.
