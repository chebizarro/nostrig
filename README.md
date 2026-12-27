# Manifest

`Manifest` bridges NIP-34 (git-related) Nostr events and linked Gitea work items with **beads-compatible JSONL projections** for a single repository.

`Manifest` may also be deployed as an **optional single-writer arbiter** for contested queues under NIP-CAS-0006 ("Multi-Writer Task State"). In that opt-in mode, it publishes canonical kind `30900` task state and may use ContextVM kind `25910` for commands. Peer mode is the fleet default and requires no `Manifest` daemon or ContextVM command service.

It gives you a unified local view of work items for a repo:
- Repositories (NIP-34 kind `30617`) → **beads Epics**
- Issues, Pull Requests, and Patches (kinds `1621`, `1618`, `1617`) → **beads Issues** (with type labels)

Output is written to:

- `.beads/issues.jsonl`
- `.beads/epics.jsonl`

in the directory you pass via `--out`.

## What Manifest does

For a target repo (identified by its NIP-34 repository announcement `d` tag):

1. Fetches the repository announcement (kind `30617`)
2. Fetches repository state (kind `30618`, optional)
3. Fetches repo-scoped root items (issues/PRs/patches) via the repo `a` address tag
4. Fetches and resolves status events (kinds `1630`-`1633`) for those root items
5. Converts everything to beads protobuf types
6. Renders JSONL files compatible with `jira-beads-sync` / beads tooling
7. Optionally publishes canonical task fabric events:
   - `30900` `d=task:<id>` task-state events
   - `30000` epic collections
   - optional NIP-34 issue-link events when source metadata is present
8. Pulls canonical `30900` task-state events back into `.beads/issues.jsonl`
9. Publishes `25910` ContextVM `task/claim`, `task/assign`, and `task/update` commands for relay-backed worker dispatch, with optional correlated response waiting

## Installation

### From source (recommended during development)

```bash
git clone https://github.com/chebizarro/nostrig
cd nostrig
make build
./bin/manifest --help
```

### Install from a checkout

The pinned Cascadia Go bindings are included as a local source snapshot, so build
or install from a checkout:

```bash
git clone https://github.com/chebizarro/nostrig
cd nostrig
go install ./cmd/manifest
manifest --help
```

`make install` also installs a deprecated `nostrig` symlink that dispatches to the same binary and command tree.

### Beads compatibility shell (`bd`)

`make build` and `make install` also produce `bd`, a compatibility shell that
runs inventoried Beads 1.0.3 workflows against Manifest. It shares every
application service with `manifest` — it is a translation and rendering layer,
not a second implementation.

Non-goals, stated plainly:

- It is **not** a Beads reimplementation: no Dolt database, no local mutation
  store, no bd on-disk format.
- It is **not** byte-compatible with bd output. Scripts that scrape bd's exact
  text will need adjusting.
- `.beads/issues.jsonl` remains a **projection**, never task authority.
- Commands with no landed Manifest backend (`bd mol bond`, `bd squash`,
  `bd dolt`, ...) fail deterministically with exit 9 and name a native
  alternative rather than pretending to work.

Distributing a binary named `bd` is gated on an unresolved naming/trademark
review; see [docs/legal/bd-binary-name-review.md](./docs/legal/bd-binary-name-review.md).
The full contract is in
[docs/designs/bd-compatibility-contract.md](./docs/designs/bd-compatibility-contract.md).

`go install ...@latest` is not supported while the canonical Cascadia module is
available only from the authenticated ShareGap host. See
[docs/build.md](./docs/build.md) for dependency provenance, quality gates, and
release-image artifacts.

## Usage

Fetch a repo by `d` tag (repo-id). You can optionally specify the repo owner pubkey to disambiguate:

```bash
manifest fetch --repo-id my-repo --owner <hexpubkey> --out .
```

Add relay(s) explicitly (repeat `--relay` as needed):

```bash
manifest fetch \
  --repo-id my-repo \
  --owner <hexpubkey> \
  --relay wss://relay.damus.io \
  --relay wss://nos.lol \
  --out .
```

If no `--relay` flags are provided, `Manifest` uses a small default set and merges them with any `relays` tags found in the repo announcement event.

### Publish canonical task fabric events

