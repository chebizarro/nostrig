# Compatibility-revision CAS contract

Status: design decision recorded for `nostrig-py4i`. Documents behaviour that
already exists; no runtime change accompanies it.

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

## Known gap: V3-native writers citing a compatibility base

The contract above is sound for the V2/V3 boundary it was designed for. It does
**not** protect a V3-native writer that mutates V3-only state.

`internal/cliapp` cites the compatibility revision as its base for every
mutation, including mutations that carry a `TaskProtocolDelta` touching V3-only
fields. Because the compatibility revision is blind to those fields by design,
and because `base_event_id` is the only concurrency token a task mutation
carries, the following sequence loses a write with no conflict reported:

1. Clients A and B both read task T at compatibility revision `R`.
2. A sets `design` (a V3-only field). The checkpoint and kind-30900 event IDs
   move; the compatibility revision stays `R`.
3. B, still holding `R`, sets `design`. `checkTaskBase` admits the mutation,
   because `R` still equals the recomputed compatibility revision.
4. B's scalar set causally descends from A's and overwrites it. Neither operator
   sees a conflict, and no `Conflicts` entry is produced.

The equivalent sequence on a V2-visible field (say `title`) is refused at step 3
with `stale_revision`. V3-only fields therefore have strictly weaker concurrency
protection than V2 fields, through the same CLI, with no signal to either
operator.

This is not a defect in the compatibility revision — widening it would break the
V2 contract for no benefit, per the reasoning above. It is a missing second
token. The coordinator already computes what is needed: `MutationBundle` carries
`ExpectedFrontier` and `ExpectedSnapshotDigest`, and the dependency validator
already consumes a frontier digest, though today it derives that digest from the
coordinator's own current state rather than from the caller, so it is a
snapshot-consistency check and not a compare-and-set.

The proposed remedy is an **optional strict-V3 base**: an additional
`expected_frontier_digest` mutation parameter that a V3-aware client may send
alongside `base_event_id`, checked against the current checkpoint frontier digest
when present and ignored when absent. Absent the parameter, behaviour is exactly
what it is today, so no existing client changes. A client that edits V3-only
state — the CLI, and any agent driving `--add-edge`, `design`, estimates, or
cycle membership — would send it and get the same fail-closed guarantee V2 field
writes already enjoy.

Until that exists, V3-only fields should be understood as last-writer-wins.
