// Package importbatch is the batch core for imports and their signed
// reversals.
//
// An import batch is nothing but a set of ordinary caller-signed operations
// published by a granted principal through the coordinator, each carrying the
// existing protocol import metadata (batch ID, source, per-record source ID).
// There is no import-specific event kind and no privileged write path: the
// CRDT materializer folds imported operations exactly like any others, and the
// original identifiers ride along as imported aliases per IDENTIFIERS.md —
// useful lookup values that are never certified as final display aliases and
// never eligible for lifecycle automation.
//
// The batch manifest is derived, not stored. DeriveManifest recomputes, from
// the immutable import-contribution index over validated signed events, which
// events belong to a batch, pinned by event ID — so two readers of the same
// canonical history agree on the manifest without any side database acting as
// authority. The only local artifact is an operational journal (Journal) used
// to resume an interrupted import; it is evidence of local progress, never a
// source of truth, and a lost journal costs nothing because every item carries
// a deterministic per-item command key the coordinator deduplicates on.
//
// Reversal is a plan, not a command. PlanReversal derives the signed inverse
// of a batch from the current authoritative replay bases: created entities are
// tombstoned and imported mutations undone via existing operations only,
// published as an ordinary signed batch whose import metadata pins the
// original batch. Execution order is the reverse dependency order of the
// batch's own imported references — dependents and link-holding bundles before
// the bundles of the tasks they reference — so links disappear before their
// targets and children before their parents.
//
// Partial-reversal honesty: an item mutated after the import by a principal
// outside the batch is refused item-wise with a named reason and the
// interfering event IDs cited; it is never silently reverted. The rest of the
// batch still reverses. See docs/designs/import-batch-core.md for the frozen
// semantics.
package importbatch
