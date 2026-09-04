# Cycles rollout (frozen)

This is the operational half of `nostrig-zx0`. The normative contract is
[`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md)
§5.3; this document covers activation, readiness, rollback, and what is
deliberately not here yet.

**All three items have landed.** `manifest.cycle.v1` and the scalar `cycle_id`
membership convention are frozen: a field may not be added, removed, or given a
second meaning without a new schema name.

## What landed

| Surface | State |
|---|---|
| `manifest.cycle.v1` entity (create/update/close/rollover-successor/rollover-close actions) | Frozen |
| Scalar task-side `cycle_id` membership convention | Frozen (contract); no mutation surface yet |
| Caller-signed CAS publication for `cycle/create` and `cycle/update` | Landed |
| Registry methods `cycle/create`, `cycle/update`, `cycle/list` | Landed |
| `manifest cycle validate|create|update|list` | Landed |
| Cycle entity discovery at the repository **and** team anchors | Landed |
| `DecideCycle` signed-grant authorization, wired into sync and daemon | Landed |
| Migration 13 (`cycle_revisions`, `cycle_projections`) | Landed, additive, no backfill |
| Two-stage fold: per-identity lineage, then per-scope sequence chain | Landed |
| `cycle get` / `cycle list` / `cycle scope` offline reads over the local index | Landed |
| Revision lookup by exact event ID, and `CurrentForScope` | Landed |
| Scalar `cycle_id` task membership, `cycle add-task` / `remove-task` | Landed |
| `cycle close` with signed velocity source facts, service-verified | Landed |
| `cycle rollover` as one durable, resumable mutation group | Landed |
| Auto-assignment on entering `started` | Landed |
| bd shim exposure | **None.** Beads has no cycle vocabulary; see [`bd-compatibility-contract.md`](bd-compatibility-contract.md) |

## Verification is workspace-independent

`close_snapshot.evidence_generation` is provenance, not evidence. It is carried
so a reader can say which local projection produced a velocity record; it is
excluded from `facts_digest` and no verifier compares it.

This was corrected after the Phase 2 team acceptance walk (`nostrig-jfn`) found
the implementation had put the generation inside the digest and compared it
directly, in both `VerifyCloseFacts` and the whole-payload comparison in
`VerifyRolloverPlan`. Because a generation identifier ends in the nanosecond its
rebuild started, a coordinator's name never equals a caller's, so every
caller-signed `cycle/close` and `cycle/rollover` was refused by every
coordinator that did not share the caller's workspace. The landed tests did not
catch it because one workspace played both the caller and the verifier.

The digest is unchanged in shape and the schema is unchanged in fields, so no
new schema name is required: the normative definition in
[`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md)
§5.3.3 never included the generation, and this is the implementation being
brought into conformance with it. The digest *value* for a given set of facts
does change. Any close snapshot signed before the correction carries a digest
computed over the old pre-image and will not re-verify; because no such
snapshot could ever have been accepted by a coordinator, the affected
population is limited to closes published by a workspace that was also its own
verifier.

## Wire compatibility

The contract is additive. Before this work `EntityCycle` was reserved
vocabulary: the namespace and the topic existed, `TaskStateV3.CycleID` was
already a scalar folded by the materializer and indexed as the `cycle` tag, but
no typed schema existed, so a kind-30910 cycle entity passed structural
validation without any payload rule at all.

Two consequences worth stating plainly:

- **Validation tightened.** A previously-accepted generic cycle entity whose
  data is not a canonical `manifest.cycle.v1` payload is now rejected at
  validation. Nothing is reinterpreted, because nothing ever projected these
  entities; a rebuild simply records them as rejected evidence instead of
  accepting them as untyped.
- **Nothing else changed.** The task materializer, the V2 projection, the task
  operation envelope, the publisher, the journal, the outbox, the workflow
  resolver, and the project services are untouched. No task, checkpoint, or bd
  corpus is rewritten in either direction.

## Activation

Cycles need no feature flag. They activate when three things are true:

1. **The index is at schema 13.** `manifest sync` and `manifest daemon` migrate
   on open; `bd setup --json` reports `index_schema_version`.
2. **A rebuild has run.** Migration 13 creates empty disposable tables and
   performs no backfill, so a workspace that migrated without rebuilding has the
   schema and no cycle rows. `manifest sync` rebuilds as part of its refresh.
3. **The authorizer can resolve grants.** `localindex.NewIndexedPolicyAuthorizer`
   attaches the effective-permission resolver `DecideCycle` asks. Without it,
   only the repository owner's cycles are admitted and every other signer's stay
   unresolved forever.

