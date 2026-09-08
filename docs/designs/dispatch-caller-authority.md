# Automatic dispatch under the caller's own authority

Bead: `nostrig-xnkm`. Parent deferral: `nostrig-xjlj` ("Automatic dispatch",
the last open item of the Hierarchy/swarm row).

The plan states the constraint before it states the feature
(`nostrig-linear-beads-replacement-plan.md` §"Consolidated deferrals", and the
Hierarchy/swarm prose at §"Hierarchy/swarm groundwork"):

> Automatic dispatch — acting on the validator's waves without a human asking —
> is the one genuinely open item, and it carries a standing constraint: it must
> travel the ordinary signed create/claim path under the caller's own authority,
> as recurrence did. Recurrence registered no `recurrence/run` method and minted
> no `recurrence-worker` role [...] Automatic dispatch inherits the same
> discipline, which rules out a dispatcher principal rather than leaving the
> choice open.

This document says what dispatch decides, on what cadence, within what bounds,
from what evidence, and why the caller-authority discipline is not merely
satisfiable here but is the *cheapest* way to build it.

---

## 1. What dispatch decides

Dispatch decides **which of the swarm validator's ready wave members the calling
worker claims next**, and nothing else.

It does not decide who does the work: the caller does the work. It does not
decide priority: the dependency policy and the wave layering already did. It
does not decide what work exists: `task/create` did, in a previous unrelated
command. It converts a read-only classification the validator already produces
into the ordinary signed claims a worker would otherwise have typed by hand.

The unit is one epic subgraph, named exactly as `manifest swarm validate` names
it. The output is an ordered list of `task/claim` commands.

### 1a. Decisions this document makes that the plan does not

Three questions the plan leaves open. Each is resolved by **narrowing**, because
a bound that refuses too much can be widened later by a change that is visible
in a diff, while a bound that dispatches too much has already published signed
events.

| Question | Decision | Why |
|---|---|---|
| Which caller? | The **caller itself**, always. Dispatch submits `task/claim` and **never sends the `claimer` parameter**, so the coordinator derives the authorized worker from the signature. | This is what makes "no dispatcher principal" structural rather than aspirational. A dispatch that could name a claimer would be an assignment engine wearing a claim's clothes. |
| Which nodes are dispatchable? | **Leaves of the hierarchy subgraph only.** Any report node with a child in the same report is a container and is excluded. | The subgraph root is an epic, and an epic is a container, not a unit of work. Generalising root-exclusion to container-exclusion costs nothing and removes the "is this parent claimable?" question entirely. |
| How many at once? | A bounded plan: `--max`, default 32, hard ceiling 256. Exceeding it sets `truncated` rather than silently dropping. | Recurrence froze a per-plan cap for the same reason. An unbounded plan is an unbounded burst of signed events. |

### 1b. What dispatch refuses

Dispatch refuses the whole plan — no claim is submitted — when:

- the report is **structurally invalid** (`connected=false`, or any finding other
  than `dependency_incomplete`);
- the report contains **any cycle**. The validator already suppresses all waves
  when a cycle exists, so a cyclic subgraph has nothing to dispatch and saying so
  explicitly is better than dispatching an empty plan and reporting success;
- **dependency evidence is incomplete** (`completeness != complete`, a missing
  generation or snapshot token, or a `dependency_incomplete` finding). Recurrence
  skips a template whose completeness is not `complete` for the same reason:
  acting on partial evidence creates state under rules that may not survive.

  `swarm validate` offers `--allow-incomplete` and dispatch does **not**, and the
  flag is absent rather than ignored. Validation only reports, and a reader can
  see the qualification on a qualified answer; a signed claim carries no
  qualification. A registered flag the command must disregard is surface with
  nothing behind it — the same defect as a method with nothing behind it — so it
  is not registered. `TestDispatchOffersNoAllowanceToActOnPartialEvidence` holds
  both halves: dispatch refuses the flag, and `swarm validate` still accepts it.

Dispatch refuses **individual nodes**, with a named reason, when they are:

