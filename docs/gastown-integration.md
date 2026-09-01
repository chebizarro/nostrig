# Gastown integration contract

Gastown consumes Manifest task state as a Beads-compatible **projection**. The
authoritative ledger is the latest valid canonical task-state event (`kind
30900`, `d=task:<id>`) from the configured trusted author. Gastown must not
publish local `.beads/issues.jsonl` edits or treat them as canonical.

## Read and projection path

```bash
manifest sync --repo-addr "$MANIFEST_REPO_ADDR" --relay "$NOSTR_RELAY" --out .
manifest task get --json "$TASK_ID"
manifest task list --json
manifest task watch --json
```

Sync renders relay state into `.beads/issues.jsonl` and retains a diagnostic
cache at `.manifest/task-cache.jsonl`, falling back to an existing `.nostrig/task-cache.jsonl` during upgrades. Local-only records disappear from the
rendered view; material local differences are recorded as
`local_projection_drift`. `sync --push` is deprecated and rejected.

The projection preserves the complete task model v2 payload, including typed
dependencies, checkpoints, artifacts, review and quality gates, execution
attempts, agent-session references, and PSTF/NIP-34 linkage.

## Mutation and worker lifecycle

All task mutations use ContextVM request/response events (`kind 25910`) and exact
canonical event IDs as CAS preconditions. Direct messages, local Beads commands,
legacy event kinds, and direct RelayBackend writes are not authoritative
mutation paths.

Dispatch records an execution attempt in the same canonical mutation as assign
or claim:

```bash
manifest task assign --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" --assignee "$WORKER_ID" \
  --execution-attempt-id "$ATTEMPT_ID" \
  --agent-session-id "$CONTEXTVM_SESSION_ID" --branch "$BRANCH"
```

A worker records lifecycle state and durable references on that attempt:

```bash
manifest task update --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" \
  --execution-attempt-id "$ATTEMPT_ID" --attempt-status completed \
  --attempt-commit "$COMMIT" --attempt-pr "$PR_URL" \
  --attempt-evidence-id "$EVIDENCE_ID"
```

Completing an attempt does not close the task. It moves the task review state to
`requested`; a worker cannot bypass task-specific or global review/quality
policy. Reassignment and closure reject active attempts or sessions. Closure
must use `task close`, include acceptance evidence for review-required tasks,
and is accepted only from the designated reviewer (or an administrative role)
after the trusted PSTF quality hooks pass.

Compatibility dependency mutations use `--add-typed-dep TYPE:TASK_ID` and `--remove-typed-dep TYPE:TASK_ID`; `--add-dep` and `--remove-dep` affect only `blocks`. Expanded relations, gates, stable edge IDs, and external capability targets use `--add-edge '<JSON-object>'` and `--remove-edge EDGE_ID`.

The task-fabric dual-write prepare path validates the complete protocol-native delta against the active index snapshot and strict dependency policy. A policy-forbidden cycle, incomplete graph, stale snapshot/frontier, or unresolved policy is a structured conflict before journal persistence, outbox allocation, signing, or relay publication. Gastown must refetch and retry stale conflicts; it must not bypass this boundary with V2 edits.

Readiness uses `manifest task ready --index-db ... --dependency-policy ...`; add `--explain` for deterministic exclusion reasons. Human and timer gates are built in. CI, forge, cross-project, claim, and external-target evidence enter only through configured resolver interfaces and never default to success when missing or failing.

## Swarm planning evidence

Gastown may consume `manifest swarm validate EPIC --json --index-db ...
--dependency-policy ...` as read-only planning evidence. The versioned report
binds one generation/snapshot/policy/time, validates scalar hierarchy plus
`blocks`, and supplies deterministic boundary dependencies, cycles, waves, and
per-node readiness. A valid report does not grant a claim or authorize dispatch;
a wave's `ready_task_ids` remains subject to the normal coordinated claim path.

The command creates no Gastown swarm, formula/molecule run, execution attempt, or
task mutation. Gastown must not interpret topological waves as an execution
instruction or auto-close an epic. It must reject stale/incomplete proof according
to the CLI exit contract and rerun validation after any relevant task mutation.

When Gastown explicitly pours a work or swarm molecule, it consumes `molecule
ready` rather than swarm waves for dispatch. That report contains only child
steps and is bound to the same generation, snapshot, policy, and gate proofs.
Human/timer gates may become operational through canonical evidence; forge, CI,
and cross-project adapters remain unresolved until separately configured.
Gastown must use `molecule burn` or `promote` for lifecycle changes and must not
edit wisp expiry or run projections directly.