`publish` is an explicit bootstrap/import command: it reuses the NIP-34 fetch/conversion pipeline, then publishes initial canonical task-fabric events to the selected relays. It is not a worker mutation path; in a Manifest-managed single-writer deployment, ongoing changes use ContextVM task commands. That mandatory-daemon posture is one deployment mode, not the fleet default described by NIP-CAS-0006. Production deployments should use Signet/NIP-46 signing:

```bash
MANIFEST_ENV=production manifest publish \
  --repo-id my-repo \
  --owner <hexpubkey> \
  --relay wss://relay.example \
  --signer-bunker-url 'bunker://<signer-pubkey>?relay=wss://relay.example&secret=<optional-secret>'
```

The NIP-46 client secret key can be supplied with `--signer-client-secret-key` or `MANIFEST_SIGNER_CLIENT_SECRET_KEY`; if omitted, Manifest generates an ephemeral client key for the session. Raw `--private-key`/`NOSTR_PRIVATE_KEY` remains available only as an explicit local-development fallback and is rejected when `MANIFEST_ENV=production`.

Use `--dry-run` to print generated events as JSONL instead of sending them to relays. If a signer is supplied during dry-run, events are signed before printing:

```bash
manifest publish --repo-id my-repo --owner <hexpubkey> --dry-run
```

### Initialize a local workspace

A strict workspace stores the repository, relays, non-secret signer reference, and workspace-local index path for indexed commands:

```bash
manifest init \
  --repo-addr 30617:<owner-pubkey>:my-repo \
  --relay wss://relay.example
```

From that directory, nested directories, or linked Git worktrees, indexed read commands discover `.manifest/workspace.json` and default their repository/index/relay values from it. Explicit flags still win over environment and workspace configuration. Existing explicit operation outside a workspace remains supported. See [docs/local-daemon.md](./docs/local-daemon.md) for strict configuration, precedence, and worktree-sharing rules.

### Formula and molecule runtime

Strict declarative formulas can be validated, caller-signed/published, listed from the offline index, and cooked into deterministic protos. `manifest molecule pour` creates real root/child tasks and a persistent run; add `--wisp --ttl <duration>` for TTL-bound work. `molecule progress` and `ready` derive results from one indexed proof, while `gate respond`, `promote`, and `burn` use the normal signed ContextVM mutation pipeline. See [the frozen runtime contract](./docs/designs/formula-molecule-runtime-contract.md).

### Sync canonical task state back to beads

`sync` first ingests verified relay events into the SQLite/FTS index, rebuilds and activates a generation, and only after a complete refresh updates the legacy `.manifest/task-cache.jsonl` and `.beads/issues.jsonl` compatibility projections:

```bash
manifest sync \
  --repo-addr 30617:<owner-pubkey>:my-repo \
  --relay wss://relay.example \
  --out .
```

Inside an initialized workspace, `manifest sync` needs no repository, relay, index, or output flags. It acquires the same index-maintainer lock as `manifest daemon`; stop the daemon before an explicit sync. A partial relay/stream refresh records incomplete evidence and leaves compatibility outputs untouched.

By default, the durable compatibility cache is written to `./.manifest/task-cache.jsonl` (override with `--cache`). If that file does not exist but `./.nostrig/task-cache.jsonl` does, Manifest reuses the legacy cache in place for deployment continuity. The relay ledger is the sole source of truth: sync always renders relay state, removes local-only tasks from the rendered projection, and records local divergence as `local_projection_drift` metadata for diagnosis. Local `.beads` edits are never published; the deprecated `sync --push` path returns an error. Use ContextVM task commands for mutations and `migrate` only for an explicit one-time import. Use `--fail-on-conflict` when automation should stop on detected projection drift.

You can also derive the repo address from `--repo-id` and `--owner`, or limit the compatibility projection with repeated `--task-id`. Outside a workspace, sync requires a repository, relay set, and index path from explicit flags or environment. `--relay` falls back to `NOSTR_RELAY`/`NOSTR_RELAYS` for `sync`, `claim`, and `update`. The Gastown projection/dispatch contract is documented in [docs/gastown-integration.md](./docs/gastown-integration.md).

### Keep the local index current

Run the read-side maintainer in the foreground:

```bash
manifest daemon
```

