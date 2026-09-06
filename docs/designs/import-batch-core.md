# Import batch core — identity preservation and signed reversal

Status: landed with `nostrig-8ix` (Phase 3, imports/exports workstream
`nostrig-1pd`). Package: `internal/importbatch`. The interchange primitives it
builds on are frozen in
[`beads-interchange-contract.md`](beads-interchange-contract.md).

## The batch model

An import batch is a set of **ordinary caller-signed operations** published by
a granted principal through the coordinator, each carrying the existing
protocol import metadata — `batch_id`, `source`, `source_id` — exactly as the
cycle-rollover and legacy-migration precedents stamp their children. There is
no import-specific Nostr kind, no privileged write path, and no bypass of the
CRDT materializer: an imported operation folds like any other, and the
coordinator's authorization answers whether the signing principal is granted.

Original identifiers are preserved as **imported aliases** per
`IDENTIFIERS.md`: they ride in the existing alias metadata
(`manifest.aliases`), are useful lookup values, and are **never certified** as
final display aliases and **never eligible for lifecycle automation**. The
reserved `manifest.display_alias` marker stays untouched by imports.

Batch identity is content-derived: a canonical interchange stream digests to
`imp-<sha256>`, per-item command keys are pure functions of
`(repository, batch, source_id, resource)`, and the reversal batch of a batch
is `rev-<sha256(repository \x00 batch)>`. Identity never depends on wall-clock
time, so a re-run is recognisable as the same import.

## The manifest is derived, not stored

`importbatch.DeriveManifest` (CLI: `manifest import status <batch-id>`)
recomputes, from the immutable import-contribution index over validated signed
events, which events belong to a batch — pinned by event ID, with resource,
actor, source ID, and acceptance time per item, plus the derived reversal
linkage (which items already carry signed reversal contributions, pinned by
the reversal events' IDs). Two readers of the same canonical history derive
the same manifest; no side database is authoritative. A batch with no accepted
contribution is reported *unavailable*, never as an empty success, so a
lagging index cannot impersonate a clean slate.

## Reversal: a derived, ordered, signed inverse

`importbatch.PlanReversal` (CLI: `manifest import reverse <batch-id>
[--dry-run]`) derives the signed inverse of a batch:

- Per-item inverses come from the existing merge-aware compensation analysis
  over each task's exact replay basis (`materializer.AnalyzeTaskCompensation`,
  reused through `beads.PlanRevert`). Created entities are tombstoned via the
  existing soft delete; imported field sets, set adds, dependency edges, and
  comments are undone via their existing inverse operations. Nothing new is
  invented for reversal.
- The reversal is itself an **ordinary signed batch**: every inverse carries
  import metadata `{batch_id: rev-…, source: nostrig.import-revert.v1,
  source_id: <original batch>/<original event>}`, pinning the original batch
  digest and the exact event it inverts. The coordinator independently
  re-derives every inverse and refuses anything that does not match
  (`stale_revert_plan`), so a caller cannot smuggle edits inside a reversal.
- **Execution order is the reverse dependency order** of the batch's own
  imported references: bundle A runs before bundle B when the batch gave A an
  edge referencing B. Children therefore revert before their parents, and
  link-removing bundles run before the tombstones of the tasks those links
  target. Ties prefer mutation-only bundles over tombstones, then the task
  ID; a reference cycle falls back to that same deterministic order and is
  reported (`order_cyclic`), never hidden. Memory bundles are independent of
  the task graph and run after it. Reordering is digest-neutral: the plan
  digest covers the sorted record set, not the execution order.
- Both planning reads are pinned to one active generation, and each planned
  bundle's per-task plan digest is re-derived and compared between them; any
  drift refuses the whole plan with a retry instruction rather than ordering
  stale bundles.

### Partial-reversal honesty

Any item mutated after the import by a principal outside the batch is
**refused item-wise with a named reason and the interfering event IDs cited**
(`refusals[].interfering_event_ids`); it is never silently reverted. The rest
of the batch still reverses. Concretely:

- A task **created** by the batch and then edited by a third party keeps
  living: its tombstone is refused (`task_create_has_post_batch_edits`) citing
  every post-batch edit, while its imported field values and links are still
  individually undone where they remain unchallenged.
- An imported field value **superseded** by a later edit is skipped
  (`already_superseded`): the import's value is no longer current, so there is
  nothing to revert and the later work is preserved.
- Concurrent winners, changed dependencies, immutable notes, permanent display
  aliases, and missing exact bases refuse with their existing named reasons.

Citations are derived from the same replay basis the refusal itself came
from: the third-party events that are not ancestors of any batch member,
narrowed to the refused item's own field, edge, or comment thread where that
is meaningful — and widened to every post-batch edit for whole-task refusals,
naming too much evidence rather than none.

### Dry run

Both directions support `--dry-run`: every bundle is prepared through the
signed transient path — the exact plan, event IDs included, is printed — and
nothing is applied.

## Idempotence and the operational journal

The canonical dedupe is the coordinator's: every item's command key is
deterministic within its batch, so **re-running a completed import produces
zero new events** — each apply is acknowledged as already applied with the
same event IDs, journal or no journal.

`importbatch.Journal` (CLI: `manifest import beads --journal <path>`) is the
operational resume artifact, per the developmentautomation exact-artifact
precedent: an append-only JSONL file pinned to one repository and batch,
synced after every line, whose item lines are pure functions of the batch and
the coordinator's acknowledgement — no timestamps, no local identity.
Resuming an interrupted import submits **exactly the missing remainder**, and
the resumed journal ends **byte-identical** to the journal of an
uninterrupted run. A torn final line (crash between write and sync) is
truncated on reopen; the affected item is simply re-submitted and the
coordinator answers with the event IDs it already assigned. The journal is
never an authority: deleting it costs one round of already-applied
acknowledgements and nothing else.

Reversal needs no journal: `already_reverted` is derived from history — a
revert contribution pinning `<batch>/<event>` — so re-running a reversal
skips finished items by evidence, not by local state.

## CLI summary

- `manifest import status <batch-id>` — derive the batch manifest purely from
  canonical history (`nostrig.import-batch-manifest.v1`).
- `manifest import reverse <batch-id> [--dry-run]` — ordered signed reversal
  with refusal citations (`nostrig.import-reversal.v1`). The pre-existing
  `manifest import revert` remains as the unordered per-item form.
- `manifest import beads … --journal <path>` — beads interchange import with
  the resume journal.

Actual importers (canonical interchange + CSV, Linear/Jira, GitHub/GitLab and
the remaining formats) arrive in the following workstream items and drive this
core; until then the core is exercised by a test-only interchange of raw
signed operations (`internal/importbatch/scenario_test.go`).