A workspace missing any of the three does not misreport: reads answer
`unresolved`/`incomplete` and exit 7, which is the same fail-closed posture
every other evidence-qualified read uses. `cycle list` and `cycle get` refuse
with "cycle projection is unavailable" when no reader is attached at all,
because "this repository plans no cycles" and "this deployment does not index
cycles" are different answers and an empty list would have merged them.

## Readiness checks

```bash
manifest sync --json | jq '{schema: .index_schema_version, coverage: .coverage.state}'
manifest cycle list --json | jq '[.cycles[] | {coordinate, sequence, phase, completeness, chain_reason}]'
manifest cycle list --json --phase current | jq '.cycles | length'
```

`chain_reason` is the single most useful signal. It is empty only when the
scope's sequence chain has settled; `cycle_predecessor_unresolved` means a cycle
is missing and syncing may help, while `cycle_sequence_conflict` and
`cycle_sequence_gap` mean two signed statements disagree and syncing will not.

## Rollback

**Migration 13 has no down migration, and does not need one.** Both tables are
disposable projections of retained signed events; nothing in them is authority.
Rollback is operational:

1. Stop writers (`manifest daemon`, any `manifest sync` loop).
2. Restore a schema-12 backup of the index, or delete the index entirely.
3. Run the previous binary.
4. Rebuild from retained events and relays.

Cycle events remain on relays throughout. An older binary does not project them
— it has no typed decoder — so they are retained as unresolved evidence and
re-projected when a newer binary returns. No task, checkpoint, project, or V2
data is rewritten in either direction. Rollback is forward-only in the sense
that matters: nothing is lost, but a schema-12 binary refuses a schema-13 index
rather than ignoring the tables it does not know.

Before publishing, `manifest cycle validate cycle.json --json` proves a document
canonicalizes and produces the coordinate every task will name without
committing a signature to it, and `manifest cycle create cycle.json --dry-run
--json` prints the exact signed bytes a service would republish, including the
`kind`, `t`, `d`, and `a` tags a relay-direct client queries the cycle by.

## Known behaviour worth stating

- **Root collisions.** Two authors can claim one logical identity
  `(scope, id)`. Resolution is deterministic — lowest coordinate wins — and the
  losing root and its lineage are retained and marked `cycle_identity_conflict`
  rather than discarded.
- **Closing is terminal.** A closed cycle accepts no further revision. Only a
  byte-identical resubmission of the closing revision is accepted, so a retried
  command is idempotent rather than a conflict.
- **The sequence is not the identity.** Tasks name the cycle coordinate. A cycle
  numbered 7 by one reader and 8 by another is a reported conflict, not a
  renumbering.
- **Capacity and scope targets are not admission limits.** A cycle over its
  target is reported as over target; the eleventh task is not refused.
- **Cycle dates are local dates in a signed IANA zone**, not instants. A team
  that starts on Monday starts on its own Monday, and `Local` is refused because
  it names the reader's machine rather than a place.
- **Zone spellings are compared as strings.** `America/Los_Angeles` and its
  legacy link `US/Pacific` are the same place and different values, so a scope's
  chain must use one spelling. A chain that changes spelling is refused rather
  than silently reconciled, which is the fail-closed direction.
- **Embedded tzdata is a property of the binary.** Two binaries built against
  different tzdata releases can derive different local dates at the same instant
  after a zone-rule change. Embedding removes the host as a variable; it does not
  remove time itself as one. Cycles that straddle an announced rule change should
  be scheduled after upgrading, and a rebuild after a toolchain bump is the point
  at which any disagreement would surface.
- **A cycle with more than 1,000 eligible tasks cannot be closed** in this
  contract revision, and neither can one whose close snapshot exceeds the
  kind-30910 data limit. Close fails closed rather than publishing a partial
  velocity record; nothing is corrupted and the cycle stays open. A chunked,
  content-addressed snapshot under a new schema name is the named extension
  point. Item 2 must surface this as a distinct, actionable refusal rather than
  a generic size error.

## Projection behaviour worth stating

- **A cycle has two independent ways of being unsettled**, and they are reported
  apart. `completeness`/`reason` cover the cycle's own revision lineage;
  `chain_reason` covers its place in the scope's sequence chain. A cycle can be
  a well-formed successor of its own previous revision and still sit behind a
  gap in its numbering, and an operator told only "incomplete" could not act on
  either.
- **The fold's unit is the scope, not the cycle.** Admitting cycle 7 requires
  reading cycle 6, which is a different coordinate. One arrival can therefore
  release or invalidate every cycle numbered after it, and the projection writes
  all of them.
- **A conflict propagates forward.** A cycle whose predecessor is contested or
  unresolved is not settled either, however well-formed its own pin is.
