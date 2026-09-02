# Team policy authorization rollout

How a deployment moves from the static caller ACL to signed-grant
authorization, and how it moves back.

## The two modes

| Mode | Positive authority | Local file |
|---|---|---|
| `legacy-static` (default) | the validated `callers` allowlist | *is* the authority |
| `signed-grants` | on-Nostr effective permission | `overlay` — a ceiling only |

There is **no automatic transition and no fallback.** A relay outage, an
incomplete projection, or a missing resolver makes requests *unresolved*; none
of them re-enables the legacy allowlist. That is deliberate: a fallback would
mean an outage silently restores a broader authority than the operator granted.

Omitting `mode` means `legacy-static`, so every document that exists today keeps
its exact current meaning. `callers` and `overlay` are mutually exclusive: a
positive allowlist and a ceiling cannot be told apart by shape, and reading one
as the other is precisely the mistake this separation prevents.

## Preflight

1. **Migrate the index.** Migration `0010` is additive but raises the schema
   version to 10. Take a database backup first (see Rollback).
2. **Ingest or rebuild complete team evidence.** The organization, every team,
   and the whole security DAG must be projected:
   ```bash
   manifest sync
   manifest org list --json
   manifest team list --json
   manifest grant list --json
   ```
   A team reporting anything other than `completeness=complete` is not ready.
3. **Probe the decisions you expect.** For each principal that must keep
   working:
   ```bash
   manifest grant check --json --signer <pubkey> --team <team-coordinate> --method task/update
   ```
   Exit `0` is allowed, `6` denied, `7` unresolved. Every principal in your
   current `callers` map should resolve to `allowed` for the methods it uses
   *before* cutover, or it will stop working at cutover.
4. **Inspect readiness.** The service's redacted diagnostics report mode,
   configured repositories, evidence completeness, and counts — never grant
   payloads, delegated keys, ciphertext, or secrets.

## Cutover

1. Back up the index database and the ACL file.
2. Write a **new** ACL document using the signed schema
   (`config/nostrig-acl-signed-grants.example.json`). Do not edit the legacy
   document in place; the two schemas must not be combined.
3. Restart with the mode asserted explicitly:
   ```bash
   manifest serve \
     --acl-file /etc/manifest/acl-signed.json \
     --authorization-mode signed-grants \
     --team-policy-index-db /var/lib/manifest/index.db
   ```
   `--authorization-mode` only *asserts* what the file declares; a disagreement
   is a startup error rather than an override, so a flag can never silently
   change which authority a running service trusts.
4. Verify all three outcomes with real probes: an allow, a deny, and an
   unresolved. If any repository lacks complete evidence, startup readiness
   stays false and requests are unresolved.

Signed mode refuses to start without a resolver or a team-policy index. Starting
anyway would leave every request unresolved forever while looking configured.

## Behavior under incomplete evidence

| Situation | Result |
|---|---|
| no signed policy at all for a repository | **denied** (`team_policy_absent`) |
| signer holds no grant | **denied** (`grant_absent`) |
| grant revoked or expired | **denied** |
| request outside the grant's scope | **denied** |
| a causal parent, team, or organization unobserved | **unresolved** |
| team projection incomplete | **unresolved** |
| key epoch forked | **unresolved** |
| private team awaiting its rotation | **unresolved** (`rotation_required`) |
| resolver or index unavailable | **unresolved** |

Unresolved is retryable and never becomes an allow. It also never becomes a
legacy allow.

## Overlay semantics

Every overlay field is a ceiling:

- `default`: `allow` or `deny` for principals with no explicit entry;
- `deny: true`: explicit deny-all;
- `roles`, `repositories`, `methods`, `denied_fields`, `worker_identities`,
  `reviewer_identities`: restrict to the listed members;
- an omitted list imposes no restriction; a **present but empty** list is
  rejected at load time, because after decoding it cannot be told apart from an
  absent one while the operator meant "nothing allowed" — write `deny: true`.

`roles` accepts either the service vocabulary (`maintainer`) or the signed
vocabulary (`team-lead`); the signed spelling is normalized through the same
matrix the authorizer uses, so it can only ever name a ceiling that already
exists. `integration-bot` and `notification-worker` normalize to nothing, which
is a valid ceiling of zero capability.

Overlay entries are keyed by **resolved root principal**, never by a delegated
device key: a device key is an expression of its principal's authority, so
restricting the principal restricts every device it certifies. An entry keyed by
a device key is not a restriction on the principal and is not read as one.

Close and quality policy remain local narrowing requirements and are applied
last in both modes.

## Delegated device keys

A short-lived device key may sign commands only while an active, unexpired,
scope-matching grant certifies it. Possession of the private key confers
nothing: revocation, expiry, or absence of the certifying grant denies the
device immediately, and revoking a parent grant cascades to everything delegated
from it. Audit records name both the delegated key and the root principal.

## Rollback

**Application rollback after migration 10 requires a pre-migration database
backup.** The migration is additive, but it raises the schema version, and an
older binary correctly refuses a database newer than it understands. Restore the
backup or rebuild the index with the older binary.

**Operational rollback to `legacy-static` is an explicit configuration action**:
restore the legacy ACL document, restart without `--authorization-mode
signed-grants`. It re-enables legacy authority in full and must never happen
automatically — that is the whole reason there is no fallback path.

**Signed events are not downgraded or deleted.** Organizations, teams, grants,
revocations, and rotations remain on relays and remain valid. Rolling back the
service changes only which authority that service consults.

**Rollback does not decrypt or migrate private content.** No task, memory,
attachment, notification, or search content is encrypted by this workstream, so
there is nothing to migrate in either direction.

## Mixed fleets

A single daemon serves one mode. Running some repositories on signed grants and
others on the legacy allowlist requires separate daemon instances until every
served repository can enter signed mode safely.
