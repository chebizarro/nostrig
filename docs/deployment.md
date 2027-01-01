# Deploying `manifest serve` and operating the local read daemon

`manifest serve` consumes ContextVM kind `25910` task intents addressed to its signer and materializes canonical kind `30900` task state. Production mode requires Signet/NIP-46 bunker signing and rejects raw Nostr private keys.

`manifest daemon` is not a smaller mutation service. It is a foreground, signer-free read-side maintainer for a workspace SQLite index. It has separate health semantics and no command journal, publication outbox, offline mutation queue, service unit, or daemonization behavior. See [local-daemon.md](local-daemon.md) for its runbook.

## Fleet placement

Run one active instance on **edge-01**. It is the preferred Cascadia placement because it is an always-on edge service near the fleet relay. Keep **max** as the cold recovery target. Never run both against the same recipient identity; the failover procedure below requires fencing the old primary first.

The default relay is `wss://relay.sharegap.net`. Scope each instance to one or more canonical repository addresses (`30617:<owner-pubkey>:<repo-id>`). With selectors configured, task creation must name an allowed `repo_addr`; later task mutations are accepted only when the existing `30900` state belongs to an allowed repository.

## Signet provisioning

Use `signetctl` and the Signet operations documentation to provision a dedicated `manifest-serve` identity, authorize its NIP-46 operations, and obtain its bunker URL. This runbook intentionally does not duplicate the Signet enrollment procedure.

Signet's identity policy must use a persistent, writable policy file on its
durable data volume (for example `policy_file = /data/policies.ini`). A policy
installed into an in-memory store authorizes the initial session but disappears
on restart, after which Signet correctly denies reconnects with
`policy.identity_missing`. Prove stop/start reconnect and signing before
declaring the bunker production-ready.

Store only these deployment values:

- `MANIFEST_SIGNER_BUNKER_URL`: the bunker's address, `bunker://<bunker public key>?relay=<relay>`, **without** a `secret=` parameter. It is not a secret; a URL that carries one is refused.
- A stable NIP-46 **client** secret key, either in `MANIFEST_SIGNER_CLIENT_SECRET_KEY` or in a file named by `MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE`.
- For a client key the bunker has not paired yet: the one-time connect secret, in `MANIFEST_SIGNER_CONNECT_SECRET` or in a file named by `MANIFEST_SIGNER_CONNECT_SECRET_FILE` (same file rules as the client key). With Signet that is what `signetctl reissue-connect <identity> --out <file>` writes. The first start pairs the client key; Signet accepts a paired client's own spent secret, so the value may stay in place across restarts. It requires the stable client key.

Never provision `NOSTR_PRIVATE_KEY` in production. `MANIFEST_ENV=production` rejects it.

Create a fail-closed caller ACL before starting the service. The file is required
in every environment; there is no permissive production default. Start from
`config/manifest-acl.example.json`, replace every placeholder pubkey and repository
address, and validate that each worker, dispatcher, maintainer, and reviewer has
only the methods and repositories it needs. Do not grant a wildcard administrator
role to an agent identity.

Quality projection is fail-closed. Configure the PSTF/Harbormaster signer
pubkeys with `MANIFEST_QUALITY_AUTHORS` (comma-separated) or repeatable
`--quality-author` flags and bind them to one project with
`MANIFEST_QUALITY_PROJECT` or `--quality-project`. Only valid
`pstf.status.gate.v1` kind 30315 and
`pstf.audit.gate_decision.v1` kind 4903 events signed by those identities are
accepted. If the ACL sets `close_policy.require_quality`, startup fails without
at least one trusted quality author. See `docs/harbormaster-pstf.md`.

## Docker Compose

Create the configuration and client-secret file on edge-01:

```bash
cat > .env <<'EOF'
NOSTR_RELAY=wss://relay.sharegap.net
MANIFEST_REPO_ADDRS=30617:<owner-hex>:<repo-id>
MANIFEST_QUALITY_AUTHORS=<pstf-signer-pubkey-hex>
MANIFEST_QUALITY_PROJECT=<pstf-project>
MANIFEST_SIGNER_BUNKER_URL=bunker://<signer-pubkey>?relay=wss://relay.sharegap.net
MANIFEST_SIGNER_CLIENT_SECRET_FILE=./secrets/manifest_signer_client_secret_key
MANIFEST_ACL_FILE=./config/manifest-acl.json
EOF

install -d -m 0700 secrets
umask 077
printf '%s\n' '<nip46-client-secret-hex>' > secrets/manifest_signer_client_secret_key
sudo chown 65532:65532 secrets/manifest_signer_client_secret_key
sudo chmod 0400 secrets/manifest_signer_client_secret_key
install -d -m 0700 config
install -m 0400 /path/to/reviewed/manifest-acl.json config/manifest-acl.json
sudo chown 65532:65532 config/manifest-acl.json

docker compose config
test "$(stat -c '%u:%g %a' config/manifest-acl.json)" = "65532:65532 400"
docker compose run --rm --no-deps --entrypoint /bin/sh manifest-serve -c 'test -r "$MANIFEST_ACL_FILE"'
docker compose up -d --build
docker compose ps
```