It performs verified recovery and then maintains operations, checkpoints, and memory-entity subscriptions with bounded reconnect backoff. Its loopback health surface defaults to `127.0.0.1:8081` (`/livez`, `/readyz`, `/status`, `/metrics`). This daemon is read-only and never signs, queues, or arbitrates mutations; `manifest serve` remains the separate ContextVM mutation arbiter. Offline mutation queueing is explicitly deferred. See [docs/local-daemon.md](./docs/local-daemon.md).

### Reconcile NIP-34 and Gitea state

`manifest nip34 reconcile` reports drift among canonical tasks, trusted NIP-34
status, and explicitly linked Gitea issues. Add `--repair` to apply the documented
field-authority policy. Stable links use
`--gitea-repo owner/repo --link task-id=issue-number`; the command never
fuzzy-matches or creates issues.

See [docs/nip34-reconciliation.md](./docs/nip34-reconciliation.md) for the trust,
revision, echo-suppression, repair, and field-authority contracts.

### Direct board relay mode

Configure all three values to use the board instead of the ContextVM task path:

| Environment | `.manifest/workspace.json` field |
| --- | --- |
| `MANIFEST_BOARD_RELAY_URL` | `board_relay_url` |
| `MANIFEST_BOARD_OWNER_PUBKEY` | `board_owner_pubkey` |
| `MANIFEST_BOARD_GRANT_PUBKEY` | `board_grant_pubkey` |

Use a WebSocket URL and two distinct hex public keys. Environment overrides
workspace fields. Leave all three unset to keep the existing task path. Use
the existing signer configuration (NIP-46 in production); board mode does not
use a ContextVM recipient, local index or mutation queue.

```sh
manifest task create --task-id example --title "Fix the build" --label role:worker --json
manifest task ready --role worker --json
manifest task get --task-id "$coord" --json
manifest task claim --task-id "$coord" --json
manifest task comment add "$coord" --body "Build now passes" --json
manifest task escalate "$coord" --reason "Needs triage" --json
manifest task escalations --json
manifest task close --task-id "$coord" --reason merged --acceptance-evidence-id "commit:$merge_sha" --json
```

`task escalations` lists open triage requests (exit 7 on incomplete reads).
A foreman answers with `task comment add`, without claiming the task.

Use the task `coordinate` from create/get/ready as `$coord` (short IDs must be
unambiguous). IDs are limited to 30 bytes; `--depends-on` takes full coordinates.
Without `--role`, ready uses the caller's owner-signed role memberships. Escalate
adds a comment labeled `role:foreman`; it does not change the task's role.

A successful claim requires both relay acceptance and a fresh verified grant
for the signer. Its JSON result includes `grant_event_id` and `expires_at`
(Unix seconds). Exit codes: 0 success; 3 claim lost/held; 4 not found; 5 outcome
unconfirmed (get before retrying); 6 relay rejection (reason on stderr);
7 incomplete read (no EOSE). Other task subcommands are not available in board
mode. To run the disposable relay integration test, set
`MANIFEST_BOARD_TEST_RELAY` to the relay binary path.

### Claim a task

Use `manifest task create --type epic` to create a container. Ready lists
(`manifest task ready` and `bd ready`) omit epics and parents with non-terminal
children in the loaded snapshot. Claim step tasks, not epics; new epic claims
are rejected without changing existing claims or assignments.

`claim` publishes a ContextVM intent event (`kind 25910`, method `task/claim`) to dispatch a claim request to a worker or fleet agent:

```bash
manifest claim \
  --task-id repo-abc12345 \
  --recipient <contextvm-recipient-pubkey> \
  --relay wss://relay.example \
  --signer-bunker-url 'bunker://<signer-pubkey>?relay=wss://relay.example'
```

If `--claimer` is omitted and the configured signer can provide a public key, the claimer defaults to that signer pubkey. Use `--dry-run` to inspect the command event without publishing. Add `--wait-response --response-timeout 30s` to subscribe for a scoped ContextVM JSON-RPC response correlated by the signed command event ID or JSON-RPC request ID.

### Assign a task through ContextVM

`assign` publishes a ContextVM intent event (`kind 25910`, method `task/assign`) for assignee changes:

```bash
manifest assign --task-id repo-abc12345 --assignee agent-pubkey --recipient coordinator-pubkey --relay wss://relay.sharegap.net --wait-response
```

