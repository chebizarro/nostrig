# Fan-out dispatch: the assignee-selection policy

Bead: `nostrig-swto` (P3). Parent deferral: `nostrig-xnkm`
(`docs/designs/dispatch-caller-authority.md`), which shipped self-claim dispatch
and named this as the one thing it would not decide.

> **Corrigendum — historical authorization policy (2026-09-12).** This memo
> preserves the design context that existed when it was written. Its references
> to `task/assign` using broad `allWriteRoles()` authorization are not current.
> `nostrig-x7fs` (commit `635e76d`) narrowed the runtime descriptor to
> dispatcher authority plus the scoped integration-bot path and added a
> fail-closed field allowlist for the assignment envelope. `nostrig-anys`
> (commit `5888fda`) then aligned the published method manifest and SDK contract
> copies with those narrower roles. The historical analysis below is unchanged;
> current policy is narrower than it describes.

This document answers: when dispatch acts on more than one worker's behalf, who
becomes the assignee of each unit, and what rule chooses. It answers it against
what the code already does, and the code turns out to have most of an answer
already.

---

## 1. What xnkm deferred, and why

`docs/designs/dispatch-caller-authority.md` §7, in full:

> **Fan-out assignment to other workers is not built.** A dispatcher-granted
> caller assigning the ready wave across a roster of agents is a coherent feature
> and it would still be caller-authority-only (`task/assign`, ordinary dispatcher
> authority, no new principal). It is deferred because it needs an
> assignee-selection policy — round-robin, skills match, load, or a signed roster
> — and the plan makes no such decision. Inventing one here would be inventing
> semantics the plan does not have, which is the failure mode this workstream was
> told to avoid.
>
> Self-claim dispatch is the subset that needs no decision the plan has not
> already made, so it is the subset that ships. A future assignment mode would
> extend this command with an explicit signed roster; the planner's candidate
> ordering — wave index, then task ID — is already the input such a mode would
> consume.

Two things are load-bearing in that passage and both survive review:

1. The deferral is **not an authority question**. `RoleDispatcher` already holds
   `task/assign` (`internal/taskfabric/methods.go:416-420`,
   `AllowedRoles: allWriteRoles()`), and xnkm §5b establishes that a dispatcher
   is a caller role, not an automation principal. Nothing in fan-out needs a new
   method, role, key or signed entity. **The whole open question is *ordering*
   and *eligibility*, not permission.**
2. xnkm already froze the candidate ordering the selection would consume: wave
   index, then task ID, from a pure function over one `SwarmReport`
   (`internal/dependency/dispatch.go`, `PlanDispatch`).

## 2. Where fan-out actually happens today

Two things in the tree are called fan-out and only one of them is the one the
brief means.

### 2a. `dispatch` does not fan out — by construction

`internal/dependency/dispatch.go` produces `[]DispatchClaim`, and
`cmd/manifest/dispatch_cli.go` emits each as `task/claim` with exactly two
parameters:

```go
params := map[string]any{"task_id": claim.TaskID, "base_event_id": claim.BaseEventID}
```

`DispatchRequest` has **one field** (`Max`), and its doc comment says why:

> There is deliberately no claimer field. […] Fan-out assignment to other workers
> is deferred, and deferring it is why this struct has one field.

A source-level rule test (`internal/taskfabric/dispatch_registry_rule_test.go`)
refuses a `claimer` parameter in the dispatch CLI. So today's default is not
"self-assign by convention" — it is **assignee is never written at all**, and the
coordinator derives the worker from the signature.

### 2b. The real N-way split is `formula.Instantiate` — and it assigns nobody

The command that takes one thing and produces N sub-tasks is molecule pour.
`internal/formula/instantiate.go` builds a root epic (`issue_type: "epic"`) plus
one `MoleculeTaskSpec` child per rendered step. Every child carries:

- `Queue` — the step's own queue, defaulting to the formula **category**
  (`queue := string(request.Proto.Category)`, i.e. `work` or `swarm`);
- `Skills`, `Labels`, `SpecIDs` — copied from the step;
- `ParentID`, `TemplateID`, `Dependencies`, `ExpiresAt`.

It carries **no assignee field**. `MoleculeTaskSpec` has none, and
`internal/taskfabric/molecule_mutation.go:351` sets skills, not an owner.

This is the precedent the brief asked about, and it is unambiguous: **Manifest's
existing fan-out routes by queue and skills and leaves the work unassigned.**
Selection is a *pull* the worker performs (`queue/claim-next`,
`internal/taskfabric/methods.go:636`, sharing `handleClaim` with `task/claim`),
not a *push* the fan-out performs.

