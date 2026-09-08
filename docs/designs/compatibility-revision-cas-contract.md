# Compatibility-revision CAS contract

Status: design decision recorded for `nostrig-py4i`. The gap it identified for
V3-native writers was closed by `nostrig-gsg6`; the strict-V3 base described at
the end of this document is implemented.

## The two base vocabularies

A task mutation carries exactly one concurrency token, `base_event_id`.
`taskfabric.checkTaskBase` accepts it in either of two vocabularies that name the
same state:

- the **canonical V2 event ID** — the kind-30900 compatibility event a legacy
  client observed directly; and
- the **V2 compatibility revision** — `materializer.V2CompatibilityRevision`, a
  SHA-256 over the normalised V2 projection of the task, published in every
  kind-30911 checkpoint and recomputed by the coordinator from its authoritative
  V2 document.

Both are recomputed server-side from current state, so neither is trusted input.
The second exists because an index-backed or V3-native client never observes the
kind-30900 event ID at all; refusing it would refuse every mutation from a client
whose only view of a task is the V3 projection. `internal/cliapp` accordingly
prefers the compatibility revision as the base for every mutation it sends
(`internal/cliapp/revision.go`).

## Invariant

**The compatibility revision is insensitive to V3-only state, and a mutation
expressed in V2 vocabulary cannot write V3-only state.**

These are two halves of one contract, and neither is safe alone.

*Half one — insensitivity.* Adding a V3-only dependency edge, a template, a
design body, an estimate, a cycle, or any other field the V2 projection omits
MUST leave the compatibility revision unchanged. This is what the revision is
*for*: V3 clients extend the model without invalidating the base a V2 client is
holding. `internal/taskfabric/relay.go` enforces it explicitly for dependency
operations, pinning `desired.Updated` to the current value so a V3-only edge
change cannot move `updated_at` and thereby move the revision through the back
door.

*Half two — write confinement.* `CompileTaskMutation` translates a V2 desired
document into V3 operations, and its scalar table contains only V2-representable
fields plus metadata. No V3-only field is reachable from a V2 document, so a
caller whose entire vocabulary is V2 can never write a field the compatibility
revision cannot see. V3-only fields are writable only through an explicit
`TaskProtocolDelta`.

## Why this is the right choice

The compatibility revision is *named* for the property it has: it identifies the
V2-visible state of a task, not the task. A revision that moved on V3-only
changes would not be a compatibility revision, it would be a checkpoint digest
under a misleading name, and it would produce a strictly worse system:

- Every V3-only extension — a `tracks` edge, an estimate, a cycle assignment —
  would invalidate every outstanding V2 base. Two clients editing a task
  concurrently would see the second refused for a change that touched nothing
  the second client can even represent. The refusal would be unexplainable in V2
  terms, because the field that caused it has no V2 name.
- Because V3-only fields are, by construction, exactly the fields a V2 mutation
  cannot write, that refusal would protect nothing. It would be a pure false
  conflict.

The asymmetry against the event-ID vocabulary is therefore deliberate and in the
correct direction. The event-ID base is *stricter than necessary*: any republished
kind-30900 event moves it, including one whose V2 content is unchanged. The
compatibility revision is exact — it moves precisely when V2-visible state moves.

## What breaks if this is not maintained

The dangerous direction is breaking **half two** while keeping half one. If a
V3-only field is ever added to the `CompileTaskMutation` scalar table — or if any
path is added that reconstructs V3 state wholesale from a V2 document rather than
compiling a field-level delta against authoritative current state — then two
callers holding the same compatibility base could both write that field and the
later write would silently discard the earlier one. There would be no conflict
record: mutations are applied with `parents = fold.Frontier()`, so the second
operation causally descends from the first and wins cleanly as a last-writer-wins
register rather than surfacing in `Conflicts`.

Breaking half one is merely expensive: it reintroduces the false conflicts
described above.

Both halves are pinned by rule tests:

| Half | Test |
| --- | --- |
| Insensitivity | `materializer.TestV2CompatibilityRevisionIgnoresV3OnlyState` |
| Insensitivity is not vacuous | `materializer.TestV2CompatibilityRevisionTracksV2State` |
| Write confinement | `taskfabric.TestCompileTaskMutationNeverWritesV3OnlyFields` |

The first test carries the closed enumeration of V3-only state. A new
`TaskStateV3` field that the V2 projection ignores belongs in that list.

## The strict-V3 base (closed gap: V3-native writers citing a compatibility base)