- **A sequence pin resolves against the exact revision its author read**, not
  the predecessor's current one. That works because a cycle's schedule, zone,
  cooldown, and sequence are immutable across its own revisions, so any retained
  revision answers the adjacency question identically.
- **`CurrentForScope` fails closed on an unsettled scope.** "There is no current
  cycle" and "the current cycle has not reached this workspace" are answers a
  caller about to assign work must not confuse.
- **`--at` changes what a reader is told about today, never canonical state.**
  It is a read parameter because a phase is a function of the clock.

## Membership, close, and rollover behaviour worth stating

- **Membership is one scalar write.** Moving a task between cycles is a single
  signed `field/set`, not a removal and an addition, so a task is never in two
  cycles — not even for the instant between two operations. That is the whole
  reason `cycle_id` is a scalar while `project_ids` is a set.
- **A membership operation names its cycle in `targets`.** Without it the
  protocol refuses the operation, and a departure would not be discoverable by
  the cycle it left.
- **A close is verified, not trusted.** The caller derives the velocity facts
  from its own index and signs them; the service re-derives them and refuses
  anything it does not compute identically. The facts digest is recomputed over
  the submitted numbers before it is compared, so inflated aggregates carrying
  an honest digest are refused.
- **Unproven coverage refuses before signing.** A close is terminal: a figure
  signed over partial evidence could never be corrected, so a paged-out member
  list or an unsettled task aborts the close rather than shrinking the
  denominator.
- **Rollover atomicity is preparation atomicity.** The group is decided against
  one complete generation and journaled whole; publication itself is not atomic
  because no relay offers that. A retry of the same command resumes the
  byte-identical children. A task that leaves the cycle after preparation makes
  the group incomplete and needs a new command rather than a regenerated plan.
- **Auto-assignment aborts rather than skipping quietly.** An enabled rule that
  silently did nothing because evidence had not settled would leave the task
  outside its cycle with nothing downstream to notice.

## Known limitation, and the extension that answers it

**Close aggregates are measured at the close cutoff, not at the cycle's start.**
Membership is the task's own mutable scalar, so `initial_scope` in a signed
`manifest.cycle.v1` close snapshot is every member the cycle held when it closed
rather than every member it held on day one. A task moved out mid-cycle is
absent from that record. The figures are still reproducible — every fact pins
the frontier it was read at — and that measurement is frozen: §5.3.3 promises
readers one cutoff, so nothing in a close snapshot changed.

**`manifest.cycle-start-scope.v1` is the extension point §5.3.3 named, and it
has landed.** It is a schema of its own, travelling beside a close rather than
inside it, so a workspace that ignores it gets exactly the close it always got.

- **The candidate set comes from the cycle's own operations.** The protocol
  requires every membership operation — including a departure — to name its
  cycle in `targets`, and that requirement exists for precisely this: without it
  a task that left would be invisible to the cycle it left. The index answers
  "which tasks ever named this cycle" by the operation selector it already
  records, so the cost is proportional to a cycle's membership churn rather than
  to the repository's whole corpus.
- **The answer comes from replay, not from the operations.** An operation naming
  the cycle proves a task touched it, not that it was a member on day one: a
  later write may have moved it and a concurrent one may have lost. Each
  candidate is re-derived from its own retained operations through the same
  materializer the live projection uses, applying only what was signed at or
  before the start instant. One rule decides both readings, so a start-instant
  figure and a close-cutoff figure can differ by *when* they were measured and
  never by *how*.
- **The start instant is midnight in the cycle's own zone.** A cycle boundary is
  a working day, not a moment, so a replay stops where the cycle actually began.
- **Start-instant state, not today's state.** A task re-estimated after the
  cycle began contributes the points it carried on day one. That is what makes
  the reading stable: re-running it after further mutation returns the same
  digest.
- **`departed_scope` is the number the narrowing hid.** It is the work committed
  at the start and moved out before the close — the denominator shrinkage a
  cutoff reading cannot show.
- **Partial evidence refuses.** A candidate whose replay cannot produce a state
  at the start instant aborts the reading, exactly as unsettled evidence aborts
  a close.

Not yet wired: publication. `PlanClose` derives the record beside the close plan
when the evidence source can replay, and `VerifyStartScopeFacts` proves a
submitted one against locally derived evidence, but no command signs or ships it
yet, and §5.3.3 of the protocol document still describes the extension as
unlanded. Both are follow-ups.

## Deferred to other beads

Saved views (`nostrig-r2y`), notifications (`nostrig-8pq`), web UI
(`nostrig-820`), velocity charts and analytics (Phase 3 — this workstream
produces the source data only), and any bd-facing cycle surface (there is none
by design).