### Update a task through ContextVM

`update` publishes a ContextVM intent event (`kind 25910`, method `task/update`) for status/assignee/title/description changes:

```bash
manifest update \
  --task-id repo-abc12345 \
  --recipient <contextvm-recipient-pubkey> \
  --status in_progress \
  --relay wss://relay.example \
  --signer-bunker-url 'bunker://<signer-pubkey>?relay=wss://relay.example' \
  --wait-response
```

### Signing posture

Production task fabric deployments should set `MANIFEST_ENV=production` and configure Signet/NIP-46 with `--signer-bunker-url` or `MANIFEST_SIGNER_BUNKER_URL`. Raw Nostr private keys are accepted only as an explicit local-development fallback via `--private-key` or `NOSTR_PRIVATE_KEY` (hex or `nsec`) and are rejected in production mode.

Every `MANIFEST_*` setting still accepts the matching `NOSTRIG_*` name as a deprecated fallback and emits a one-time warning to stderr. Relay settings remain `NOSTR_RELAY`/`NOSTR_RELAYS` and are unchanged.

### Identifier options

By default, `Manifest` emits **spec-compliant** beads IDs (see [IDENTIFIERS.md](./IDENTIFIERS.md)).

- `--id-format legacy|spec` (default: `spec`)
  - `spec` emits IDs in `<prefix><suffix>` form (prefix includes a trailing `-`).
  - `legacy` preserves the older IDs for compatibility.
- `--id-prefix <raw>` (optional; only meaningful in `spec` mode)
  - The value is normalized (lowercased, `[a-z0-9-]` only, repeated `-` collapsed, max length 8 including trailing `-`).
  - If omitted, a default prefix is derived from the repo `d` tag (with fallbacks).

### Output

After a successful run, you should have:

- `./.beads/issues.jsonl` (issues + PRs + patches)
- `./.beads/epics.jsonl` (one epic representing the repository)

Each JSONL file is newline-delimited JSON objects.

## Identifier formats

`Manifest` supports two ID modes:

- `spec` (default): spec-compliant `<prefix><suffix>` IDs for epics and issues.
- `legacy` (deprecated): preserves older IDs (epic `repo-<slug>`, issue raw Nostr event id hex) for compatibility and migration.

For the exact prefix/suffix rules and reconciliation guidance, see [IDENTIFIERS.md](./IDENTIFIERS.md).

## What gets rendered

### Repo → Epic

The repo announcement (kind `30617`) is converted into a single beads Epic:
- `epic.id`: in `spec` mode (default) `<prefix><suffix>` where:
  - `<prefix>` is repo-scoped (derived from the repo `d` tag by default, or overridden via `--id-prefix`) and ends with `-`
  - `<suffix>` is an 8-character base36 token derived from `sha256(30617:<owner>:<repo>)`

  In `legacy` mode, `epic.id` is `repo-<slug>` (derived from the repo `d` tag).
- `epic.name`: from the repo `name` tag (falls back to `d`)
- `epic.description`: from the repo `description` tag (if present)
- `epic.metadata.custom`: contains nostr/nip34-specific keys like:
  - `nostr.id`, `nostr.pubkey`, `nostr.kind`
  - `nostrig.id_format`, `nostrig.beads_id`, `nostrig.legacy_id`
  - `nip34.repo_id`, `nip34.repo_addr`, `nip34.euc`
  - `nip34.web`, `nip34.clone`, `nip34.relays`, `nip34.maintainers`, `nip34.topics`
  - `nip34.state.*` keys for repo state refs (when kind `30618` is present)

### Issues / PRs / Patches → Issues

Root items are converted into beads Issues:
- kind `1621` → label `issue`
- kind `1618` → label `pr`
- kind `1617` → label `patch`

All existing `t` tags are included as labels too (deduped).

Issue IDs:
- In `spec` mode (default), `issue.id` is `<prefix><suffix>` where `<suffix>` is derived from `sha256(<repoAddr>:<nostr_event_id>)`.
- In `legacy` mode, `issue.id` is the raw Nostr event id hex.

In all modes, `nostr.id` contains the raw Nostr event id, and `nostrig.legacy_id` is emitted to help downstream reconciliation/migration.

## Status mapping (NIP-34 → beads)

