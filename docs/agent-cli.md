# Agent-facing CLI contract

The stable agent workflow is rooted at `manifest task` and `manifest queue`:

```text
manifest task get|list|ready|create|assign|claim|release|update|block|close|watch
manifest queue list|claim-next
```

Every command exposes `--json`. Query commands default to a 30-second bound;
watch defaults to five minutes; mutations default to a 30-second publish and
correlated-response bound. Pagination has explicit page/event safety limits and
returns an error instead of a partial success.

## Stable JSON schemas

The versioned `nostrig.*.v1` envelope identifiers are retained as external compatibility contracts; only the CLI application name changes.

- `nostrig.task.v1`: one task, its canonical `event_id`/`revision`, and evidence IDs.
- `nostrig.task-list.v1`: sorted proven-complete task list and count.
- `nostrig.task-ready.v1`: sorted open/unassigned tasks with all dependencies closed.
- `nostrig.task-watch.v1`: JSONL snapshot, then `upsert`/`delete` records.
  The task payload is the complete v2 model, including assignee, queue, blockers,
  typed dependencies, PSTF feature/NIP-34 references, review, and quality-gate state.
- `nostrig.mutation.v1`: operation, dry-run/acknowledged/ambiguous state,
  correlation plus inner/outer/response event IDs, submitted and acknowledged
  evidence IDs, and the correlated server result.

Mutation commands wait for the correlated ContextVM response by default. Use
`--no-wait` only when the caller will not make a decision from the resulting
state. Successful responses include the canonical event ID/revision supplied by
the task-fabric service. Block/update/close responses also return durable
evidence IDs. During dual-write, the existing result fields are unchanged and
additional proof fields identify the committed V3 bundle:

- `operation_id` and ordered `operation_ids` are the quorate kind-1900 events;
- `v3_revision` is the quorate checkpoint event ID;
- `compatibility_revision` is the V2 material revision encoded by that checkpoint;
- `frontier` is the checkpoint's sorted causal frontier.

An ACK is not emitted until the operation, exact local materialization,
checkpoint, kind-30900 compatibility projection, and all auxiliary stages have
completed. Old clients may ignore the additive proof fields and continue using
`event_id`, `revision`, and `task`; those V2 fields are canonically equivalent to
the acknowledged compatibility event.

## Coordinated claims

`manifest task claim` and `manifest queue claim-next` use the same coordinated
claim transaction. `queue/dequeue` remains an RPC compatibility alias, but new
clients emit `queue/claim-next`. A confirmed response includes `confirmed=true`,
`claim_status="confirmed"`, `worker`, `lease_id`, `lease_expires_at`,
`request_event_id`, `grant_event_id`, and `grant_frontier` alongside the V3 proof
fields above. The queue result and task checkpoint derive from the same grant;
there is no separate queue reservation window.

A losing concurrent caller receives exit code 3 and structured conflict data
naming the winning worker, lease, grant event, and expiration. Treat that winner
as authoritative and refetch instead of retrying with a new request identity.
Retrying the identical request after response loss returns the exact cached ACK.
At lease expiration, a later claim explicitly releases the expired lease before
issuing a new one. Use `task release --lease-id ...` for an early release.

Repositories whose signed policy declares `eventual` never return a safe claim.
Their response has `confirmed=false`,
`claim_status="unsafe_until_confirmed"`, and candidate request/worker fields,
but no grant/lease, queue reservation, or confirmed V2 assignee. Missing or
unverifiable policy is an error, not eventual mode. See the frozen
[V3 coordination contract](./designs/v3-coordination-contract.md).

Dry runs emit `nostrig.mutation.v1` with `dry_run: true` and the unsigned intent
event. They do not load signing material, sign, publish, or wait. If publication
succeeds but the response times out, the command emits `ambiguous: true` with
its correlation, inner request, and outer published event IDs. Refetch current
authoritative state; never blindly republish an ambiguous mutation.

## Dispatch and execution attempts

`task assign` and `task claim` create a durable execution attempt in the same
CAS mutation as dispatch. Supply `--execution-attempt-id`,
`--agent-session-id`, and `--branch` when the dispatcher already has those
ContextVM identifiers; otherwise the service derives the attempt ID from the
command event.

Workers update attempts with `task update --execution-attempt-id ...` plus
`--attempt-status`, `--attempt-status-reason`, `--attempt-branch`, repeatable
`--attempt-commit`, `--attempt-pr`, and `--attempt-evidence-id`, and optional
`--agent-session-status`. A terminal attempt also terminates its associated
session. `completed` requests review but never closes the task; only `task close`
can close. Reassignment and close reject active attempts/sessions. A
review-required close must come from the designated reviewer (or an
administrative role), include acceptance evidence, and pass the trusted quality
gates.

Typed dependency mutations use repeatable `--add-typed-dep TYPE:TASK_ID` and
`--remove-typed-dep TYPE:TASK_ID`. Legacy `--add-dep`/`--remove-dep` mutate only
`blocks` relations.

## Exit codes

| Code | Meaning |
|---:|---|
| 0 | Success |
| 1 | General local/transport failure |
| 2 | Usage or invalid bounded-input error |
| 3 | Revision, queue lease, or claim conflict |
| 4 | Task/resource not found |
| 5 | Bounded operation timed out |
| 6 | Remote service rejected the command |
| 7 | Query could not prove completeness within safety bounds |
| 130 | Watch or command interrupted by SIGINT/cancellation |

## Signing and process-list safety

The agent-facing commands intentionally do not define private-key, NIP-46 client
secret, or bunker URL flags. Configure signing outside argv with:

```text
MANIFEST_SIGNER_BUNKER_URL
MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE
MANIFEST_SIGNER_CLIENT_SECRET_KEY
```

Local development may use `NOSTR_PRIVATE_KEY` outside production. Production
continues to require NIP-46. Repository, relay, author, and recipient defaults are
read from `MANIFEST_REPO_ADDR`, `NOSTR_RELAY(S)`,
`MANIFEST_CANONICAL_AUTHORS`, and `MANIFEST_RECIPIENT`. Matching `NOSTRIG_*`
names remain deprecated fallbacks and produce a one-time stderr warning.

Harbormaster/PSTF consumers use these list/watch schemas together with the
ContextVM `queue/list` and `task/quality-status` results. The linkage and trusted
quality-author contract is documented in `docs/harbormaster-pstf.md`.

The OpenClaw skill enforcing the lifecycle is at
`skills/nostrig-agent/SKILL.md`.