`docker-compose.yml` sets `MANIFEST_ENV=production`, runs as UID/GID 65532 with no capabilities and a read-only root filesystem, mounts the caller ACL and client key mode `0400`, persists state and the instance lock in the `nostrig-state` volume, and gates container health on the authoritative `/readyz` endpoint. The legacy volume name is intentionally retained so upgrades preserve existing state. Multiple repository addresses may be comma-separated in `MANIFEST_REPO_ADDRS`.

All `MANIFEST_*` variables accept their matching `NOSTRIG_*` names as deprecated fallbacks with a one-time stderr warning. `NOSTR_RELAY` and `NOSTR_RELAYS` are unchanged.

Useful checks:

```bash
docker compose logs -f manifest-serve
docker compose exec manifest-serve wget -q -O - http://127.0.0.1:8080/livez
docker compose exec manifest-serve wget -q -O - http://127.0.0.1:8080/readyz
docker compose exec manifest-serve wget -q -O - http://127.0.0.1:8080/diagnostics
```

## systemd template (bare metal)

Install the binary and template, then create an instance named `fleet`:

```bash
sudo install -m 0755 ./manifest /usr/local/bin/manifest
sudo install -m 0644 deploy/systemd/manifest-serve@.service /etc/systemd/system/manifest-serve@.service
sudo install -d -m 0750 /etc/manifest
sudo sh -c 'cat > /etc/manifest/fleet.env' <<'EOF'
MANIFEST_REPO_ADDRS=30617:<owner-hex>:<repo-id>
MANIFEST_QUALITY_AUTHORS=<pstf-signer-pubkey-hex>
MANIFEST_QUALITY_PROJECT=<pstf-project>
MANIFEST_SIGNER_BUNKER_URL=bunker://<signer-pubkey>?relay=wss://relay.sharegap.net
EOF
sudo chmod 0600 /etc/manifest/fleet.env
sudo install -m 0600 /path/from/signet/manifest-client-secret /etc/manifest/fleet.signer-client-secret
sudo install -m 0600 /path/to/reviewed/manifest-acl.json /etc/manifest/fleet.acl.json
sudo systemctl daemon-reload
sudo systemctl enable --now manifest-serve@fleet
```

### Migrating an existing `nostrig-serve@` instance

