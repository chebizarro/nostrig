# task/assign: lease and automated reclaim

Bead: `nostrig-pn6i` (P3). Design only — no code changed by this document.

> **Corrigendum — historical authorization policy (2026-09-12).** This memo
> preserves the design context that existed when it was written. Its references
> to `task/assign` using broad `allWriteRoles()` authorization are not current.
> `nostrig-x7fs` (commit `635e76d`) narrowed the runtime descriptor to
> dispatcher authority plus the scoped integration-bot path and added a
> fail-closed field allowlist for the assignment envelope. `nostrig-anys`
> (commit `5888fda`) then aligned the published method manifest and SDK contract
> copies with those narrower roles. The historical analysis below is unchanged;
> current policy is narrower than it describes.

## 1. Scope and problem

`task/assign` writes an assignee with no expiry and no lease. `task/claim` mints
a deterministic, expiring lease; `task/release` requires that lease. An assignee
who goes silent therefore parks the task with no automated recovery path, and
`dispatch --to <roster>` (see `docs/designs/dispatch-fanout-assignee-selection.md`)
multiplies the exposure: one silent worker in a 100-worker roster parks exactly
one task, permanently, per dispatch wave.

## 2. Verification of the three claimed constraints

All three hold, and the situation is **worse than the originating memo assumed**.

### 2.1 Any assignee makes a task unready for everyone

`internal/dependency/readiness.go` (`evaluateTaskState`):

```go
if strings.TrimSpace(state.Assignee) != "" {
    evaluation.blocking = append(evaluation.blocking,
        ExclusionReason{Code: ReasonAssigned, State: state.Assignee, Retryable: true})
}
```

Confirmed: a non-empty `assignee` is a blanket readiness exclusion, not an
assignee-relative one. It is marked `Retryable: true`, i.e. recoverable *iff*
something clears the assignee. Nothing on the assign path ever does.

### 2.2 RequireAssignee narrows claimability

`internal/taskfabric/authz.go:1475` (`authorizeFields`):

```go
if authorization.RequireAssignee {
    if issue == nil || ((!authorization.AllowUnassigned || issue.Assignee != "") &&
        issue.Assignee != self && issue.Assignee != caller) {
        return "worker_not_assignee"
    }
}
```

`task/claim` declares `{Role: RoleWorker, RequireAssignee: true, AllowUnassigned:
true, EnforceWorkerIdentity: true}` (`internal/taskfabric/methods.go:406`). So an
*unassigned* task is claimable by any worker, and an *assigned* task is claimable
only by its assignee. Note this constraint binds `RoleWorker` only — write roles
(dispatcher, maintainer, operator, admin) are unconstrained by it.

### 2.3 assign has no lease; release requires one

`internal/taskfabric/methods.go`:

- `task/claim` (:403–:407) — required `task_id`, `base_event_id`; optional
  `claimer`, `lease_seconds`, `dispatch`, …
- `task/release` (:410–:413) — required `task_id`, **`lease_id`**, `base_event_id`
- `task/assign` (:416–:419) — required `task_id`, `assignee`, `base_event_id`;
  optional `repo_addr`, `execution_attempt_id`, `agent_session_id`, `branch`.
  **No lease parameter, no expiry, and `AllowedRoles: allWriteRoles()`.**

### 2.4 The escalation: assign is not even release-*able*, and re-assign fails

Two facts the memo did not have:

**(a) An assign-set assignee is invisible to the claim machinery.** `handleTaskAssign`
(`internal/taskfabric/serve.go:572–601`) mutates `issue.Assignee` directly; under
dual-write that compiles to a plain field register on `"assignee"`
(`internal/taskfabric/operation_compiler.go:161`) — *not* an `OpClaimGrant`. The
release reducer (`internal/materializer/reducers.go:167–184`) rejects with
`"claim release requires an active causal claim"` when there is no causal grant,
and `ClaimCoordinator.PrepareRelease` refuses earlier with
`ConflictError{Reason: "lease_not_current"}` because `resources.ActiveGrant == nil`
(`internal/taskfabric/claim_coordinator.go:266`). So `task/release` can never
clear an assignment made by `task/assign`, whatever lease_id is supplied.

**(b) Re-assigning to a different pubkey also fails.** `handleTaskAssign` calls
`recordDispatch(issue, ev.ID, assignee, "dispatched", …)`
(`internal/taskfabric/gastown.go:380–418`). That appends an `ExecutionAttempt`
with id `attempt:<command event id>` in status `dispatched`, which is non-terminal.
A second `task/assign` with a fresh signed event produces a *new* attempt id, misses
the per-attempt loop, and then trips:

