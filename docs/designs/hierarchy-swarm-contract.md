# Hierarchy and swarm validation contract

Status: frozen Phase 1 hierarchy/swarm groundwork (`nostrig-36r`). Additive fields
may be introduced in later versioned envelopes, but identity, direction,
ordering, proof, eligibility, cycle, and wave semantics below require a new
contract version to change.

## Scope and non-goals

This contract freezes authoritative display aliases, scalar hierarchy,
generation-scoped hierarchy reads, epic rollups and guarded close eligibility,
and read-only swarm-subgraph validation. Canonical truth remains accepted V3
operations and checkpoints. Index rows, hierarchy proofs, rollups, eligibility,
and swarm reports are disposable derived state.

`manifest swarm validate` creates no run, task, claim, reservation, schedule, or
mutation. Formula/molecule cooking and deterministic work/swarm pours are now
implemented by the separate formula runtime. Validation remains a read-only
preflight and never implicitly pours or dispatches a molecule.

## Identity and display aliases

Canonical repository-scoped task IDs never change. Aliases are lookup and display
coordinates only. Identifier resolution precedence is exact canonical ID, exact
final display alias, then one unique generic imported/provisional alias. A generic
alias cannot override another task's final alias; multiple generic matches are
ambiguous and fail closed.

A final display alias is present in the task's observed-remove `Aliases` set and
is selected by the reserved `metadata/manifest.display_alias` scalar. Advertising
a marker absent from the alias set is invalid. Only the coordination-authorized
allocation path may set that marker; ordinary imported or provisional aliases do
not become authoritative by shape alone.

Final roots have normalized `<prefix>-<lowercase-alphanumeric-suffix>` syntax;
imported suffixes contain 4-16 characters and new coordinator candidates use the
existing eight-character hash helper. Nested aliases append positive canonical
decimal ordinals (`ROOT.1`, `ROOT.1.2`). Alias length is bounded to 256 bytes and
nesting to 16 ordinal segments. Sibling ordinals are durable, monotonically
reserved per parent, never recycled, and may contain harmless gaps. Retries by
task or allocation ID return the original reservation. Reparenting never rewrites
a final alias, so ancestry must never be inferred from its text.

## Parent authority and compatibility

`TaskStateV3.ParentID` is the sole structural parent authority. Historical
`Epic` is promoted only when `ParentID` is empty and is then mirrored from
`ParentID`; conflicting non-empty representations are invalid. The V2 `epic`
field is derived from `ParentID`.

Every parent is in the same repository, exists, is a live epic, and produces a
maximum scalar ancestry depth of 16 without a cycle. New application mutations
set the parent field rather than directly adding a `parent-child` dependency.
Matching imported assertions are readable; a mismatching, non-local, duplicate,
or multiply-parented assertion is an integrity failure. Dependency snapshots
replace assertions with exactly one deterministic synthesized report-direction
edge `parent -> child` per scalar relationship.

## Storage and hierarchy reads

Migration 0007 adds generation-scoped final/generic alias projection rows,
flattened `display_alias`, durable cross-generation reservations, and per-parent
counters. Projection replacement refreshes task, alias, search, and query state
atomically. Generation reset cascades disposable alias rows but preserves
reservations and counters. Migration/backfill rejects malformed or duplicate
final markers while retaining ambiguous generic imported aliases.

Hierarchy reads resolve the active generation and root identifier in one store
snapshot. Direct children are the default. Recursive traversal follows scalar
`parent_id`, is breadth-first by `(depth,task_id)`, is bounded to depth 16 and
10,000 nodes, and uses a generation/query/depth/task-bound opaque cursor. A
changed generation or query rejects the cursor.

`HierarchyProof` covers the root and entire selected reachable scope, not one
page. Its digest binds canonical task ID, parent, final alias, projection
revision, completeness/provenance/pending evidence, deletion/archive state,
depth, and path. Missing or bounded evidence is reportable only when explicitly
allowed and remains non-authoritative. Cycles, contradictory parents, duplicate
final aliases, and parent-to-non-epic links are always integrity failures.

## Epic rollup and close guard

`nostrig.epic-status.v1` reports explicit direct/total counts, maximum depth,
unstarted/started/completed/canceled counts, deleted/archived counts, actionable
denominator, completed numerator, integer parts-per-million progress, and sorted
blocking descendant IDs. Canceled, deleted, and archived descendants are omitted
from the actionable denominator; deleted or archived completions do not enter the
numerator.

Close eligibility uses a closed reason vocabulary and authoritative whole-tree
evidence. Empty, open, deleted, archived, missing, bounded, cyclic, non-epic, and
terminal conditions fail eligibility as specified by the versioned result.
`epic/close-eligible` acquires the repository mutation gate, recomputes the active
generation/tree, and compares exact generation, hierarchy digest, and root
projection revision before preparing anything. A mismatch is a conflict with no
publication. A match enters the existing protected `task/close` review, quality,
journal, checkpoint, V2 projection, and ACK pipeline. No child mutation closes a
parent automatically.

## Swarm subgraph

`manifest swarm validate <epic>` loads one policy-bound, generation-consistent
`GraphSnapshot`, resolves the canonical ID or unique alias, and requires a live
epic. Descendants are reconstructed solely from scalar `ParentID`. The report
contains the root and descendants up to requested depth (maximum 16), with hard
bounds of 10,000 nodes and 250,000 hierarchy-plus-blocks edges.

Report-direction edges are synthesized hierarchy `parent -> child` edges plus
internal `blocks` edges whose source is in the hierarchy subgraph. Local targets
outside the hierarchy and all external targets are sorted boundary dependencies.
Scheduling direction is prerequisite-first: `child -> parent` for hierarchy
completion and block `target -> source`. Graph arrays are canonical and contain
no externally visible map iteration.

Deterministic Tarjan SCC traversal uses task-ID-sorted vertices and neighbors.
Every cyclic SCC reports sorted members and a stable shortest representative
cycle anchored at its lexicographically smallest member; self-loops are explicit.
Any cycle suppresses all waves. Otherwise Kahn layering emits task-ID-sorted
waves. Completed prerequisites and canceled prerequisites accepted by repository
policy remain report nodes but their satisfied outgoing scheduling arcs are
removed. Each wave contains all structural task IDs in that layer and the subset
admitted by the unchanged dependency readiness engine at the single supplied
UTC evaluation time.

Deleted, archived, missing, over-depth, conflicting/multiply-parented, cyclic, or
disconnected structure is invalid. Incomplete dependency evidence is optionally
reportable but never yields `valid=true`. Readiness exclusions and advisories are
classifications, not structural validation failures. The report preserves
repository, generation, snapshot token, policy revision, evaluation time,
completeness/gaps, root, and hierarchy digest.

## Stable CLI envelopes

- `nostrig.task-children.v1`
- `nostrig.epic-status.v1`
- `nostrig.epic-close-eligible.v1`
- `nostrig.swarm-validation.v1`

JSON collections are present, caller-owned, and deterministically ordered. Text
rendering follows the JSON category and item order. Swarm structural invalidity
emits the complete report and uses the conflict/validation exit class. Incomplete
proof exits with the incomplete-evidence class unless `--allow-incomplete` is
explicit. Cancellation, policy failures, and resolver failures retain dependency
engine behavior.