- **not ready** — present in a wave's `task_ids` but absent from its
  `ready_task_ids`. The readiness engine's own exclusion codes travel in the
  plan, unmodified. This already covers assigned-to-someone-else
  (`assigned`), already-claimed (`claim_confirmed`,
  `claim_unsafe_until_confirmed`), deferred, pinned, hooked, archived, deleted,
  purged, expired, review- and quality-gated, and not-in-an-actionable-status;
- **structural containers** — a node with a child in the report;
- **beyond the bound** — everything after `--max` candidates, reported rather
  than dropped.

Every node in the report is either claimed or excluded with a reason. The
planner asserts this as an invariant, so a node cannot fall out of the accounting
silently.

## 2. Cadence

**There is no cadence inside the product, and that is the design.**

`manifest dispatch run --at <RFC3339>` takes its evaluation instant as a required
explicit parameter and reads no clock, exactly as `manifest recurrence run --at`
does. What makes the run reproducible is that the instant is an input: a rerun, a
replay, a second operator, and a relay-direct client all compute the same plan
from the same signed state.

"Automatic" is therefore a property of the *operator's* environment — a cron
entry, a CI step, an agent loop — and not of a daemon inside the coordinator.
This is the same answer recurrence gave, and it is what keeps the caller's
signature on every event: a scheduler that signed for itself would be the
automation principal the plan rules out.

## 3. Bounds

Dispatch inherits every bound the validator already enforces and adds one:

| Bound | Value | Source |
|---|---|---|
| Hierarchy depth | ≤ 16 | `dependency.MaxSwarmDepth` |
| Subgraph nodes | ≤ 10,000 | validator |
| Hierarchy + blocks edges | ≤ 250,000 | validator |
| Claims per plan | 32 default, 256 ceiling | this document |
| Scope | one epic subgraph, one repository, one generation | validator |

Boundary dependencies — edges whose target is outside the hierarchy subgraph or
outside the repository — are **never** dispatched. They are not report nodes, so
they are not candidates; the readiness engine has already folded their state into
the readiness of the nodes that depend on them.

## 4. Evidence

Dispatch uses exactly one evidence artifact: the `dependency.SwarmReport`
produced by the unchanged `SwarmAnalyzer`, at the caller's explicit instant, over
one generation-consistent `GraphSnapshot`.

The report already carries everything a reader needs to reproduce a plan:
`generation_id`, `snapshot_token`, `policy_revision`, `evaluated_at`,
`completeness`, `root_task_id`, and `hierarchy_digest`. The dispatch envelope
republishes all seven, because a plan without them is an assertion and a plan
with them is a claim somebody else can check.

The per-node CAS basis is `SwarmNode.ProjectionRevision`, which the report
already carries — dispatch does not re-read a revision it did not plan against.
A claim whose basis has moved is refused by the ordinary CAS check rather than
retried, so a plan computed against a stale snapshot cannot act on it.

**No new signed entity is required.** This is worth stating plainly because the
obvious design is a `manifest.dispatch-policy.v1` declaring what to dispatch, and
it would be redundant: the declarative signed policy already exists as the
hierarchy events, the `blocks` edges, the repository dependency policy
(`policy_revision`), and the workflow. Adding a second policy surface would give
two signed answers to one question.

## 5. Caller authority — the rationale, and one correction to the brief

### 5a. Why no method

`dispatch/run` would be a registered name with no distinct handler and no
distinct capability behind it. Every command dispatch emits is an ordinary
`task/claim`, authorized by the caller's ordinary claim authority, gated by the
ordinary `FieldAuthorization` on that descriptor, and published through the
ordinary path. That is precisely the defect the registry discipline
(`nostrig-xuf`) exists to prevent, and precisely why recurrence has no
`recurrence/run`. `internal/taskfabric/dispatch_registry_rule_test.go` locks the
absence.

### 5b. Why no *new* role — and why `RoleDispatcher` is not a counterexample

`taskfabric.RoleDispatcher` and `protocol.GrantRoleDispatcher` **already exist**
and are live: a dispatcher may `task/assign` and may `task/update` the `priority`
field and nothing else (`methods.go`, the `FieldAuthorization` on
`task/update`). It is granted on-Nostr through the ordinary team-policy grant
path and it is exercised by the daily-journey acceptance suite.