```go
if active := activeExecutionAttempt(issue); active != nil {
    return "", "", fmt.Errorf("execution attempt %s is still active", active.Id)
}
```

Supplying the *old* `execution_attempt_id` fails differently — `attempt.Agent !=
agent` → `"execution attempt … already exists with different dispatch data"`.

**Conclusion.** The memo's stated workaround ("re-issue `task/assign` with a
different pubkey") does not work. The only recovery today is a manual
`task/update` carrying both `assignee` (to a new value) and
`attempt_status` = terminal for the stuck attempt (`internal/taskfabric/methods.go:437`),
available to write roles but denied to `RoleWorker` (`assignee` is in the worker
`DeniedFields` list). That is undocumented, two-field, order-sensitive, and no
automation performs it.

## 3. What Manifest already does with leases

The claim path is a fully-formed lease system; the assign path simply does not use it.

| Concern | Mechanism | Location |
| --- | --- | --- |
| Lease id | `sha256(policyEventID \0 repository \0 taskID \0 worker \0 requestEventID)` — deterministic, derivable by anyone with the projection | `internal/coordination/claims.go:46–65` |
| Duration | `lease_seconds` param, 1–3600, clamped by repository policy `default_lease_seconds` / `max_lease_seconds` | `internal/taskfabric/serve.go:1232–1241`, `internal/protocol/repository_policy.go:53–54` |
| Grant | `OpClaimRequest` → `OpClaimGrant{worker, lease_id, expires_at, request_event_id, frontier}`, causally parented on the request | `internal/taskfabric/claim_coordinator.go:391–430` |
| Projection | grant sets registers `assignee` + `claimed_at`; release nulls both | `internal/materializer/reducers.go:163–184` |
| **Expiry is explicit, never silent** | `CurrentClaimGrant` "reports expiration, not silently folded into state, so the coordinator can prepend an explicit causal release before regranting" (`internal/coordination/claims.go:66–69`) | — |
| **Automated reclaim already exists for claims** | `planClaimOperations` emits an `OpClaimRelease` first whenever `resources.ActiveGrant != nil && !ActiveGrant.ActiveAt(now)`, then grants to the new worker in the same bundle | `internal/taskfabric/claim_coordinator.go:365–374` |
| Third-party release | allowed only for the lease worker or the policy's single epoch authority | `internal/taskfabric/claim_coordinator.go:268–276` |

The headline: **an expired claim self-heals on the next claim attempt.** An
assignment never expires, so it never self-heals. The gap is not "Manifest lacks
reclaim"; it is "assign was built outside the lease substrate that already
implements reclaim."

## 4. Interaction with dispatch --to roster (lf57)

Per `docs/designs/dispatch-fanout-assignee-selection.md:227`, the roster is a
decorative annotation on the plan: `PlanDispatch` computes `roster[i % len(roster)]`
and the *caller* signs one `task/assign` per assignee. Consequences for reclaim:

1. **The original caller must not be on the critical path.** The dispatcher who
   fanned out may be a short-lived CLI invocation. Reclaim authority must derive
   from role/grant state, not from "same pubkey that assigned".
2. **Today's third-party release authority is too narrow.** Release-by-non-worker
   requires `Coordination.EpochAuthority()` to equal the caller — one key per
   repository. Every `RoleDispatcher` needs reclaim capability, or the fleet has a
   single point of recovery.
3. **Reclaim must be idempotent under fan-out.** Two dispatchers scanning for
   stale assignments will race; the winner must be decided by ledger causality
   (as `PrepareClaim` already does via `repositoryLock` + `ActiveGrant` checks),
   not by wall-clock ordering at the callers.

## 5. Interaction with readiness

Two hazards:

- **Late completion after reassignment.** If reclaim only rewrites `assignee`,
  the original assignee's later `task/update`/`task/close` still passes authz
  under any write role, and under `RoleWorker` fails only incidentally (because
  `issue.Assignee` changed). That is a coincidence, not a fence. A lease makes the
  fence explicit: the stale worker's mutation carries a lease id that is no longer
  current → `lease_not_current`, the same refusal the release path already emits.
- **Readiness flapping.** Because `ReasonAssigned` is a blanket exclusion, a task
  moves unready → ready → unready across a reclaim. `Retryable: true` already
  signals this is expected, but the reclaim must be a *single* bundle
  (release + grant, as `planClaimOperations` does) so no observer sees an
  intermediate ready-and-unassigned state that would let a third worker win a
  race the reclaim did not intend.