The deprecated `nostrig-serve@.service` unit has been removed. It was a verbatim
copy of `manifest-serve@.service` — the same fourteen hardening directives — and
kept only two things of its own: the unit *name* and its legacy `/etc/nostrig/`
credential and `/var/lib/nostrig-<i>` state paths. The binary name and the
`NOSTRIG_*` environment variables are already handled without it (the
`nostrig`→`manifest` symlink and `envutil`'s one-warning `NOSTRIG_*` fallback),
so a fresh install needs nothing here. An **existing** `nostrig-serve@<i>`
install, however, still points at the legacy paths, and neither the binary
symlink nor a systemd `Alias=` remaps them: starting `manifest-serve@<i>` as-is
would read `/etc/manifest/<i>.*` and a fresh, empty `/var/lib/manifest-<i>`,
silently losing the outbox. Migrate one of two ways before removing the old
unit.

**Preferred — move the state and credentials to the current locations:**

```bash
sudo systemctl disable --now nostrig-serve@<i>
sudo install -d -m 0750 /etc/manifest
sudo mv /etc/nostrig/<i>.env             /etc/manifest/<i>.env
sudo mv /etc/nostrig/<i>.acl.json        /etc/manifest/<i>.acl.json
sudo mv /etc/nostrig/<i>.signer-client-secret /etc/manifest/<i>.signer-client-secret
# Both units set DynamicUser=yes alongside StateDirectory=, so systemd keeps
# the real state under /var/lib/private/ and leaves /var/lib/nostrig-<i> as a
# symlink to it. Move the private directory, not the link: `mv` on the symlink
# would rename only the link, systemd would then replace it and create an empty
# state directory, and the service would start healthy with an empty outbox
# while the queued events sat orphaned in /var/lib/private/nostrig-<i>.
sudo mv /var/lib/private/nostrig-<i> /var/lib/private/manifest-<i>  # outbox.json, commands.json, instance.lock
sudo rm -f /var/lib/nostrig-<i>                                     # stale symlink; systemd recreates it
sudo rm -f /etc/systemd/system/nostrig-serve@.service
sudo systemctl daemon-reload
sudo systemctl enable --now manifest-serve@<i>
```

**Alternative — keep the legacy paths in place** with a drop-in override, if a
file move is not yet acceptable. The empty assignments reset the unit's
list-valued directives before re-adding the legacy values:

```ini
# /etc/systemd/system/manifest-serve@.service.d/legacy-nostrig-paths.conf
[Service]
EnvironmentFile=
EnvironmentFile=/etc/nostrig/%i.env
LoadCredential=
LoadCredential=manifest_acl:/etc/nostrig/%i.acl.json
LoadCredential=manifest_signer_client_secret_key:/etc/nostrig/%i.signer-client-secret
StateDirectory=
StateDirectory=nostrig-%i
ExecStart=
ExecStart=/usr/local/bin/manifest serve --observability-addr 127.0.0.1:8092 --outbox-path /var/lib/nostrig-%i/outbox.json --instance-lock /var/lib/nostrig-%i/instance.lock
```

After either path, verify with `systemctl status manifest-serve@<i>` and confirm
`manifest outbox status --path <state>/outbox.json` shows the recovered queue.

The unit defaults `NOSTR_RELAY` to the fleet relay, loads both the reviewed ACL
and client key through systemd credentials from their root-only files under
`/etc/manifest`,
restarts on failure, persists the signed-event outbox in
`/var/lib/manifest-fleet/outbox.json`, and waits for authoritative readiness at
`http://127.0.0.1:8092/readyz` before startup completes.

```bash
systemctl status manifest-serve@fleet
journalctl -u manifest-serve@fleet -f
curl --fail http://127.0.0.1:8092/livez
curl --fail http://127.0.0.1:8092/readyz
```

## Health, readiness, metrics, and diagnostics

The CLI loopback observability listener defaults to `127.0.0.1:8080`; the fleet
systemd unit uses `127.0.0.1:8092` to avoid Bahia's edge-01 listener. It can be
changed with `--observability-addr`. `/livez` reports only process/runtime
event-loop liveness. `/readyz` returns HTTP 503 until Signet responds, the
required non-circuit-open relay quorum is connected, initial durable-journal
backfill finishes, state directories pass a write probe, and the outbox is
below `--outbox-critical-threshold`.

`/metrics` exposes Prometheus text counters and latency histograms for processed and published events, conflicts, authorization denials, retries, dead letters, replays, and outbox depth. `/diagnostics` is JSON and includes readiness checks plus the last successfully processed and published event IDs/timestamps; relay credentials, query strings, and non-root paths are redacted. Keep all four endpoints host-local or behind authenticated operator access.

### Read-side daemon health is separate

`manifest daemon` defaults `--health-addr` to `127.0.0.1:8081` and exposes `/livez`, `/readyz`, `/status`, and `/metrics`. Its liveness is only the foreground supervisor heartbeat. Its readiness instead requires a healthy current SQLite index, an active generation, complete coverage without gaps/missing seed/pending parents, and every configured relay/stream subscription connected. A relay outage therefore makes daemon readiness return 503 without making liveness fail.

Daemon status uses schema `manifest.daemon-status.v1`, hashes workspace/index paths, reports only whether a signer reference is configured, and redacts relay credentials, queries, fragments, and non-root paths. It does not expose the arbiter's Signet/quorum/outbox checks; conversely, `manifest serve` readiness does not attest that a workspace read index is current.

Do not bind either observability listener to a public interface. The defaults are intentionally loopback-only; if remote monitoring is required, retain loopback binding and use an authenticated, encrypted operator proxy. No systemd/launchd/Compose unit is provided for `manifest daemon` in this phase: supervisors may run the foreground command, but must preserve its workspace and shared `index-maintainer.lock` semantics.

## Relay quorum and outbox recovery

Use `--ledger-relay` for authoritative relays and `--mirror-relay` for optional copies. `--relay-ack-quorum` counts only ledger-relay acknowledgements; when it is zero, every configured ledger relay is required. Mirror failures never turn an otherwise quorate write into a command failure, but the signed event remains queued until every target acknowledges it or reaches `--relay-retry-attempts`.

The outbox drains immediately when `manifest serve` restarts. Each retry republishes the original signed event ID and skips relays that already acknowledged it. Inspect pending and dead-lettered entries, then return selected or all dead letters to the retry queue with:

```bash
STATE=/var/lib/manifest-fleet
manifest outbox status --path "$STATE/outbox.json" --journal-path "$STATE/commands.json"
manifest outbox bundles --path "$STATE/outbox.json"
manifest outbox list --path "$STATE/outbox.json"
manifest outbox dlq --path "$STATE/outbox.json"
manifest outbox journal --journal-path "$STATE/commands.json"
manifest outbox retry --path "$STATE/outbox.json" <event-id-or-bundle-id>
manifest outbox retry --path "$STATE/outbox.json" # retry all DLQ entries
```

`list` and `dlq` include bundle/stage progress; `bundles` includes retained
quorum receipts after delivered entries leave the queue. `journal` shows the
recoverable command phase and the same bundle counters. A completed command may
briefly remain recoverable with `bundle_released: false`; restart cleanup is
idempotent and records the release before removing it from recovery.

The service publishes each relay attempt with a bounded timeout, exponential backoff with jitter, and a per-relay circuit breaker. Configure these with the `serve --help` retry, timeout, and circuit flags.

## Dual-write migration and cutover

The runtime authority is selected at serve time with `--mode` (env
`MANIFEST_MODE`). It takes one of four ordered stages:

| `--mode` | V3 prepared? | V3 published? | Client read/write authority |
|---|---|---|---|
| `legacy` (default) | no | no | V2 only (pre-cutover) |
| `shadow` | yes | no | V2; V3 prepared and compared, nothing published |
| `dual-write` | yes | yes | V2 compatibility; every ACK proves the V3/V2 bundle |
| `v3-authoritative` | yes | yes | V3 checkpoints; kind-30900 still published for old clients |

`--dual-write` is a **deprecated alias** for `--mode=dual-write` and prints a
removal notice; set `--mode` or `--dual-write`, never both. The default is
`legacy`, so an unconfigured upgrade changes nothing.

Any engaged mode (`shadow`, `dual-write`, `v3-authoritative`) needs
`--materializer-state-path`, frozen protocol/materializer versions, sorted
migration capabilities, and one pinned `--v3-policy-reference` per served
repository. The publishing modes (`dual-write`, `v3-authoritative`) additionally
need one persistent generation of `outbox.json` and `commands.json`. Startup
fails closed if any required path, version, capability, or policy reference is
invalid for the selected mode.

**Move one stage at a time.** A fleet promotes `legacy → shadow → dual-write →
v3-authoritative` and rolls back along the same line, one adjacent step per
restart. Pass `--from-mode <last-served-mode>` (env `MANIFEST_FROM_MODE`) on the
next boot; startup refuses a non-adjacent jump (for example `legacy` straight to
`v3-authoritative`) so no observation window is skipped. The three durable state
files are preserved verbatim across a mode change, which is what makes each
adjacent step lossless.

Before each promotion take a cold backup and require `manifest outbox status` to
show no recoverable command, workflow error, DLQ entry, or retained bundle.
Per-stage moves and their rollbacks:

- **legacy → shadow** / **shadow → legacy.** Shadow prepares each mutation and
  asserts strict V2/V3 equivalence but publishes nothing and mutates no
  authoritative state; a mismatch surfaces as a command error to observe.
  Rollback is simply restarting in `legacy` (disable the canary) -- V2 is
  untouched.
- **shadow → dual-write** / **dual-write → shadow.** Enable the durable outbox
  and command journal. Before any V3 operation quorum, rollback is: stop, restore
  the three files from one backup, restart in `shadow` (or `legacy`). After an
  operation has reached quorum, rollback may **not** discard it or acknowledge a
  V2-only result -- stop writers and complete/reconcile the same immutable bundle
  until all journals are `complete` and bundles released.
- **dual-write → v3-authoritative** / **v3-authoritative → dual-write.** Promote
  only after a clean observation window (no shadow mismatch, reconciliation stop,
  unexplained DLQ entry, unreleased completed bundle, or V2 projection
  discrepancy). In `v3-authoritative` a mutation against a task that has no V3
  checkpoint is refused fail-closed rather than falling back to its V2 base.
  Rollback to `dual-write` is a controlled cutback to the last verified V3
  checkpoint and exact replay basis, then replay of accepted operations and
  regeneration of V2; it never restores V2 alone. Read-only task queries remain
  V2-backed for now (tracked as the read half of the cutover), so keep old-client
  support enabled.

The complete gate, rollback matrix, canary list, and evidence checklist are in
[the dual-write runtime contract](./designs/dual-write-runtime-contract.md).

## Coordination policy and authority rotation

Configure policy relays for every served repository and publish a strict,
owner-signed kind-30910 `RepositoryPolicy` entity. A coordinated repository must
name **exactly one** entry in `coordination.authorities`, and it must be the
service signer; startup fails closed when a configured coordinated repository
names another authority, or when it names two or more (see
[coordination epoch safety](./designs/v3-coordination-contract.md#coordination-epoch-safety)).
Configuring a second coordinator for one epoch is refused rather than tolerated:
the optional `coordination.epoch_policy` values `threshold` and `election` are
reserved names with no implementation in this revision, so declaring one also
fails closed. Rotation is therefore always sole-authority to sole-authority. The local ACL
remains a deny/worker-identity overlay and cannot grant coordination authority.
An eventual repository lists no authorities and returns only unsafe candidates.
A missing, malformed, partially queried, or expired-current policy is unresolved
and publishes nothing.

Operate one active coordinator for a repository/authority identity. The host
instance lock prevents overlap only on one filesystem; it is not cross-host
leader election. Fence the old host before failover. Before adding, changing, or
removing an authority, inspect `manifest outbox status`, `bundles`, and `journal`.
Pending claim bundles retain the policy revision recorded at preparation and
must complete with their original signed event IDs. Only subsequent claims use
the newer current policy. Do not delete a quorate request/grant or restore V2
alone during rollback.

After rotation, run a three-worker canary against one disposable task: exactly
one caller must receive a confirmed grant and both losers must name that same
grant/lease in structured conflicts. Verify restart recovery with no second
grant, then release or allow the canary lease to expire. Full invariants and the
transition/rollback contract are frozen in the
[V3 coordination contract](./designs/v3-coordination-contract.md).

## Image promotion and verification

CI builds an OCI image with SBOM and provenance, scans both the archive and the pushed digest for unfixed high/critical vulnerabilities, and only publishes from `master`. Published images use the commit SHA tag and are signed keylessly with GitHub OIDC:

```text
ghcr.io/chebizarro/nostrig:<git-sha>@sha256:<digest>
```

Deploy by digest, not by a mutable tag. Before promotion, verify the signature and attestations against this repository's workflow identity:

```bash
IMAGE=ghcr.io/chebizarro/nostrig@sha256:<digest>
cosign verify \
  --certificate-identity-regexp '^https://github.com/chebizarro/nostrig/.github/workflows/ci.yml@refs/heads/master$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  "$IMAGE"
cosign verify-attestation --type spdxjson \
  --certificate-identity-regexp '^https://github.com/chebizarro/nostrig/.github/workflows/ci.yml@refs/heads/master$' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  "$IMAGE"
```

## Graceful shutdown and the single-active guard

The CLI handles `SIGINT` and `SIGTERM` through its root context. Cancellation stops the relay subscription, stops the observability listener, closes relay pools, and leaves any unacknowledged signed event in the durable outbox. Compose and systemd allow 30 seconds before forcing termination. Always use `docker compose stop` or `systemctl stop`; do not send `SIGKILL` during normal operations.

Production launchers pass `--instance-lock` inside the persistent state directory. The process takes a non-blocking exclusive lock before connecting to Signet, so a second process sharing that state directory fails closed. This prevents duplicate local instances and accidental Compose/systemd overlap on one host.

The lock is not a cross-host lease. Until the compare-and-set work provides a safe distributed leader/claim primitive, enforce **one enabled host per Signet identity**: edge-01 is enabled and max is stopped/disabled. Never start max until edge-01 is confirmed stopped and its subscription drained. Full automatic leader election remains deferred to the CAS work.

Note that this is the *only* layer of the single-active guarantee that rests on
operator discipline. Signed policy refuses a second coordination authority, the
instance lock refuses a second process on one filesystem, and the durable
compare-and-swap at each write site refuses a second writer even when both
processes passed their preflight check. What none of them can refuse is a second
host holding the same key on its own filesystem, which is why the rule above is
a rule. [Coordinator mutation exclusion](./designs/coordinator-mutation-exclusion.md)
records which layer buys what, what silently breaks if this rule is violated, and
why the remaining gap belongs to the coordination-authority decision rather than
to a new distributed lock.

## State inventory, backup, and restore

Keep all host state under one protected state directory. Dual-write writes
`outbox.json`, `commands.json`, and `materializer-state.json`; cursor files should
use `cursor.json` when enabled. A sync cache should be placed at
`task-cache.jsonl` (pass `manifest sync --cache <state-dir>/task-cache.jsonl`).
Back up the whole directory so journal, exact materializer state, cursor, cache,
outbox, and instance-lock metadata cannot be accidentally split across
generations. Never restore one of the three dual-write files without the others.
The lock file itself has no recovery value.

Create a cold Compose backup on the active host:

```bash
set -eu
CONTAINER=$(docker compose ps -q manifest-serve)
STATE=$(docker inspect --format '{{range .Mounts}}{{if eq .Destination "/var/lib/manifest"}}{{.Source}}{{end}}{{end}}' "$CONTAINER")
docker compose stop -t 30 manifest-serve
sudo tar --numeric-owner -C "$STATE" \
  --exclude=instance.lock -czf "manifest-state-$(date -u +%Y%m%dT%H%M%SZ).tgz" .
sha256sum manifest-state-*.tgz
docker compose up -d manifest-serve
```

For systemd, stop `manifest-serve@fleet`, archive `/var/lib/manifest-fleet` with the same `tar --numeric-owner` pattern, hash the archive, and restart the unit. Store backups encrypted with the fleet backup service; the state files contain task data but must never contain the Signet client secret. Back up after deployment changes and at least daily. Retain the last seven daily and four weekly archives.

Restore only while the target is stopped:

```bash
# Compose: derive STATE as above before stopping.
docker compose stop -t 30 manifest-serve
sudo find "$STATE" -mindepth 1 -maxdepth 1 -exec rm -rf -- {} +
sudo tar --numeric-owner -C "$STATE" -xzf manifest-state-<timestamp>.tgz
sudo chown -R 65532:65532 "$STATE"
sudo chmod 0700 "$STATE"
sudo find "$STATE" -type f -exec chmod 0600 {} +
test ! -e "$STATE/instance.lock" || sudo rm -f "$STATE/instance.lock"
manifest outbox list --path "$STATE/outbox.json"
docker compose up -d manifest-serve
```

For systemd use `/var/lib/manifest-fleet`, preserve root ownership (the unit's `StateDirectory` ACL/ownership is managed by systemd), then start `manifest-serve@fleet`. Validate JSON files with `jq empty`, validate each cache JSONL record with `jq -e .`, inspect the outbox, and confirm relay state before accepting commands. If a journal or cursor is absent because that store has not yet been enabled, record that fact in the drill log rather than creating an empty placeholder.

## edge-01 primary and max recovery

Normal state:

- edge-01: `manifest-serve@fleet` enabled and active, owns the production Signet identity.
- max: identical binary digest and non-secret configuration installed, unit disabled and stopped.
- Both hosts: root-owned `/etc/manifest/fleet.env` mode `0600`; independently provisioned copy of the same Signet client credential at `/etc/manifest/fleet.signer-client-secret` mode `0600`.
- Backup archive and its SHA-256 digest available to both hosts through encrypted fleet backup storage.

Planned failover to max:

1. Stop edge-01 with the 30-second grace period and confirm the process is gone.
2. Confirm edge-01 no longer has a relay subscription and record the last handled event/cursor and outbox status.
3. Take and hash a final cold backup; transfer it over the approved encrypted channel.
4. On max, verify the deployed image signature/digest, restore state, validate all state files, and confirm the unit is disabled before the restore.
5. Start (do not yet enable) `manifest-serve@fleet` on max. Confirm the local instance lock is held, Signet connects, the outbox drains, and expected relay state is readable.
6. Exercise one reversible canary command. If successful, enable the max unit and record max as temporary primary in Bahia.
7. Keep edge-01 stopped until failback completes.

Unplanned edge-01 loss follows the same sequence using the newest verified backup. Before starting max, fence edge-01 at the host/power or network layer so it cannot return and reconnect with the same identity. If fencing cannot be proven, do not start max.

Fail back by stopping and backing up max, fencing max, restoring the final archive to edge-01, verifying the identical image digest/configuration, starting edge-01, executing the canary, updating Bahia, and only then disabling max again.

## Restore and failover drills

Run a restore drill monthly and after any state-schema change:

1. Restore the latest backup into an isolated disposable directory or host with relay publishing blocked.
2. Verify the archive checksum, ownership/modes, JSON/JSONL parsing, outbox inspection, and expected journal/cursor/cache counts.
3. Start with a disposable identity and test relay, confirm recovery, then destroy the drill state.
4. Record backup ID, image digest, start/end time, checks performed, RTO, data-loss window, and follow-up issues.

Run a controlled edge-01 to max failover and failback quarterly using the procedure above. The pass criteria are: only one production identity connection at every point, forced duplicate start rejected by the instance lock, no corrupt state, outbox eventually empty or explicitly accounted for, one successful canary on each promoted host, and Bahia reflecting the active host. Abort and fence both instances if identity overlap is observed.

## Bahia service registration

Register with Bahia's signer-first ContextVM convention. `deploy/bahia/service-create.json` is the JSON-RPC content template; publish it as kind `25910`, addressed to the Bahia service pubkey, with `method=service/create`, `service=nostrig`, and an idempotent `d=service-create:nostrig` tag. Require relay `OK` and the correlated success result, then verify the service through Bahia's read model.

After creation, record the edge-01 Compose project or `manifest-serve@fleet` unit as the active runtime and max as the cold recovery target. Runtime metadata must include the immutable image digest, relay/repository selectors, restart/stop commands, state directory, liveness/readiness endpoint checks, and Signet credential owner. Bahia may reference `/etc/manifest/fleet.signer-client-secret` as host-managed metadata but must never ingest or render its value.

## Local smoke test

Use a disposable local Nostr relay (the commands below assume `ws://127.0.0.1:7777`), two disposable development keys, and a Nostr inspection CLI such as `nak`. Raw keys are permitted only because `MANIFEST_ENV` is not production.

```bash
export RELAY=ws://127.0.0.1:7777
export SERVER_SK=<64-character-hex-development-key>
export CLIENT_SK=<different-64-character-hex-development-key>
export SERVER_PK=$(nak key public "$SERVER_SK")

go build -o ./manifest ./cmd/manifest
NOSTR_RELAY="$RELAY" NOSTR_PRIVATE_KEY="$SERVER_SK" \
  ./manifest serve --repo-addr 30617:local-owner:smoke --observability-addr 127.0.0.1:8080 &
SERVE_PID=$!

NOSTR_RELAY="$RELAY" NOSTR_PRIVATE_KEY="$CLIENT_SK" ./manifest create \
  --task-id smoke-1 --title 'Smoke task' \
  --repo-addr 30617:local-owner:smoke --recipient "$SERVER_PK"
NOSTR_RELAY="$RELAY" NOSTR_PRIVATE_KEY="$CLIENT_SK" ./manifest update \
  --task-id smoke-1 --status in_progress --priority P1 --recipient "$SERVER_PK"

nak req -k 30900 -d task:smoke-1 "$RELAY"
kill "$SERVE_PID"
```

The returned `30900` event should have `d=task:smoke-1` and show the updated status/priority in its task payload. The in-process materialization assertion is also covered by:

```bash
go test ./internal/taskfabric -run TestTaskCreateUpdateDeleteIntentRoundTrip -v
```

## Notification-coordinator identity: Signet policies.toml and key ceremony

The notification daemon decrypts sealed preference documents through a decrypter backed by a NIP-46 bunker. The coordination authority itself must run behind Signet with a restrictive, enforced method policy so that the daemon can call `nip44_decrypt` and `get_public_key` — and nothing else. This section documents the identity provisioning, Signet policy configuration, client key deployment, boot verification, and Frostr readiness gates for that coordination identity. It implements §2.1 and §2.2 of [the notification architecture correction memo](designs/notification-architecture-correction.md) (bead B7).

### Identity provisioning

Use `signetctl` to provision a dedicated identity for the notification-coordinator daemon. This identity is distinct from the `manifest-serve` identity described above; they must use separate Signet identities and separate client keys.

```bash
signetctl provision notify-coordinator
```

Record the returned `bunker://` URL and identity pubkey. The `bunker://` URL must **not** include a `secret=` query parameter — Signet's management protocol uses the persistent client key for reconnection, and inline secrets defeat per-client method policy enforcement and stable identity binding.

### Signet policies.toml entry

Create a Signet policy identity for the coordination authority. Signet's policy engine uses TOML sections keyed by identity nickname. The policy file lives on Signet's durable data volume (e.g. `/data/policies.toml`; set `policy_file = /data/policies.toml` in Signet's `signet.conf` under `[policy_defaults]`). The daemon re-reads it on `SIGHUP` without restart.

**Worker daemon entry** — scoped to `nip44_decrypt` and `get_public_key` only:

```toml
[notify-coordinator]
# Allow only the daemon's stable client pubkey
allow_clients = "<daemon-client-pubkey-hex>"

# nip44_decrypt opens sealed preferences; get_public_key verifies pin == bunker key
allow_methods = "nip44_decrypt,get_public_key"

# No signing, no other methods
deny_methods = "sign_event,nip44_encrypt,nip04_encrypt,nip04_decrypt,get_relays"

# No event kinds — this identity signs nothing
allow_kinds = ""
deny_kinds = "*"

default = "deny"
```

**Admin entry** — permits `sign_event` for grant, revocation, and rotation kinds. This is a separate client identity used by the operator, not the daemon:

```toml
[notify-coordinator-admin]
allow_clients = "<admin-client-pubkey-hex>"

# sign_event and get_public_key only; the kinds restriction limits what can be signed
allow_methods = "sign_event,get_public_key"

# Restrict to coordination policy kinds (30910) and notification-specific admin kinds
allow_kinds = "30910"

deny_methods = "nip44_decrypt,nip44_encrypt,nip04_encrypt,nip04_decrypt,get_relays"
deny_kinds = ""
default = "deny"
```

The daemon entry is the scoped authority described in the correction memo (§2.1). A compromised daemon process can use the bunker as an oracle for an owner's seal to **this** coordinator while the compromise lasts, but Signet's per-call audit and the rate limit make that observable and slow. The egress-only scope (correction memo §3) shrinks the set of owners whose seals the daemon ever opens.

### Client key generation and deployment

The notification daemon's NIP-46 client key must be **stable across restarts**. Signet binds its policy to the client pubkey; a fresh `Generate()` per boot would appear as an unknown client and be denied.

Generate a persistent client secret key:

```bash
openssl rand -hex 32 > notify-coord-client.key
chmod 0400 notify-coord-client.key
```

Never embed the key in environment variables, image layers, or compose files. Mount it through Compose secrets or systemd `LoadCredential=`:

```yaml
# docker-compose.yml (addition)
secrets:
  notify-coord-client-key:
    file: ./secrets/notify-coord-client.key
services:
  manifest-serve:
    secrets:
      - notify-coord-client-key
    environment:
      - MANIFEST_COORDINATOR_CLIENT_SECRET_KEY_FILE=/run/secrets/notify-coord-client-key
```

### Daemon configuration

The coordination decrypter capability is selected through the coordinate reference scheme. In deployment configuration:

```bash
# Bunker URL for the notification-coordinator Signet identity (no secret= parameter)
MANIFEST_COORDINATOR_BUNKER_URL=bunker://<notify-coordinator-pubkey>?relay=wss://relay.sharegap.net

# Stable client key path — must survive container restart
MANIFEST_COORDINATOR_CLIENT_SECRET_KEY_FILE=/run/secrets/notify-coord-client-key
```

When `MANIFEST_COORDINATOR_BUNKER_URL` is a `bunker://` URL and `MANIFEST_COORDINATOR_CLIENT_SECRET_KEY_FILE` is set, the daemon uses the `BunkerCoordinatorDecrypter` path. The `env:` and `https://` schemes remain for development and deprecated HTTP decrypter access respectively. Boot fails closed if the `bunker://` URL contains an inline `secret=` parameter.

### Boot sequence verification

At startup, after the coordination policy projection resolves (§1.3 of the correction memo), the daemon connects the bunker and performs these checks in order. Any failure refuses boot:

1. **Key match.** Call `get_public_key` and require the result to equal the pinned coordination authority pubkey from the resolved policy. This is the split-key check: a bunker holding a different key is a misconfiguration, not a tolerance.
2. **Negative-capability canary.** Ask the bunker to `sign_event` a canary event of a kind no Manifest verifier accepts (content is fixed, non-authorizing, and discarded in-process). The daemon **refuses to boot** if the bunker signs it. This proves the operator configured the deny-`sign_event` policy rather than trusting that they did. Skippable in development with `--skip-coordinator-canary`; the flag is rejected with `MANIFEST_ENV=production`.
3. **Bunker relay log.** Record the bunker's advertised relay set and the daemon client pubkey in the structured boot log. No key material is logged.

The canary check exists because Signet's default for a missing `policies.toml` identity is `default = "allow"`. Relying on an operator to remember a deny entry without proof is fragile; the canary provides that proof automatically.

### Post-deployment verification

1. Observe the daemon boot log for the `canary_passed` and `key_match_verified` messages.
2. Verify `signetctl logs` or the Signet audit output shows `nip44_decrypt` calls from the daemon's client pubkey, and **no** `sign_event` or connection-denied entries.
3. Confirm `manifest inbox` CLI commands produce expected delivery output — a silent failure after deployment often means the decrypter cannot open seals (wrong client key, missing policy, or relay connectivity).
4. Rotate the policy identity: stop the daemon, temporarily change the `policies.toml` `deny_methods` to include `nip44_decrypt`, restart, and confirm the daemon refuses to boot with a clear policy-denial message. Revert and verify recovery.

## Frostr readiness checklist

Frostr (Flexible Round-Optimized Schnorr Threshold Signatures) can front the coordination root key behind a NIP-46 bunker without any Manifest code changes — a FROST group key is an ordinary x-only secp256k1 public key, and `bunker://` speaks standard NIP-46. The deployment swaps the `MANIFEST_COORDINATOR_BUNKER_URL` to a Frostr-aware bunker and leaves Manifest untouched.

However, Frostr introduces maturity, operational, and security gates that must be met before the swap. This checklist tracks those gates using the criteria from §2.2 of the correction memo.

### Gate 1: FROSTR v2 ships without the alpha warning

As of 2026-09-10, the FROSTR GitHub org banner states: *"FROSTR is still alpha software. You should not be using it yet for real keys or production workflows. V2 is coming soon."*

- [ ] FROSTR v2 is released with the alpha banner removed.
- [ ] `bifrost-rs` promotes from "Beta" to a stable release.
- [ ] The release includes documentation for threshold ECDH (`node.req.ecdh` / `ecdh_batch`), which `nip44_decrypt` requires.
- [ ] A security audit is published or the audited release is tagged.

**Do not deploy the coordination root behind Frostr while the org banner carries an alpha warning.**

### Gate 2: Per-client method policy in the Frostr-aware bunker

Signet's per-client method policy (`policies.toml` `deny_methods = "sign_event,..."`) is what enforces the scoped `nip44_decrypt`-only authority. A Frostr-aware bunker must provide equivalent enforcement.

- [ ] The candidate bunker (e.g. [igloo-server](https://github.com/FROSTR-ORG/igloo-server)) demonstrably supports per-client method policy: `nip44_decrypt` and `get_public_key` only for the daemon's client pubkey.
- [ ] The policy survives bunker restart without an in-memory-only window.
- [ ] Policy violation (e.g. a `sign_event` attempt) is audited and denied, not silently allowed.
- [ ] A negative-capability canary against the Frostr bunker proves the deny-`sign_event` policy before the deployment is accepted.

**Do not deploy if the Frostr bunker lacks per-client method policy — the scoped-authority property of §2.1 would be lost.**

### Gate 3: t-of-n availability for routine decrypts

Every threshold operation requires **t shares online**. For `nip44_decrypt`, the coordinating node runs collaborative threshold ECDH: the combining node receives partial results from t signers and assembles the per-owner conversation key. This means every preference-seal open also needs t signers online.

- [ ] t-of-n quorum is continuously available on the management network or through the bunker's relay path.
- [ ] Latency of a threshold ECDH round is measured and documented. Under the daemon's per-process decrypt memo (LRU bounded by principal count, plaintext in memory only), this cost is amortized but not zero.
- [ ] A threshold decrypt failure (timeout, missing share) is surfaced as a read-side soft-fail with per-owner counters, not a daemon crash.
- [ ] If operators want the root on Frostr but cannot accept t-of-n latency for routine notification decrypts, a separate notification-coordinator key (bead kk4q, narrowed triggers) becomes the correct path. The correction memo triggers are: (i) broad egress adoption, (ii) no bunker with per-client policy, or **(iii) t-of-n availability for routine decrypts is unacceptable.** Treat (iii) as the primary trigger for re-scoping kk4q.

### Gate 4: Root key rotation and the conversation-key residual

Under threshold custody, the combining node holds the per-owner conversation keys it computes (S13 of the correction memo). A compromised combining node retains decryption capability for every owner whose seal it opened until the root key rotates.

- [ ] Root key rotation is automated or documented as a procedural drill, with measured RTO.
- [ ] Post-rotation, all historical coordinator-readable ciphertexts are bound to the retired key. If that key was also thresholded, the retired shares contribute no new opens. If the key was compromised, this is the hard stop.
- [ ] The daemon's §1.2 grace set (accepted-coordinator set = current ∪ previous, until grace expiry) supports one-transition coexistence, so seals bound to the new key and the old key coexist without a flag day.

### Gate 5: Threshold ceremony is not notification-specific

The coordination root is the authority that signs grants, revocations, and policy revisions — not just notification operations. If the root goes threshold, every grant, revocation, and rotation also requires t signers online.

- [ ] The root threshold ceremony is planned and drilled for the full coordination authority scope, not only notification operations.
- [ ] The operator canister for emergency revocation (no t-of-n ceremony to revoke a compromised agent) is either a separate single-key path or a pre-coordinated threshold session window.
- [ ] Policy rotation — the most frequent coordination operation after grants — is measured under threshold latency and confirmed to stay within the configured rotation window.

### Deployment progression

| Stage | Coordinator custody | Deploy action |
|-------|-------------------|---------------|
| **Current** | Single-key Signet bunker with §2.1 policy | Deploy `policies.toml` above; verify canary |
| **Gate-check** | Frostr on test relay with disposable keys | Confirm all five gates on a non-production identity |
| **Production** | Frostr behind igloo-server (or equivalent) | Swap `MANIFEST_COORDINATOR_BUNKER_URL`; run negative-capability canary against the Frostr bunker; confirm gate 3 latency profile |
| **Post-swap** | Retired single-key | Rotate root after all owners re-seal to egress-only v2 frames (§3.6 step 4 of the correction memo) |

The swap from single-key to Frostr changes nothing in Manifest. Only the bunker URL and the operator-side key ceremony change. Nothing in this deployment design depends on Frostr's timeline.