## 3. What Manifest promises about ownership — the constraint nobody wrote down

Three mechanisms, none of them documented as a policy, jointly constrain what any
selection rule may do:

**(i) Assignment is a readiness *blocker*.**
`internal/dependency/readiness.go:314`:

```go
if strings.TrimSpace(state.Assignee) != "" {
    evaluation.blocking = append(evaluation.blocking,
        ExclusionReason{Code: ReasonAssigned, State: state.Assignee, Retryable: true})
}
```

An assigned task is **not ready**, for anyone, including its assignee. Dispatch
already excludes it (`DispatchNotReady`, carrying `assigned` unmodified).
Consequence: assignment is *self-suppressing*, which gives fan-out the same
replay convergence self-claim has (xnkm §5c.1) — a second run plans nothing for a
task the first run assigned. It also means **a misassignment removes work from
every future plan** until someone clears it.

**(ii) Only the assignee may claim or report.**
`internal/taskfabric/authz.go:1476`:

```go
if authorization.RequireAssignee {
    if issue == nil || ((!authorization.AllowUnassigned || issue.Assignee != "") &&
        issue.Assignee != self && issue.Assignee != caller) {
        return "worker_not_assignee"
    }
}
```

For `RoleWorker`, `task/claim` is `{RequireAssignee: true, AllowUnassigned: true,
EnforceWorkerIdentity: true}` (methods.go:407) and `task/update` is
`{RequireAssignee: true}` (methods.go:446). So: **unassigned ⇒ any worker may
claim; assigned ⇒ only that worker may claim or update.** This is the implicit
ownership rule the brief suspected exists. It does.

**(iii) Assignment has no lease and no expiry.**
`task/claim` accepts `lease_seconds`; `task/assign` does not
(methods.go:405 vs. 418). `task/release` requires a `lease_id`. A claim therefore
times out; an assignment does not. Pushing work onto a worker who never shows up
strands it indefinitely, with no code path that reclaims it.

Taken together: **push-assignment is strictly narrowing and strictly
irreversible-by-timeout.** Every fan-out selection converts "any eligible worker
may take this" into "exactly this worker, forever, or until a human intervenes".
That asymmetry — not authority — is what should govern the choice below.

## 4. The candidates, judged against (i)–(iii)

| | Policy | Verdict |
|---|---|---|
| (a) | Assignee is the caller | **Already shipped**, and not as assignment — dispatch omits the field entirely. Restating it as a fan-out policy would be a no-op with a new name. |
| (b) | Round-robin over a role/team pool | Eligible pool is computable today: `indexstore.ListRoleGrants` (`store.go:36`) over `RoleGrantRecord`, filtered to `GrantRoleWorker` and `RepositoryScopes`. But *implicit* pool membership means a newly-granted worker silently changes an otherwise reproducible plan. Round-robin **as an ordering** is fine; round-robin **as an eligibility source** is not. |
| (c) | Load-balanced against workload | Workload is computable (`ViewGroupAssignee`, saved-view projections), but it requires a **second read** whose generation and completeness are *not* among the seven evidence fields the plan republishes (xnkm §4). A plan that cannot be recomputed from its own evidence is an assertion. Refuse. |
| (d) | Explicit assignee list in the operation | The only option where the plan is a pure function of (report, instant, bound, **caller-supplied roster**) — all four visible in the envelope and in a diff. Matches xnkm §1a's "narrowing" rule: a policy that refuses too much widens later; one that assigns too much has already published. |
| (e) | Rule-based predicates over projection | This is `manifest.dispatch-policy.v1` by another name. xnkm §4 already refused it: the declarative signed policy exists (hierarchy, `blocks`, `policy_revision`, workflow), and a second surface gives two signed answers to one question. Refuse. |

## 5. Recommendation

**(d) with (b) as the tie-break inside it — an explicit roster, assigned by
deterministic rendezvous, intersected with the signed grants.**

```text
manifest dispatch run <epic> --at <RFC3339> [--max N]
    [--to <npub> ...]        # explicit roster; repeatable
    [--assign-only]          # emit task/assign, never task/claim
```

Behaviour, precisely:

1. **No `--to` ⇒ today's behaviour, byte for byte.** Self-claim, no `claimer`,
   no `assignee`. The single-field `DispatchRequest` case is preserved as the
   default, not as a special case.
2. **`--to` given ⇒ every claim in the plan becomes a `task/assign`**, never a
   mix. A run that both claims for itself and assigns to others would make the
   caller a participant in its own distribution, and "who got the leftovers" is
   the question no ordering rule answers well.