## 6. NIP-level primitives

Nothing new is needed at the Nostr layer, and reaching for one would be a
regression:

- **Replaceable events are the wrong shape.** Last-write-wins by `created_at`
  would make reclaim a clock race between dispatchers. Manifest's answer is
  already the operation DAG with explicit causal parents
  (`OpClaimGrant.Parents = [requestEventID]`) plus frontier capture — strictly
  stronger, and already deployed.
- **Expiry cannot be a relay concern.** NIP-40 `expiration` tags let relays drop
  events; a lease must remain replayable evidence after it lapses. Manifest's
  `expires_at` inside the signed `ClaimGrantPayload` is correct and validated
  (`ExpiresAt <= node.context.CreatedAt` is rejected).
- The existing signed-op envelope (`SchemaOperationV1`, `DomainTask`,
  `PolicyEventID`) already binds every op to the resolved policy revision, which
  is what makes "reclaim was permitted under policy revision R" auditable.

## 7. Recommendation

**Hybrid of (d) and (a): make `task/assign` mint a real lease through the existing
claim coordinator, with a soft-lock readiness semantic and expiry-driven reclaim.
Do not add a `task/reclaim` op; do not add heartbeats.**

Rejections, briefly:

- **(b) `task/reclaim`.** A second signed answer to a question `task/release`
  already answers. The "refuse if the assignee has recent activity" clause needs
  an activity oracle that does not exist and would be a new source of truth.
- **(c) heartbeats.** Requires every worker to run a timer and every keepalive to
  be a signed, relayed, stored event — high write amplification on the hot path,
  and it still needs a lease to express "the heartbeat lapsed."
- **(a) alone.** Correct on expiry, but leaves `ReasonAssigned` a hard block, so
  a dispatched-but-unstarted task remains invisible to everyone for the whole
  lease window. That is the roster amplification bug in a smaller form.

### The shape

1. **`task/assign` gains an optional `lease_seconds` and mints a soft grant.**
   Route `handleTaskAssign` through `ClaimCoordinator` so the assignment lands as
   `OpClaimRequest` + `OpClaimGrant` with `worker = assignee`, carrying a new
   `soft: true` marker in `ClaimGrantPayload`. The assignment then inherits, for
   free: deterministic lease id, policy-clamped expiry, causal release before
   regrant, and `lease_not_current` refusals for stale writers.
2. **Soft grants do not block readiness.** `evaluateTaskState` stops treating any
   non-empty assignee as blocking; the exclusion becomes assignee-relative — a
   *soft* assignment yields `ReasonAssigned` only for callers other than the
   assignee, and only a *hard* (claim-minted) grant blocks globally. This is the
   two-phase model of option (d), and it is what makes a silent assignee cost the
   fleet at most one lease window rather than forever.
3. **`task/claim` promotes.** A claim by the soft-lease holder upgrades the grant
   in place (the existing `ActiveGrant.Worker == worker` branch at
   `claim_coordinator.go:170–187` already returns `ClaimStatusExisting`; it needs
   to emit a promote-to-hard grant instead when the current grant is soft).
   `recordDispatch`'s existing `dispatched → running` transition is exactly this
   boundary and already works.
4. **Expiry reclaims automatically.** No new operation: the next `task/claim` or
   `task/assign` against a task whose soft grant has lapsed emits the causal
   `OpClaimRelease` and regrants, in one bundle. A silent assignee costs one
   lease window.
5. **Widen non-worker release authority from the epoch authority to
   `RoleDispatcher`+.** Keep it evidence-bound: a non-worker release must name
   the current `lease_id` (already required) and is refused if the grant is hard
   and unexpired. This is what lets a *different* dispatcher recover an lf57
   fan-out.

### Files a follow-up implementation bead would touch

