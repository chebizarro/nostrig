# Manifest V3 Dependency Engine Contract

Status: frozen Phase 1 boundary.

## Scope

`internal/dependency` owns dependency policy, graph validation, readiness evaluation, and the read-only seams used to resolve non-task gates. It consumes the frozen V3 materializer/indexer contracts and the typed dependency records emitted by `internal/taskfabric`; it does not own relay ingestion, task mutation compilation, publication, durable index storage, or external CI/forge implementations.

This contract is additive-only. Existing relation meanings, resolver states, reason codes, ordering rules, completeness requirements, CLI schemas, and V2 projection behavior must not be weakened or reinterpreted.

## Policy and graph vocabulary

A repository resolves to one strict dependency policy with a stable identifier. Unknown fields, unknown relation types, invalid gate modes, malformed targets, and contradictory settings are errors; the engine never silently supplies a permissive default.

The closed Phase 1 relation vocabulary is:

- `blocks`: the target must be satisfied before the source task is ready.
- `requires`: the source task requires the target gate or capability.
- `tracks`: an informational relation that does not block readiness.
- `parent`: a fan-out relationship evaluated according to its gate mode.
- `supersedes`: a non-blocking lifecycle relation from a replacement task to the task it replaces; its semantic edge identity is stable across command retries.

Targets are either local task IDs or explicit external capability targets. External targets use the `external:` namespace and remain opaque stable identifiers to the dependency engine. Gate modes are `all` and `any`; a relation for which fan-out has no meaning must use its policy-defined default.

Policy declares which relation types must be acyclic and which readiness checks are active, including review, quality, and claim requirements. Expanding the relation or target vocabulary requires an additive protocol, materializer, policy, CLI, and compatibility update before use.

## Snapshot proof and completeness

Every graph load is bound to one active index generation and returns its repository, generation, consistency token, policy identifier, coverage state, gaps, and dependency/task rows. The source must not combine rows from different generations or re-read a moving active generation during one evaluation.

A readiness result is authoritative only over a proven-complete frontier. Any missing repository proof, mismatched repository or policy, changing consistency token, incomplete coverage, unresolved pending parent, or indexed gap fails closed. The engine reports the proof and gaps; it does not fall back to relay reads or legacy V2 state.

Completeness qualifies the evaluated frontier rather than claiming that a relay can never reveal additional history.

## Mutation-time validation

The dual-write prepare path validates the complete proposed dependency mutation before journal persistence, signing, or publication. It validates relation vocabulary, targets, gate modes, stable edge identity, endpoint existence where required, duplicate/conflicting operations, and policy constraints.

For every policy-declared acyclic relation type, adding or replacing an edge uses incremental reachability against the current graph plus all edges in the proposed atomic mutation. If the proposal closes a forbidden cycle, preparation returns a typed dependency conflict and produces no publication-capable bundle. Concurrent graph or policy changes invalidate the prepared proof and require re-preparation; validation is never treated as a best-effort advisory.

The full-graph cycle check is the hygiene/rebuild operation. It deterministically reports all policy-forbidden cycles already present in an indexed graph. It is not a substitute for mutation-time validation.

## Readiness evaluation

Evaluation uses one supplied timestamp, one policy, and one proven snapshot. Candidate task IDs are normalized and sorted before evaluation. Each candidate appears exactly once in either `ready` or `excluded`; an incomplete repository excludes every candidate rather than manufacturing readiness.

A task is excluded when any enabled rule is unsatisfied, including:

- workflow state is not actionable;
- required assignee or active claim is absent;
- a defer time is after the evaluation time;
- the task is pinned or hooked (operator-held states are not ready);
- a blocking local dependency is unresolved or not complete;
- a required external capability is unsatisfied or unresolved;
- an `all` fan-out has any unsatisfied child;
- an `any` fan-out has no satisfied child;
- a human gate lacks an accepted decision;
- a timer gate has not elapsed;
- a pluggable resolver returns unresolved or an error.

Every excluded task has a non-empty, machine-readable explanation containing stable reason codes and the relevant edge, target, or gate evidence. Reasons, evidence, ready tasks, excluded tasks, advisories, and gaps use deterministic ordering. Informational relations may produce advisories but do not silently become blockers.

## Gate resolvers

Resolvers return explicit `satisfied`, `unsatisfied`, or `unresolved` states plus stable evidence. Errors become unresolved and fail closed. Built-in evaluation covers task/workflow state, assignee and claim state, defer times, fan-out, human decisions, and timers.

Response-required human gates resolve only through `HumanGateStateProvider` using the repository generation, snapshot token, policy revision, run/gate/source IDs, sorted edge IDs, and supplied evaluation time. Missing or incomplete indexed proof is unresolved; approved satisfies; rejected is unsatisfied. Timer comparison uses only the request timestamp. `SwarmAnalyzer.AnalyzeSnapshot` and `Engine.EvaluateSnapshot` reuse one caller-held proof without a second graph load.