This is not the thing the plan rules out. `dispatcher` is a **caller** role held
by a human or an agent acting for one, describing an ability — assign work,
reprioritize work — that a person has whether or not this feature exists. What
the plan rules out is an *automation principal*: a key the system holds and signs
with on nobody's behalf, of the shape `9hb` established for forge webhooks, where
there is no caller to attribute the act to.

Automatic dispatch has a caller. So:

- it mints **no new role**;
- it grants `RoleDispatcher` **no new method** — dispatch runs under ordinary
  claim authority, which `RoleWorker` already has, and a dispatcher-granted
  caller gains nothing from this feature it did not have before;
- it holds **no key of its own**. The CLI signs through the same
  `cliapp.Runtime.ExecuteSignedMutation` seam every other mutation uses, with the
  operator's own key.

A source-level rule test refuses any signing call, private-key type, or
`claimer` parameter in the dispatch CLI, so the three sentences above are
enforced rather than promised.

### 5c. Determinism and replay

Same signed state + same explicit instant + same caller + same bound ⇒ the same
plan, byte for byte. The planner is a pure function of the report: no clock, no
I/O, no map iteration reaching the output.

Replay is safe by two mechanisms working together:

1. **The plan converges.** After a successful claim the task is claimed, so the
   readiness engine excludes it (`claim_confirmed`) and the second run plans
   nothing for it. Suppression is read from authoritative projected state, never
   from a cursor — there is no cursor to lose, and a rebuilt index re-derives the
   same readiness from the same signed events.
2. **The command collides.** Even against a stale plan, the claim carries the
   `base_event_id` it planned against, so a task whose revision has moved is
   refused by CAS rather than double-claimed.

## 6. Where the recurrence precedent does *not* map

Named rather than glossed, because the mismatch is real and it changes what
"idempotent" means:

| | Recurrence | Dispatch |
|---|---|---|
| Produces | **new** entities (`task/create`) | mutations of **existing** entities (`task/claim`) |
| Identity | *derived* — an occurrence key digests (evaluator revision, template coordinate, event ID, instant, series index) into the task ID, so a replay converges on the task that already exists | *given* — the task ID is already authoritative; there is nothing to derive |
| Forgery barrier | the coordinator recomputes the occurrence key and proves the instant is a member of the template's own series, so a caller may replay an occurrence but never invent one | the CAS basis and the caller's own claim authority; a caller cannot claim a task it may not claim, and cannot claim a revision that has moved |
| Replay outcome | converges on the same task | second plan is empty; a stale command is refused |
| Signed declaration it acts on | `manifest.template.v1` recurrence block, a purpose-built entity | the hierarchy, `blocks` edges and dependency policy — entities that already existed |

The consequence: recurrence needed a pure evaluator package with a golden-vector
corpus because it was inventing identities that a browser and a coordinator had
to agree on. Dispatch needs no such thing — it selects from identities that
already exist, and the selection rule is a pure function over an artifact the
validator already computes deterministically. The planner is correspondingly
small, and that smallness is the point rather than a shortfall.

## 7. Deferred, explicitly

**Fan-out assignment to other workers is not built.** A dispatcher-granted caller
assigning the ready wave across a roster of agents is a coherent feature and it
would still be caller-authority-only (`task/assign`, ordinary dispatcher
authority, no new principal). It is deferred because it needs an
assignee-selection policy — round-robin, skills match, load, or a signed roster —
and the plan makes no such decision. Inventing one here would be inventing
semantics the plan does not have, which is the failure mode this workstream was
told to avoid.

Self-claim dispatch is the subset that needs no decision the plan has not already
made, so it is the subset that ships. A future assignment mode would extend this
command with an explicit signed roster; the planner's candidate ordering — wave
index, then task ID — is already the input such a mode would consume.

## 8. Surface

```text
manifest dispatch plan --epic <id> --at <RFC3339> [--max N]   # read-only
manifest dispatch run  --epic <id> --at <RFC3339> [--max N] [--dry-run]
```

Envelopes: `nostrig.dispatch-plan.v1`, `manifest.dispatch-run.v1`. Both carry the
report's seven evidence fields, the ordered claims, and the full exclusion
accounting. `plan` never publishes; `run --dry-run` is `run`'s plan without
publication, so an operator can diff the two and see that they agree.

No registered method. No new role. No new signed entity. No new principal.