3. **The roster is validated, not invented.** Each `--to` principal is looked up
   via `ListRoleGrants` and must hold `GrantRoleWorker` in an active state with
   the repository in scope. A principal that does not is a **usage error that
   refuses the whole plan** — not a skip. Assigning to someone who cannot claim
   produces a task that is unready (blocker (i)) and unclaimable (blocker (ii)):
   a permanently dead node with a signed event behind it.
4. **Selection is rendezvous over the frozen ordering.** Candidates are already
   ordered by (wave index, task ID). Roster is sorted by principal. Assignment
   is `roster[i mod len(roster)]` for candidate index `i` — plain round-robin
   over two canonically sorted lists, so it is a pure function with no map
   iteration reaching the output, exactly as `PlanDispatch` already promises.
   No hashing, no stickiness: a task that moves waves *should* move workers,
   because it is a different plan.
5. **Skills are reported, never matched.** The plan emits each task's `Skills`
   alongside its assignee so a reader can see a mismatch, but dispatch does not
   filter on them. Skills-matching is a scoring function, and a scoring function
   is (e) wearing a heuristic's clothes.

### Why this and not the others

- It is the only candidate where the assignment is **recomputable from the
  envelope**: report evidence (7 fields) + instant + bound + roster, all
  published, all in the operator's command line and therefore in the diff.
- It respects the narrowing rule under constraint (iii): the operator who names
  the roster is the person who knows those agents are alive. No code in the tree
  can know that — there is no heartbeat, no lease on assignment, no liveness
  projection.
- It reuses the pull-default rather than replacing it. §2b's precedent
  (queue + skills, unassigned) remains the *cheap* path; push-assignment stays
  the explicit, operator-named exception, which is the correct ratio given that
  every push narrows an open pool to one.
- It contradicts nothing in xnkm: no new method (`task/assign` is registered and
  handled), no new role (`RoleDispatcher` is live), no new signed entity (grants
  are already signed and already indexed), no new principal (the operator signs).

### Is `swto` a new policy, or the recurrence/category pattern applied?

Mostly the latter, with one genuinely new decision.

*Applied pattern:* the explicit `--at`, the bounded plan, the pure planner, the
report-as-sole-evidence discipline, and "the caller supplies the declaration"
are all recurrence's and xnkm's, unchanged. The candidate ordering is already
frozen.

*Genuinely new:* nothing else in the tree ever writes an assignee as part of an
automated act. Pour does not. Recurrence does not. `queue/claim-next` does not —
it converts an unassigned task into a claimed one **by the caller**. So fan-out
is the first place Manifest would push ownership onto a third party, and
constraints (i)–(iii) exist precisely because nobody has done it yet. The
decision this document makes is therefore narrow but real: *ownership may only
be pushed onto principals the operator names and the grants confirm.*

## 6. Implementation shape

| File | Change |
|---|---|
| `internal/dependency/dispatch.go` | `DispatchRequest` gains `Roster []string` (canonically sorted by the caller of `PlanDispatch`, re-sorted defensively). `DispatchClaim` gains `Assignee string` (empty ⇒ self-claim). `PlanDispatch` assigns `roster[i % len(roster)]` over the claim slice after the existing loop; ordering and accounting invariant untouched. New `ErrDispatchRosterEmpty` / `ErrDispatchRosterUnauthorized`. ~40 lines. |
| `internal/dependency/dispatch_test.go` | Determinism vector (same report + same roster ⇒ same assignment map); empty-roster ⇒ no `Assignee` anywhere; roster ordering is insensitive to `--to` argument order. |
| `cmd/manifest/dispatch_cli.go` | `--to` (StringSlice) and `--assign-only` on `addDispatchPlanningFlags`. Roster validation via the existing indexed-read seam (`opts.read`) calling `ListRoleGrants`. In the run loop, branch to `buildAgentCommand("task-assign", …)` with `{task_id, assignee, base_event_id}`. ~60 lines. |
| `internal/taskfabric/dispatch_registry_rule_test.go` | Extend: the existing refusal of `claimer` stays; add that the CLI emits no signing call and no private-key type on the assign path either, and that no `dispatch/assign` method is registered. |
| `docs/designs/dispatch-caller-authority.md` §7 | Replace the deferral paragraph with a pointer here. |
| `docs/agent-cli.md` | Surface `--to` / `--assign-only`, and state constraint (iii): assignment has no lease. |

Envelope: `manifest.dispatch-run.v1` gains `assignee` per dispatched item and a
top-level `roster []string`. Same seven evidence fields. No new schema name — the
run envelope is already versioned and this is an additive optional field.

