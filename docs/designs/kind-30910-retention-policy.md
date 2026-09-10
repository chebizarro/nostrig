# kind-30910 Retention Policy — Corrigendum

**Date:** 2026-09-09
**Beads:** nostrig-qusu (P3)
**Cross-reference:** notifications-inbox-rollout.md:187

## Problem

Retention preserves historical kind-30910 events. An observer can reconstruct
notification subscription changes over time by reading old
kind-30910 `notification-preferences` revisions. Even after cejx (2pgy) sealed
the interest fields, historical UNSEALED events on relays still expose plaintext
subscription history.

The retention policy (v4zf/2xpy) currently covers only operation streams
(task-operation, comment-operation) that have checkpoint coverage. Entity
events (kind-30910) are not prunable because they operate on a different safety
criterion: they are replaceable by fold, not superseded by checkpoint.

## Design

### New Retention Family

Added `RetentionFamilyEntityRevision = "entity-revision"` to the closed
retention family vocabulary. This family governs kind-30910 entity revision
history — specifically, old revisions in replaceable lineages that the
current projected winner supersedes.

### Per-Entity-Type Windows

`RetentionWindowV1` gained an optional `EntityTypes []EntityType` field.
Within the entity-revision family, a window can be:
- **kind-30910-wide** (no entity_types): applies to every registered entity type
- **per-type** (one or more entity_types): narrows to specific types like
  `notification-preferences`

This lets a policy owner write different windows for different entities:
notification-preferences may retire after 30 days while cycles are kept for
365, without losing the closed-vocabulary safety of the family model.

Two windows with overlapping entity_types are rejected as duplicates.

### Schema Validation

- Only the entity-revision family accepts entity_types; other families reject
  them
- Each entity_type must be in the closed EntityType vocabulary (`.Valid()`)
- The existing MinRetentionDays (30) and MaxRetentionDays (36,500) bounds apply

### API Surface

```go
// Existing — matches family-wide windows only (backward-compatible):
RetentionWindow(payload, family) -> (RetentionWindowV1, bool)

// New — matches entity-type-specific windows within entity-revision:
RetentionWindowForEntity(payload, entityType) -> (RetentionWindowV1, bool)

// New — maps entity types to the entity-revision family:
RetentionFamilyForEntity(entityType) -> (RetentionFamily, bool)
```

### Safety Criterion (Deferred to Follow-Up)

Task operations are safe to prune when a checkpoint folds them — the checkpoint
itself proves the projection is unchanged. Entity events have no checkpoints:
safety is instead proven by the fold machinery itself — the old revision is
retained only as lineage evidence, and the projected winner already represents
the current state. A compaction sweep for entity events must:

1. Enumerate old entity revisions in the retained set
2. Confirm each is in the dropped set of the lineage fold (i.e., superseded)
3. Rebuild the projection without them and compare digests

### Compaction Wiring (Deferred)

The compaction sweep in `planCompaction` filters on `KindOperation` with
`ReplayOrderTaskGrouped` — entity events are never scanned. Adding entity-event
pruning requires:

- A new scan path for kind-30910 events grouped by entity identity
- Entity-event coverage in `streamReplayInputs` (or a parallel scan)
- Integration with the existing verify/apply record pipeline
- The fold machinery already drops superseded revisions; the compaction
  just needs to enumerate and exclude them

This is deferred to a follow-up bead. The schema + policy hook is the
enablement layer: once signed policies can express entity-revision windows,
the compaction sweep can be added without a schema migration.

### Transition Coordination

The design coordinates with the notifications-inbox-rollout.md:187 exit
condition. The sequence is:

1. **Today:** Schema lands (this change) — policies can declare
   entity-revision windows but nothing enforces them
2. **During sealing rollout:** Plaintext historical events remain on relays;
   a retention window shorter than the rollout period would delete history
   that hasn't been superseded by sealed revisions yet
3. **After exit condition met:** (all active clients use sealed preferences)
   the retention window kicks in; a compaction run prunes old plaintext
   revisions that have been superseded by sealed ones, with no plaintext
   history remaining

The policy owner controls when this happens by choosing the window width.
A policy published before the exit condition is met but with a window that
landed after it ensures no deletion until sealing has covered everything.
