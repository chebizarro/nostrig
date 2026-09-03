# Cycles rollout (in progress)

This is the operational half of `nostrig-zx0`. The normative contract is
[`../protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md)
§5.3; this document covers activation, readiness, rollback, and what is
deliberately not here yet.

**This document describes item 1 of three.** The wire contract and the
caller-signed publication surface have landed. Cycles are *not* yet projected,
so no deployment can read them back and no cycle-dependent decision can be made.
Everything under "Not landed yet" is outstanding by design, not by omission.

## What landed

| Surface | State |
|---|---|
| `manifest.cycle.v1` entity (create/update/close/rollover-successor/rollover-close actions) | Frozen |
| Scalar task-side `cycle_id` membership convention | Frozen (contract); no mutation surface yet |
| Caller-signed CAS publication for `cycle/create` and `cycle/update` | Landed |
| Registry methods `cycle/create`, `cycle/update`, `cycle/list` | Landed |
| `manifest cycle validate|create|update|list` | Landed |
| Cycle entity discovery at the repository **and** team anchors | Landed |
| `DecideCycle` signed-grant authorization | Landed |
| Index schema / projection | **Not landed.** Migration 13 is item 2 |
| bd shim exposure | **None.** Beads has no cycle vocabulary; see [`bd-compatibility-contract.md`](bd-compatibility-contract.md) |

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

Cycles need no feature flag. Publication is live now; **reading is not**.

`cycle/list` refuses with "cycle projection is unavailable" until a deployment
attaches a cycle reader, because "this repository plans no cycles" and "this
deployment does not index cycles" are different answers and an empty list would
have merged them.

Likewise, `DecideCycle` returns `unresolved` — never allowed — for any non-owner
signer until a cycle permission resolver is attached. A cycle event on a relay
is therefore retained as unresolved evidence rather than admitted on the absence
of a projection. That is the same fail-closed posture the project and workflow
families take between their own items.

When item 2 lands, activation will require all three of:

1. the index at schema 13;
2. a rebuild, because migration 13 creates empty disposable tables and performs
   no backfill;
3. an authorizer configured with the cycle permission resolver.

## Readiness checks

```bash
manifest cycle validate cycle.json --json | jq '{valid, coordinate, scope, phase, duration_days}'
manifest cycle create cycle.json --dry-run --json | jq '.events[0].tags'
```

`validate` proves a document canonicalizes and produces the coordinate every
task will name, without committing a signature to it. `--dry-run` prints the
exact signed bytes a service would republish, including the `kind`, `t`, `d`,
and `a` tags a relay-direct client queries the cycle by.

## Rollback

There is nothing to roll back in this item: no schema change, no migration, no
backfill, no projection. Rollback is running the previous binary. Cycle events
already published remain on relays; an older binary has no typed decoder, so it
retains them as unresolved evidence and a newer binary re-projects them later.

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

## Not landed yet

Sequenced as items 2 and 3 of this workstream:

- migration 13, entity ingest, the revision fold, the per-scope sequence-chain
  fold, rebuild coverage, and the generation-scoped projection;
- completeness-qualified live scope and velocity reads;
- `cycle/close`, and the `close_snapshot` service that computes velocity source
  facts from one proof-bound evidence snapshot;
- `cycle/rollover` as a resumable, proof-bound durable mutation group;
- the scalar `cycle_id` task mutation field and `cycle add-task|remove-task`;
- auto-assignment on entering `started`.

Registration deliberately waits for the handler in each case: a method
registered before the code that answers it authorizes, falls through, and fails
with a message about something the caller never asked for (`nostrig-xuf`).

## Deferred to other beads

Saved views (`nostrig-r2y`), notifications (`nostrig-8pq`), web UI
(`nostrig-820`), velocity charts and analytics (Phase 3 — this workstream
produces the source data only), and any bd-facing cycle surface (there is none
by design).