## 7. Surprises — where the code contradicts the brief

1. **"When a dispatch splits into N sub-tasks" — dispatch never splits
   anything.** It creates no tasks at all; xnkm §6 draws the distinction
   explicitly (recurrence produces *new* entities, dispatch mutates *existing*
   ones). The N-way split lives in `formula.Instantiate`, a different command
   with a different bead lineage. If `swto` was scoped as "who owns the
   sub-tasks a split produces", the honest answer is that the split already
   shipped and already answered: **nobody**, routed by queue and skills.

2. **The precedent points the opposite way from the brief's framing.** The brief
   asks which *push* policy to adopt. Both existing fan-out surfaces — pour and
   `queue/claim-next` — are *pull*. The recommendation above is deliberately a
   minority path bolted beside the pull default, not a replacement for it.

3. **Assignment is a readiness blocker, and that is undocumented anywhere.**
   `ReasonAssigned` at `readiness.go:314` means every fan-out assignment
   immediately removes its task from every future plan. This is *good* for
   replay convergence (it is the assignment analogue of `claim_confirmed`) and
   *bad* for recovery — see (4).

4. **`task/assign` has no lease; `task/claim` does.** methods.go:405 lists
   `lease_seconds` as optional on claim; :418 does not on assign. `task/release`
   requires a `lease_id`, so there is no release path for an assignment either.
   A pushed task whose assignee never wakes up is stranded with no timeout and no
   automated reclaim. This is the single strongest argument for an
   operator-named roster over any computed one, and it is a real gap: worth its
   own bead (*"assignment has no expiry or automated reclaim path"*).

5. **`RoleDispatcher` can assign but cannot claim.** Its `task/update`
   `FieldAuthorization` is `{AllowedFields: ["task_id","repo_addr","priority"]}`
   (methods.go:447) and `task/assign` sits under `allWriteRoles()`. So a
   dispatcher-only principal running `--assign-only` is coherent, while the same
   principal running today's self-claim dispatch would need `RoleWorker` too.
   Fan-out mode is, unexpectedly, the mode that fits `RoleDispatcher` *better*
   than the mode that already shipped.

6. **A signed roster entity is not needed and would be a regression.**
   xnkm §7 speculated a "signed roster". The grants already are one:
   `RoleGrantSnapshotV1` (`internal/protocol/team_policy.go:203`) carries
   `Principal`, `Roles`, `RepositoryScopes`, `WorkerIdentity` and `State`, and
   `indexstore.ListRoleGrants` already queries it. Minting
    `manifest.dispatch-roster.v1` would be the second-signed-answer defect xnkm §4
    refused for dispatch policy — same shape, different noun.
    
    ## Corrigendum (2026-09-08)
    
    ### §5 recommendation was wrong about emitted operations
    
    The swto memo §5 stated:
    
    > every claim in the plan becomes a `task/assign`
    
    and the implementation shape table in §6 named `buildAgentCommand("task-assign", …)`.
    This is wrong per the frozen "dispatch names nobody" invariant recorded in
    `TestDispatchCLINamesNoPrincipalAndSignsNothingItself`
    (`cmd/manifest/dispatch_cli_test.go`). That test asserts that `dispatch_cli.go`
    contains no `"assignee"` literal, no `PrivateKey`, and no `Sign` call. A `task/assign`
    emitted from dispatch would add `"assignee"` to the file and would make dispatch an
    assignment engine.
    
    **What actually shipped:**
    
    1. Dispatch continues to emit `task/claim` with exactly two parameters
       (`task_id`, `base_event_id`), naming nobody. The invariant is unchanged.
    2. `DispatchClaim` gains a decorative `Assignee string json:"assignee,omitempty"` —
       a companion annotation set by the round-robin planner but never written into
       the signed operation.
    3. The CLI outputs the (task_id → assignee) mapping as a separate `assign` line
       in text mode, or as the `assignee` field of each claim in JSON mode.
    4. No `task/assign` is emitted by dispatch. The caller iterates the companion
       mapping and uses the existing `task assign <id> <assignee>` command as a
       separate step, preserving caller authority for every signed assignment.
    
    ### Adjacent defects (not fixed)
    
    - §5 line 2: "emit task/assign, never task/claim". Same defect as above.
    - §6 `dispatch_cli.go` row: `buildAgentCommand("task-assign", …)`.
      Never shipped; the command built is still `"task-claim"`.
    - §6 `dispatch_registry_rule_test.go` row: "add that the CLI emits no signing
      call" — the existing invariant test already covers this.
    - §5 `--assign-only` flag: not implemented. Left deferred; would be a separate bead.
