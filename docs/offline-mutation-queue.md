# Offline mutation queue

An agent that loses its coordinator should not lose its work. The offline
mutation queue lets an eligible mutation be **signed now and submitted later**:
the exact ContextVM request is built, wrapped, and durably stored in the
workspace, and an explicit flush publishes those same bytes when connectivity
returns.

Two rules shape everything below:

1. **A queued mutation is an intent, never an outcome.** Nothing local becomes
   authoritative by being queued. The coordinator still decides.
2. **An acknowledgement is not materialization.** An entry converges only when
   this workspace's own index proves the acknowledged revision.

## What can be queued

Eligibility is owned by the method registry, not by the CLI, so it cannot drift
from the method surface it describes.

| Operation | Offline |
| --- | --- |
| `task create` | Yes, unless it requests display-alias allocation or certification |
| `task update` | Yes, for title, description, priority, epic, notes, labels, dependencies and edges, design, due/expiry dates, estimate, skills, and spec IDs |
| `task pin` / `unpin` / `hook` / `unhook` | Yes |
| `task comment add`, `task note add` | Yes |
| `memory remember` | Yes |
| `task claim` / `release` / `assign` | No |
| Status changes, close, and protected or destructive lifecycle | No |
| `comment edit` / `comment delete`, `memory forget` | No |
| Queue, formula, molecule, import, and gate operations | No |
| Anything unknown | No, fail closed |

The refusals are not arbitrary. Claiming, assigning, closing, and every
protected transition are decisions only the authority can make: accepting one
locally would tell an operator that something happened which has not. A display
alias is a scarce allocated name, so an offline create must not presume one.
Unknown operations and unknown update fields are refused rather than guessed.

## Flags

- `--queue` never contacts a relay. It is mutually exclusive with `--dry-run`
  and `--no-wait`, because both only mean something online.
- `--queue-on-offline` (native `manifest` only) publishes when it can and queues
  **only** when publication is provably impossible: no relay is configured, or
  no relay accepted the request. A partial or acknowledged publication is never
  queued, because some relay may already hold the command and republishing it
  later would submit the same intent twice.

Queueing requires a strict Manifest workspace (`manifest init` or `bd setup`).
A `.beads` directory is a location hint, never a place to store signed requests.

## States

| State | Meaning |
| --- | --- |
| `pending` | Durably accepted locally; no authoritative response |
| `published` | Submitted or acknowledged, but not yet proven in this workspace |
| `materialized` | Terminal: the local index proves the acknowledged revision |
| `conflicted` | The authority refused it on revision grounds |
| `rejected` | The authority refused it on policy or validation grounds |

`materialized`, `conflicted`, and `rejected` are frozen. A frozen entry is never
retried silently; continuing the work means signing a new request through an
explicit rebase.

## Commands

```sh
manifest queue pending                 # entries that still owe an outcome
manifest queue status [QUEUE-ID]       # every state, or one entry
manifest queue flush [QUEUE-ID...]     # republish and record what came back
manifest queue rebase QUEUE-ID --base-event-id REV
```

`bd` deliberately adds no queue-management commands: `bd --queue <mutation>`
returns a queue ID, and that ID is managed with the commands above. The
authoritative `manifest queue enqueue|dequeue|list|claim-next` verbs are
unrelated — they address the coordinator's work queue, not this client queue.

## Signing

The signer public key is recorded with each entry; **no secret is ever stored**.
A flush refuses before publication if the currently resolved signer is not the
identity that queued the request, so one operator can never publish another's
signed intent from a shared workspace.

## Flush and ambiguity

A flush republishes the stored gift wrap and stored event IDs. It never rebuilds
or re-signs the request: a rebuilt request would carry a new event ID, and a
coordinator that had already accepted the first one would apply the mutation
twice.

Outcomes and their exits:

| Outcome | Entry state | Exit |
| --- | --- | --- |
| Proven locally | `materialized` | 0 |
| Acknowledged, not yet proven | `published` | 7 |
| Publication partial, timed out, or refused by every relay | unchanged or `published` | 5 |
| Stale base revision | `conflicted` | 3 |
| Policy or validation refusal | `rejected` | 6 |
| Queue locked, leased, or version conflict | unchanged | 3 |
| Corrupt or unsafe queue state | unchanged | 1 |

An ambiguous publication is reported, not retried. If a process dies after a
relay accepted the request but before the acknowledgement was recorded, the next
flush replays the identical event ID, which the coordinator recognizes as the
same command rather than a second one.

## Conflicts and rebase

A stale base revision is a real conflict: the request was built against a
revision the authority has moved past. The entry freezes with its error
metadata, and the fix is explicit:

```sh
manifest queue status                    # find the conflicted entry
manifest task get TASK-ID --json         # read the current revision
manifest queue rebase QUEUE-ID --base-event-id <current-revision>
manifest queue flush
```

A rebase changes only `base_event_id`, re-runs eligibility, re-signs, and links
the replacement to the original. The original entry keeps its bytes, its state,
and its error, so the intent that lost a race stays auditable. Creates and
memory writes carry no revision, so they cannot be rebased; requeue them
instead.

## Recovery

- **Delayed index.** An acknowledged entry stays `published` until the index
  catches up. Sync the index and flush again; nothing is republished once the
  entry is already proven.
- **Interrupted flush.** A stale attempt lease expires and is recoverable. Two
  flushers can never construct different requests for the same entry.
- **Corrupt or hand-edited queue.** The queue is validated on every load:
  identifiers must match the stored signed bytes. A file that fails validation
  is reported as an integrity failure rather than silently discarded, because
  the entries in it are signed intents an operator believes are queued.

## What inspection shows

`manifest queue status` renders queue IDs, operations, resources, states,
attempt counts, and safe error metadata. It deliberately shows **no** request
content, no acknowledgement payload, no relay endpoint, and no signer material:
inspecting the queue is diagnosing delivery, not reading back the contents of
signed commands. Persisted error text is redacted and bounded for the same
reason.

## What queueing never touches

Enqueueing writes exactly one thing: `.manifest/mutation-queue.json` (with its
advisory lock beside it). It never writes the SQLite index, never writes
`.beads/issues.jsonl`, and never runs a coordinator handler. `manifest daemon`
neither reads nor flushes the queue; see [the local daemon](local-daemon.md).