NIP-34 status events are mapped as:

- `1630` (Open) → beads `open`
- `1631` (Applied/Merged/Resolved) → beads `closed`
- `1632` (Closed) → beads `closed`
- `1633` (Draft) → beads `open` + add label `draft`

`Manifest` uses deterministic latest-status semantics among events signed by the
repository owner or an announced maintainer. Non-maintainer and invalidly signed
status events never affect task state.

## Development

### Generate protobuf code

You need:
- `protoc` installed
- `protoc-gen-go` installed (`go install google.golang.org/protobuf/cmd/protoc-gen-go@latest`)

Generated protobuf code is checked in under `gen/beads/`. Most users do not need to regenerate it.

If you do regenerate code, keep `protoc-gen-go` and `google.golang.org/protobuf` aligned; running `go mod tidy` will pin the module version.

Then run:

```bash
go generate ./...
```

`go generate` runs the checked-in `//go:generate` directive in `gen/beads/generate.go`.

### Build

```bash
make build
make check
```

See [docs/build.md](./docs/build.md) for the pinned toolchain, standalone Docker
build, SBOM, provenance, and immutable image digest workflow.

### Tests

```bash
make test        # unit + integration tests
make vet         # static analysis
make race        # race detector (with checkptr workaround, see below)
make fuzz-smoke  # short fuzz run over event/ContextVM parsing corpora
make test-full   # check + fuzz smoke + acceptance contract/smoke suites
```

The live three-agent acceptance scenario (disposable Docker relays + local
signer identities) is run separately:

```bash
make acceptance-three-agent
```

Evidence from the most recent run is recorded in
[docs/acceptance/nostrig-crm.md](./docs/acceptance/nostrig-crm.md). The full
test strategy is documented in [docs/testing.md](./docs/testing.md).

#### Known issue: `-race` and checkptr

The pinned `fiatjaf.com/nostr` dependency ships an optimized `unsafe`-based
event serializer that is not checkptr-compatible. Because the race detector
enables checkptr by default, a plain `go test -race ./...` crashes inside that
serializer with a `checkptr` fatal error — this is an upstream
pointer-arithmetic pattern, **not** a data race in Manifest.

Run race tests with checkptr disabled (race instrumentation itself stays fully
enabled), which is what `make race` does:

```bash
go test -race -gcflags=all=-d=checkptr=0 ./...
```

This workaround can be removed once the upstream serializer is made
checkptr-safe or the dependency is replaced. See
[docs/testing.md](./docs/testing.md) for details.

### Install to GOPATH/bin

```bash
make install
```

## Documentation

- [docs/build.md](./docs/build.md) — pinned toolchain, dependency provenance, standalone Docker build, SBOM/provenance, image digests
- [docs/testing.md](./docs/testing.md) — test strategy, fuzzing, race/checkptr compatibility, acceptance harness
- [docs/local-daemon.md](./docs/local-daemon.md) — workspace initialization, worktree sharing, verified sync/daemon operation, health, repair, and offline boundaries
- [docs/agent-cli.md](./docs/agent-cli.md) — stable agent-facing `task`/`queue` CLI contract (JSON schemas, exit codes, revision preconditions)
- [docs/deployment.md](./docs/deployment.md) — hardened deployment, health endpoints (`/livez`, `/readyz`, `/metrics`, `/diagnostics`), backup/restore and recovery runbooks
- [docs/task-state-schema.md](./docs/task-state-schema.md) — canonical kind-`30900` task-state schema v2 and migration rules
- [docs/gastown-integration.md](./docs/gastown-integration.md) — Gastown projection/dispatch contract
- [docs/harbormaster-pstf.md](./docs/harbormaster-pstf.md) — Harbormaster exposure and trusted PSTF quality gates
- [docs/nip34-reconciliation.md](./docs/nip34-reconciliation.md) — NIP-34/Gitea trust, echo suppression, field authority, repair
- [docs/taskflow-migration.md](./docs/taskflow-migration.md) — one-time TaskFlow import
- [docs/acceptance/nostrig-crm.md](./docs/acceptance/nostrig-crm.md) — three-agent live acceptance evidence
- [skills/nostrig-agent/SKILL.md](./skills/nostrig-agent/SKILL.md) — OpenClaw agent workflow skill