CI, forge, and cross-project capability gates are extension interfaces only in Phase 1. Their implementations, credentials, polling, caching, and service lifecycles remain outside `internal/dependency`. A resolver implementation cannot weaken snapshot proof, policy binding, or deterministic result semantics.

## CLI contract

`manifest task ready` without an index configuration retains the legacy V2 behavior and the existing `nostrig.task-ready.v1` JSON schema. This compatibility path is not represented as proven V3 readiness.

When `--index-db` (or `MANIFEST_INDEX_DB`) is configured, the command opens the SQLite index read-only, resolves the strict dependency policy from `--dependency-policy` (or `MANIFEST_DEPENDENCY_POLICY`), loads one active generation, and evaluates the engine without relay fallback. `--at` is parsed once; otherwise the command-start time is captured once.

`--explain` requires the engine-backed index and policy path. JSON uses `nostrig.task-ready-explain.v1` and includes repository, generation, consistency token, policy, evaluation time, completeness, counts, ready tasks, excluded tasks with structured reasons, and gaps. Empty collections encode as `[]`. Text output lists ready tasks followed by deterministic excluded-task explanations.

Engine-backed ready tasks are projected through the frozen V3-to-V2 compatibility projection. Their `revision` is the projection revision, not an outer-event timestamp. `event_id` is empty unless backed by an actual checkpoint event ID.

The task create/update CLI accepts repeatable `--add-edge` JSON objects and stable `--remove-edge` IDs for the full V3 vocabulary, including external capability targets. Legacy typed-dependency flags retain their established meanings for existing clients.

## V2 compatibility

V2 projections include only relations and local targets that V2 can represent without changing their meaning. V3-only relation types (including `supersedes`), external capability targets, gate modes, metadata, and edge identifiers are omitted from the V2 dependency list.

Adding, changing, or removing only V3-exclusive dependency information must not change the V2 compatibility projection or its projection revision. Existing V2 clients therefore continue to decode the same task shape and do not observe misleading synthetic dependencies.

## Determinism and concurrency

Equivalent policies, snapshots, candidate sets, resolver evidence, and evaluation timestamps produce byte-stable ordered results. Map iteration, database row order, mutation input order, and concurrent read timing must not affect cycle reports or readiness explanations.

Prepared mutation validation and readiness evaluation are both proof-bound. A generation, policy, or dependency-frontier change makes the proof stale; callers must retry from a newly loaded snapshot. No component may publish, claim readiness, or reuse a prepared result after proof invalidation.

## Extension and rollback rules

Additive evolution may introduce new optional explanation fields, resolver implementations, relation types, or targets only after the protocol, materializer, policy, CLI, and V2 omission rules are extended together. New blocking behavior requires explicit policy opt-in and stable reason codes.

Rollback is fail-closed: disable the engine-backed CLI path or new policy feature while preserving indexed evidence and V2 projection compatibility. Never reinterpret stored edges, erase validation evidence, fall back from incomplete V3 state to relay/V2 readiness, or publish a mutation whose dependency proof was not accepted.

## Additive read-only reuse by Phase 1 hygiene

`manifest doctor` composes this engine rather than reimplementing any part of
it. `Validator.CheckHygiene` remains the single owner of graph shape, policy
binding, missing-target, gate, and cycle semantics; each returned finding is
republished verbatim as a `dependency_graph_finding` diagnostic retaining its
code, affected tasks, edge, relation, completeness, and snapshot token.

Doctor loads the graph through `SnapshotSource.Load` and compares the resulting
snapshot's generation, task count, per-task projection revisions, and frontier
digests against the index snapshot it already captured. A mismatch is reported
as `snapshot_drift`, graph evaluation is skipped entirely, and the report
becomes incomplete: graph facts observed in one state are never composed with
index facts observed in another.

Hygiene adds no engine behaviour, no new relation, and no policy semantics. A
missing dependency policy is a Doctor warning; a configured but unresolvable one
is a Doctor failure. Neither changes how the engine itself resolves policy.

## Additive snapshot-scoped entry points (Phase 1 hygiene)

`Engine.EvaluateSnapshot` and `Validator.CheckHygieneSnapshot` classify a graph
the caller already holds, with exactly the semantics of `Engine.Evaluate` and
`Validator.CheckHygiene` respectively. `Evaluate` and `CheckHygiene` are
unchanged: each loads through `SnapshotSource` and then delegates to the
snapshot-scoped form, so there is one implementation of every rule.

They exist because a read-only consumer that composes graph results with other
proven facts must not load the graph twice. Two loads can straddle a concurrent
generation change, which would let findings from one graph be reported against
another graph's evidence token. Tests assert the loading and snapshot-scoped
forms are byte-equivalent for the same snapshot and that the snapshot-scoped
form performs no load at all.

Neither entry point adds a relation, a policy semantic, or any readiness or
hygiene rule.