The contract above is sound for the V2/V3 boundary it was designed for. On its
own it did **not** protect a V3-native writer that mutates V3-only state.

`internal/cliapp` cites the compatibility revision as its base for every
mutation, including mutations that carry a `TaskProtocolDelta` touching V3-only
fields. Because the compatibility revision is blind to those fields by design,
and because `base_event_id` was until `nostrig-gsg6` the only concurrency token
a task mutation carried, the following sequence lost a write with no conflict
reported:

1. Clients A and B both read task T at compatibility revision `R`.
2. A sets `design` (a V3-only field). The checkpoint and kind-30900 event IDs
   move; the compatibility revision stays `R`.
3. B, still holding `R`, sets `design`. `checkTaskBase` admits the mutation,
   because `R` still equals the recomputed compatibility revision.
4. B's scalar set causally descends from A's and overwrites it. Neither operator
   sees a conflict, and no `Conflicts` entry is produced.

The equivalent sequence on a V2-visible field (say `title`) is refused at step 3
with `stale_revision`. V3-only fields therefore had strictly weaker concurrency
protection than V2 fields, through the same CLI, with no signal to either
operator.

This was never a defect in the compatibility revision -- widening it would break
the V2 contract for no benefit, per the reasoning above. It was a missing second
token.

### What the existing machinery was, and was not

The original note pointed at `MutationBundle.ExpectedFrontier` and
`ExpectedSnapshotDigest` as the machinery to reuse. That reading needs one
correction, because it matters for where the check belongs.

Those two fields are **coordinator-derived outputs**, not caller-supplied CAS
tokens. `finalizeMutationBundle` sets them from the checkpoint the coordinator
has just computed, and the dual-write executor compares them against durable
state at commit to detect drift between prepare and commit. They are an
internal prepare/commit guard, and treating them as a caller's base would have
been a category error.

The reusable precedent is elsewhere, and it is real: `expected_frontier_digest`
already exists as an optional caller-supplied parameter on the triage,
retention, conversation, compaction, and project-health methods, checked in
`dependency.ValidateMutation`, `RetentionMutationRequest`, and
`ProjectHealthRequest`. The task path was the exception -- `relay.go` derived
its `expectedFrontierDigest` from its own restored fold, making it a
snapshot-consistency check rather than a compare-and-set. `nostrig-gsg6`
extended the established caller-supplied convention to `task/update` rather
than repurposing the bundle fields.

### The contract

The remedy is an **optional strict-V3 base**: an `expected_frontier_digest`
parameter a V3-aware client sends alongside `base_event_id`, checked against the
current checkpoint frontier digest when present and ignored when absent. Absent
the parameter, behaviour is exactly what it was, so no existing client changes.

Unlike the compatibility revision, the frontier digest moves on *every*
operation. That is precisely what makes it able to refuse the sequence above,
and it is also why it is opt-in: it will refuse a V3-only write that races an
unrelated V2 edit or comment. That refusal is honest -- the caller asked to be
fail-closed -- but it is stricter than the compatibility revision, so it is the
caller's decision to make and not the coordinator's.

The check is a plain compare-and-set on a token the caller chose to send. It is
deliberately **not** conditional on whether the mutation writes a V3-only field:
making it conditional would move the decision to protect a write onto the
coordinator's side of a classification the caller is better placed to make, and
would silently drop protection whenever the two disagreed.

### Where it is enforced

In `RelayLedger.prepareTaskMutationLocked`, at the point where the coordinator
has already restored its own fold and holds the current frontier digest. That
location is load-bearing:

- it is inside the task's `relayMutationLock`, so the digest cannot move between
  the check and the plan that depends on it;
- it is ahead of every signature, so a refusal publishes nothing; and
- it inherits the existing prepare-to-commit guard. The bundle's
  `ExpectedFrontier`/`ExpectedSnapshotDigest` are still checked at commit, so
  the strict-V3 base does not introduce a new window between planning and
  publication -- it is protected by the same one `base_event_id` already relies
  on.

A task with no checkpoint has no frontier to cite, and a caller that cites one
anyway is refused rather than admitted: dropping the only protection the caller
asked for would be the same silent failure this token exists to remove.

### The offline queue

A stricter token interacts with the offline queue in a way that has to be
handled explicitly, and is the one new failure mode this change introduces.

A queued V3-only write signs the frontier digest as it stood when the operator
created the entry. Once that entry has conflicted, the digest is stale by
definition. A rebase replaces `base_event_id` and re-signs; if it also re-signed
the inherited digest, the replacement entry would be refused `stale_frontier` on
every flush, forever, with no operator action able to drain it. Failing closed
is correct; failing closed with no exit is not.