| File | Rough shape |
| --- | --- |
| `internal/taskfabric/methods.go` | `task/assign` optional params gain `lease_seconds`; add `FieldAuthorization` mirroring `task/claim`'s where relevant. |
| `internal/taskfabric/serve.go` (`handleTaskAssign`, ~:572; `prepareClaimPlan`, ~:1205) | Replace the direct `MutateTask` assignee write with an `AssignCommand` through `ClaimCoordinator`; share `lease_seconds` parsing with the claim path. |
| `internal/taskfabric/claim_coordinator.go` | New `PrepareAssign`; `planClaimOperations` gains a `soft bool`; soft→hard promotion branch; widen the release authority check at :268–276. |
| `internal/materializer/payloads.go` / `reducers.go` | `ClaimGrantPayload.Soft bool`; grant reducer records softness alongside `assignee`/`claimed_at`; release reducer unchanged. |
| `internal/dependency/readiness.go` (`evaluateTaskState`, ~:314) + `claims.go` | Assignee exclusion becomes viewer-relative and soft/hard aware; `ExclusionReason` gains the lease expiry in `Detail` so callers can see when it frees up. |
| `internal/taskfabric/gastown.go` (`recordDispatch`, :380) | Treat a lapsed soft grant's `dispatched` attempt as reclaimable — terminate it in the same bundle instead of refusing with "still active". **This is the single change that makes reassignment possible at all.** |
| `internal/protocol/repository_policy.go` | Optional `default_assign_lease_seconds` (defaults to `default_lease_seconds`); assignment windows are legitimately longer than claim windows. |
| `sdk/go/manifest/contract_gen.go`, `cmd/manifest/dispatch_cli.go` | Regenerated contract; `dispatch --to` passes a lease window. |
| Tests | `claim_recovery_test.go` (assign-expiry reclaim), `authz_matrix_test.go` (dispatcher release authority), `readiness` vectors for soft vs hard, and a fan-out test: 100-roster dispatch, one silent assignee, task ready again after the window. |

**Sequencing note.** Step 6 in the table (the `recordDispatch` fix) is independently
shippable and independently valuable: without it, *no* reassignment works today,
whatever the lease design. It should be its own bead, ahead of the lease work.

## 8. Adjacent defects noticed

1. **`recordDispatch` bricks reassignment (P1-ish).** As above — a second
   `task/assign` to any task is refused while the first attempt is non-terminal.
   `internal/taskfabric/gastown.go:409–414`. There is no operation that terminates
   a `dispatched` attempt other than a hand-written `task/update
   --attempt-status=…`.
2. **`task/release`'s `lease_id` is not a secret.** `DeterministicLeaseID`
   (`internal/coordination/claims.go:48`) is a hash of five values all present in
   the public projection and event stream. Any observer can compute a live lease
   id. The authority check at `claim_coordinator.go:268` is what actually protects
   the lease — the lease id is an identifier, not a capability. Worth stating
   explicitly in the contract doc so nobody later "optimises" the authority check
   away on the grounds that holding the lease id proves something.
3. **Non-worker release authority is a single key.** `EpochAuthority()` is the
   only non-worker who may release. A repository whose epoch authority key is
   lost has no recovery path for *any* stuck claim. (Same root cause as this bead,
   for the claim path.)
4. **`ReasonAssigned` carries no expiry information.** `ExclusionReason{Code:
   ReasonAssigned, State: state.Assignee}` leaves `Detail` empty, so a caller who
   sees the exclusion cannot tell whether it will ever clear. Populating `Detail`
   with the lease expiry is nearly free and makes readiness output self-explaining.
5. **Assignment is not epoch/attempt-symmetric with claim.** `handleTaskAssign`
   records an execution attempt but no `claimed_at`; `handleClaim` records
   `claimed_at` but rides on top of the assignment's attempt. Two half-states for
   one concept.
6. **`AllowedRoles: allWriteRoles()` on `task/assign` with no field
   authorization** means a `RoleTriager` can assign work to any pubkey and, given
   defect 1, permanently park the task. Assignment is a stronger capability than
   its role list suggests.

## 9. Surprises

- **The memo's own workaround does not work.** "Re-issue `task/assign` with a
  different pubkey" is refused by `recordDispatch`. The bead is more severe than
  filed: today the parked task has *no* API-level recovery, only a two-field
  `task/update` incantation.
- **The lease machinery already implements automated reclaim** — expired-grant
  release-then-regrant in one causal bundle
  (`claim_coordinator.go:365–374`). Nothing needs inventing; the assign path just
  never entered the substrate. That converts this from a protocol design question
  into a plumbing question, and it is why option (d)-with-(a) wins on "what does
  Manifest already promise".
- **Expiry is deliberately never silently folded into state** — the comment at
  `internal/coordination/claims.go:66–69` says so outright. Any reclaim design
  that computes "assignee is stale, therefore treat as unassigned" at read time
  contradicts a documented invariant. Reclaim must be a written, signed, causal
  release.
- **The lease id is publicly computable**, which quietly makes `task/release`'s
  `lease_id` requirement a *freshness* check (is this the current lease?) rather
  than an authorisation check. Correct as implemented, easy to misread.
- **`ReasonAssigned` is marked `Retryable: true`** — the readiness engine already
  believes assignment is a transient condition. The rest of the system does not
  make it one.
