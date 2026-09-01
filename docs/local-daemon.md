# Local workspace and read-side daemon

`manifest daemon` is the foreground **read-side index maintainer** (also described as manifestd-lite). It keeps one workspace's verified SQLite/FTS projection current. It does not accept ContextVM requests, sign or publish events, mutate tasks, or use the mutation arbiter's command journal or outbox.

`manifest serve` is a different process: it is the **mutation arbiter**. It validates ContextVM commands, coordinates contested writes, signs canonical events, and manages publication recovery. Running the daemon does not provide an offline write queue or replace `manifest serve`.

## Initialize a workspace

From a repository checkout, initialize a strict v1 workspace:

```sh
manifest init \
  --repo-addr '30617:<owner-pubkey>:<repo-id>' \
  --relay wss://relay.example
```

This writes `.manifest/workspace.json` and creates the workspace-local SQLite index (by default `.manifest/index.db`). The configuration rejects unknown or duplicate fields, invalid repository/relay values, index paths outside the workspace, and secret-bearing signer references. Use `--signer-ref env:MANIFEST_SIGNER_BUNKER_URL` only as a non-secret reference; never put the referenced value in the workspace file.

Commands discover the nearest workspace marker from the canonical current directory. Explicit flags win over environment; canonical `MANIFEST_*` environment values win over deprecated `NOSTRIG_*` fallbacks; workspace configuration wins over safe command defaults. Without a workspace, existing explicit flag/environment behavior is unchanged.

### Git linked worktrees

Initialization at a Git main-worktree root gives linked worktrees a shared workspace marker, index, and `.manifest/index-maintainer.lock`. A nearer marker inside a linked worktree deliberately creates an independent workspace. Canonical path resolution means direct paths and symlink aliases contend on the same maintainer lock.

Because the shared index is repository-wide, do not copy it into each linked worktree. Indexed reads in all linked worktrees observe the same active generation and evidence.

## Build or refresh the index

Run an explicit refresh with:

```sh
manifest sync
```

`sync` acquires the shared index-maintainer lock, opens/migrates the SQLite index, ingests verified relay events, rebuilds and activates a generation, and only then updates the compatibility projections `.manifest/task-cache.jsonl` and `.beads/issues.jsonl`. If any required relay/stream is incomplete, the index records that evidence and compatibility files are left untouched. Repeated syncs are idempotent.

`sync` cannot run while `manifest daemon` holds the same lock. Stop the daemon before a manual sync.

## Run the foreground daemon

```sh
manifest daemon
```

Workspace repository, relays, and index path are used automatically. Outside a workspace all three must be supplied explicitly:

```sh
manifest daemon \
  --repo-addr '30617:<owner-pubkey>:<repo-id>' \
  --relay wss://relay.example \
  --index-db /absolute/path/to/index.db
```

The daemon performs one bounded verified refresh, activates the recovered generation, then maintains three durable streams per relay (operations, checkpoints, and memory entities) with `Indexer.RecoverAndSubscribe`. A terminal subscription loss immediately degrades readiness. Each stream reconnects from its durable cursor with exponential backoff from `1s` to `1m` and bounded plus-or-minus 20 percent jitter. A complete recovery that remains subscribed for at least 30 seconds resets the retry sequence.

The process is intentionally foreground-only. It inherits signal cancellation, closes active subscriptions, waits for workers, and exits cleanly. This workstream adds no background fork, PID file, launch agent, systemd unit, or service installation.

Resource controls:

- at most 16 relays, with exactly three workers per relay;
- `--subscription-buffer` defaults to 256 and is capped at 4096 per stream;
- `--max-events` defaults to 100000 per bounded recovery;
- `--retry-base` and `--retry-max` control reconnect timing;
- `--instance-lock` exists for tests or exceptional orchestration only.

## Offline read evidence

Indexed read families use only the local SQLite projection; they do not contact relays. Their structured output carries the active generation and completeness/freshness evidence. A disconnected workstation can therefore read the last verified generation, but stale coverage, open gaps, bounded scans, missing seed provenance, and pending causal parents remain visibly incomplete. `--allow-incomplete` permits qualified output; it never turns incomplete evidence into an authoritative result.

A missing index, a schema that requires writable migration, a too-new/checksum-drifted database, corruption, or a lock error is reported rather than silently replaced. Successful historical data alone does not imply current relay coverage.

## Health, status, and metrics

The daemon health listener defaults to `127.0.0.1:8081`. Keep it loopback-only or place authenticated operator access in front of it.

- `GET /livez` reports only supervisor heartbeat responsiveness. Relay loss does not make the process dead.
- `GET /readyz` requires a healthy/current SQLite store, an active generation, complete aggregate coverage with no open gaps, no missing seed or pending parents, and one active subscription for every configured relay/stream.
- `GET /status` returns `manifest.daemon-status.v1`, including uptime, hashed workspace/index identifiers, SQLite schema and FTS mode, generation/coverage facts, redacted per-session state, retry schedule, and durable cursors.
- `GET /metrics` returns daemon-specific Prometheus text gauges/counters for liveness/readiness, sessions, reconnects, ingest outcomes, coverage, gaps, and generation.

Signer status is only `signer_reference_configured: true|false`. Relay credentials, query strings, fragments, and non-root paths are redacted. These endpoints are separate from the arbiter observability endpoints documented in [deployment.md](deployment.md).

## Repair and restart

1. Stop `manifest daemon`; verify the maintainer lock is released.
2. Back up `.manifest/workspace.json`, the SQLite database, and existing compatibility projections before changing anything.
3. Use `manifest doctor` and the reported schema/integrity evidence to distinguish incomplete relay coverage from physical/schema corruption.
4. For ordinary relay gaps, restore connectivity and restart the daemon or run `manifest sync`.
5. For a supported old schema, a writable daemon/sync open performs the existing migration. Read-only commands intentionally refuse migration-required databases.
6. Too-new, checksum-drifted, or corrupt databases are never replaced automatically. Preserve the failed artifact, explicitly move/remove it only after operator review, recreate the index with `manifest init`, and run `manifest sync` before trusting reads.

Restart resumes durable cursors and inclusive boundaries, so same-second events may be seen again but verified ingestion remains idempotent.

## Daemon versus serve and the offline mutation queue

The boundary is deliberate:

| Process | Authority | Uses signer | Writes canonical mutations | Durable mutation queue |
| --- | --- | --- | --- | --- |
| `manifest daemon` | Read-side verified index maintenance | No | No | No |
| `manifest serve` | ContextVM mutation arbitration and publication | Yes | Yes | Arbiter outbox/journal only |
| `manifest`/`bd` invocation | Client intent only | Yes, on explicit queue and flush | No | Client queue in `.manifest/mutation-queue.json` |

`manifest serve` does not acquire `index-maintainer.lock` and is unchanged by this work. If its optional hierarchy index points at the same SQLite database, existing SQLite WAL/serialized-writer and row-revision contracts govern coexistence.

**Offline mutation queueing has landed, and the flush boundary is explicit.** An eligible mutation issued with `--queue` is signed and durably stored in the workspace's own client queue; it is published only when an operator runs `manifest queue flush`. See [the offline mutation queue](offline-mutation-queue.md) for eligibility, states, commands, and recovery.

The daemon is deliberately outside that boundary:

- It remains **signer-free**. It never signs, publishes, or republishes a queued request.
- It never **flushes**. A queued mutation leaves the workspace only through an explicit operator command, because publication is a signing decision and a background process must never make one on the operator's behalf.
- It never reads the queue. The queue is client state; the daemon maintains read-side index evidence, which is what later *proves* a flushed mutation materialized.