`RebaseQueuedMutation` therefore never inherits the token. It takes the current
digest via `--expected-frontier-digest`, or drops it. Dropping it returns that
entry to `base_event_id` alone -- last-writer-wins for V3-only fields -- which
is a genuine loss of protection, so it is an explicit operator choice rather
than a silent default.

### Who sends it

`cliapp.WritesV3OnlyFields` decides whether a mutation reaches state the
compatibility revision cannot see. It consults two closed tables:
`v3OnlyTaskUpdateParams` for `task/update` parameter names, and
`v3OnlyLifecycleOperations` for lifecycle methods, which name no field at all --
`bd pin` sends no parameter beyond its base and still writes `pinned`.

`bd update` sends the token when its fields require it; `bd dep add` and
`bd dep remove` always send it, because a dependency edge is V3-only by shape --
`relay.go` pins `updated_at` across edge changes precisely so they cannot move
the compatibility revision.

Both tables fail open: a name in either that is not a real parameter or
operation would silently reclassify as V2-only and quietly restore the defect.
`cliapp.TestV3OnlyTaskUpdateParamsMatchesProtocolDelta` and
`cliapp.TestV3OnlyLifecycleOperationsAreDeclaredAndReachable` check every entry
against the published method manifest for that reason.

### The lifecycle methods (closed gap, nostrig-675u)

Lifecycle methods write V3-only state through their own methods rather than
through `task/update`, so `task/update`'s protection did not reach them. Which
of them are actually exposed was settled by walking each one through the real
preparation path and comparing the compatibility revision across the write,
rather than by reading the field tables:

| Method | Compatibility revision moves? | Protected |
| --- | --- | --- |
| `task/pin`, `task/unpin` | no -- `pinned` is V3-only and nothing else is written | yes |
| `task/hook`, `task/unhook` | no -- `hooked`, same shape | yes |
| `task/defer` | **only on the first defer** | yes |
| `task/archive`, `task/unarchive` | no -- `archived_at` is V3-only | yes |
| `task/delete`, `task/restore` | no -- `deleted_at`/`recover_until` are V3-only | yes |
| `task/duplicate` | no -- `duplicate_of` is V3-only, status unchanged | yes |
| `task/undefer`, `task/reopen` | yes -- moves the projected status | not needed |
| `task/duplicate-merge`, `task/purge` | yes -- also closes the task | not needed |

`defer_until` is the sharpest case in the whole contract, and it is sharper than
it first looks. Deferring a task that is *not* already deferred also moves it to
the `deferred` status, which the V2 projection carries -- so `base_event_id`
moves with it and refuses the concurrent writer correctly. It is the **re-defer**
-- moving the deadline on an already-deferred task -- that writes nothing V2 can
see. And unlike `pinned` or `hooked`, which are idempotent flags whose concurrent
writers settle on the same value, "defer to Monday" and "defer to Friday" are
different facts. Last-writer-wins does not reconcile them; it destroys one.
`taskfabric.TestConcurrentRedeferLosesADeadlineWithoutTheStrictBase` walks that
exact sequence.

The methods that already move the projected status are deliberately left alone.
Each of them writes V3-only state too, but never *only* V3-only state, so
`base_event_id` already refuses their concurrent writer. Making them cite the
strict-V3 base would add no protection and would refuse writes they currently
admit correctly -- the false-conflict outcome the compatibility revision exists
to avoid. `cliapp.TestLifecycleOperationsThatMoveTheStatusAreNotClassifiedV3Only`
pins that exclusion so it stays a decision rather than an oversight.

### The browser (closed gap, nostrig-wlp5)

`web/src/domain/mutation/registry.ts` cites the compatibility revision as its
base for the same structural reason the CLI does -- a relay-only browser never
observes the kind-30900 event ID -- and its `task/update` surface includes
`design` and `workflow_state_id`, both V3-only. It therefore had the same defect
on the same method.

The browser did not need new frontier tracking to close it. `TaskProjection`
already carries `evidence.frontierDigest`, maintained in lockstep with
`compatibilityRevision` by both projection paths -- taken from the signed
checkpoint when the projection is checkpoint-only, and recomputed from the
observed frontier when operations have been folded on top. `baseRevision` and
`frontierDigest` read the same record, so the pair the client sends describes
one observed state rather than two.

Three things had to change, and only the first is the defect the bead names:

1. `MutationService.submitWith` now cites the strict-V3 base when
   `writesV3OnlyFields` says the write lands in V3-only state -- the same
   condition, on the same token, as the CLI.
2. `rebase` drops the token rather than carrying it forward. It is recomputed
   from the current projection, exactly as `base_event_id` already is. The CLI
   makes this an explicit operator flag instead, because it has no local
   projection to recompute from.
3. `QUEUE_ROUTING_PARAMETERS` gained `expected_frontier_digest`, matching Go's
   `queueRoutingParameters`. This was a **live divergence**, not a consequence:
   Go had classified the token as routing since `nostrig-gsg6` and TypeScript
   had not, so a queued V3-only write from the browser would have been refused
   offline as though the caller had asked to update an unqueueable field. No
   probe covered it, so nothing caught it. The certified corpus now carries two
   -- one for the token travelling with a real field, one asserting the token
   alone is still not a change -- and the TypeScript certification reproduces
   Go's verdict for both.

### Residual gaps

*`task/supersede`.* Surfaced while enumerating the lifecycle methods, and it is
not merely unwired -- it is a different shape. `superseded_by` is V3-only, so the
defect applies, but `task/supersede` links two tasks and already carries two
bases (`base_event_id` and `replacement_base_event_id`) through the grouped
dual-write path. One frontier digest cannot express two frontiers. Protecting it
needs a second token (`replacement_expected_frontier_digest`) and a coordinator
check against the replacement task's frontier, which is genuinely new machinery
rather than an application of this convention. It is deliberately excluded from
`v3OnlyLifecycleOperations` rather than half-protected, because sending one
digest would protect the primary task and silently leave the replacement
exposed -- a check that looks like coverage and is not.

Every half of the fix is pinned by rule tests:

| Property | Test |
| --- | --- |
| A stale strict-V3 base is refused | `taskfabric.TestV3OnlyWriteRefusesAStaleFrontierBase` |
| Omitting it preserves V2 behaviour | `taskfabric.TestV3OnlyWriteWithoutAFrontierBaseIsStillAdmitted` |
| The check is unconditional, not field-selective | `taskfabric.TestFrontierBaseIsCheckedIndependentlyOfTheFieldsWritten` |
| The V3-only parameter table cannot fail open | `cliapp.TestV3OnlyTaskUpdateParamsMatchesProtocolDelta` |
| Classification is not vacuous | `cliapp.TestWritesV3OnlyFieldsIgnoresV2VisibleWrites` |
| A rebase never inherits a stale digest | `cliapp.TestRebaseNeverInheritsAStaleFrontierDigest` |
| Omitting it on rebase drops it rather than keeping it | `cliapp.TestRebaseWithoutAFrontierDigestDropsIt` |
| A concurrent re-defer cannot destroy a deadline | `taskfabric.TestConcurrentRedeferLosesADeadlineWithoutTheStrictBase` |
| ...and without the token it still can, unchanged | `taskfabric.TestConcurrentRedeferWithoutTheStrictBaseStillLosesTheDeadline` |
| Every protected lifecycle method refuses a stale frontier | `taskfabric.TestLifecycleV3OnlyWritesRefuseAStaleFrontier` |
| ...and still admits a caller that omits it | `taskfabric.TestLifecycleV3OnlyWritesWithoutAStrictBaseAreStillAdmitted` |
| The lifecycle table cannot fail open, and the methods declare the param | `cliapp.TestV3OnlyLifecycleOperationsAreDeclaredAndReachable` |
| Status-moving lifecycle methods are excluded on purpose | `cliapp.TestLifecycleOperationsThatMoveTheStatusAreNotClassifiedV3Only` |
| `bd` actually sends the token on the protected commands | `main.TestLifecycleCommandsSendTheStrictV3Base` |
| ...and does not send it on the ones that do not need it | `main.TestLifecycleCommandsThatMoveTheStatusDoNotSendTheStrictV3Base` |
| The browser cites the frontier it observed for a V3-only write | `web service.test.ts` "cites the frontier digest..." |
| ...and leaves a V2-visible write alone | `web service.test.ts` "leaves a purely V2-visible write..." |
| Two concurrent browser V3-only writes: the second is refused | `web service.test.ts` "refuses the second of two concurrent V3-only writes..." |
| A browser rebase never re-signs a stale digest | `web service.test.ts` "drops an inherited digest even when nothing recomputes it" |
| Go and TypeScript agree the token is routing, not content | `web registry.test.ts` queue-verdict certification |
| The browser's V3-only table cannot fail open | `web registry.test.ts` "names only V3-only parameters..." |
