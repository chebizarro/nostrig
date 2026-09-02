# Team policy CLI acceptance

Exact shapes for the `manifest org`, `manifest team`, and `manifest grant`
families. Placeholders are written `<name>`; every coordinate below is the
canonical nested form the protocol freezes.

## Signing

NIP-46 remains the preferred root and maintainer signer:

```bash
export MANIFEST_SIGNER_REF=env:MANIFEST_SIGNER_BUNKER_URL
export MANIFEST_SIGNER_BUNKER_URL='bunker://<pubkey>?relay=wss://relay.example'
```

A local key is an explicit development fallback (`NOSTR_PRIVATE_KEY`). Epoch
distribution additionally requires NIP-44 from the signer; a bunker without it
is refused by name rather than silently falling back to a local key, because
that would move key custody without the operator knowing.

Publication and security signing are separate authorities:

| Event | Required signer |
|---|---|
| organization / team entity | anchor repository owner |
| `security/grant`, `security/revoke`, `security/key-rotate`, grant snapshot | coordination epoch authority |
| `security/delegate` | the parent principal, or its certified device key |

## `manifest org`

```bash
manifest org publish --json \
  --id cascadia --display-name 'Cascadia' \
  --policy '<policy-coordinate>' --policy-event-id '<policy-event-id>'
```

```json
{
  "schema": "manifest.org-command-result.v1",
  "operation": "org-publish",
  "dry_run": false,
  "acknowledged": true,
  "submitted_evidence_ids": ["<organization-event-id>"],
  "result": {"coordinate": "<org-coordinate>", "organization_event_id": "<organization-event-id>"}
}
```

Text output is deterministic TSV headed by the row kind:

```text
org	cascadia	<org-coordinate>	<organization-event-id>
```

`org list` and `org get` read the local index and never contact a relay.

## `manifest team`

```bash
manifest team publish --json \
  --id fleet --display-name 'Fleet' --organization '<org-coordinate>' \
  --visibility private --epoch 2 --epoch-rotation-event-id '<rotation-event-id>' \
  --policy '<policy-coordinate>' --policy-event-id '<policy-event-id>'
```

A private team requires both `--epoch` and `--epoch-rotation-event-id`: the
epoch reference is what makes a membership change effective, so it is required
rather than defaulted. Omitting either exits `2` (usage).

```text
team	fleet	<team-coordinate>	private	<team-event-id>
rotation	<team-coordinate>	2	<rotation-event-id>	false	complete
```

## `manifest grant`

### Issue

```bash
manifest grant issue --json \
  --team '<team-coordinate>' --principal '<principal-pubkey>' \
  --role team-member --method-scope task/update \
  --policy '<policy-coordinate>' --policy-event-id '<policy-event-id>'
```

The command reads the indexed security frontier first and names it as the new
operation's causal parents, so the grant extends the DAG instead of branching.

Method scopes must be **canonical registry method names**. An alias such as
`queue/dequeue` exits `2` before anything is signed:

```text
Error: grant method scope "queue/dequeue" is a registry alias; scopes must name canonical methods
```

`organization-owner` is implicit repository ownership and cannot be granted;
naming it exits `2`.

### Private teams

When the indexed team is private, `grant issue` and `grant revoke` additionally
generate the next epoch key transiently, publish a `security/key-rotate` that
commits the new recipient digest, and attach one NIP-59 gift wrap per authorized
recipient. The key never appears in request parameters, JSON, text output, an
error, the journal, the outbox, or an audit record.

```json
{
  "result": {
    "team": "<team-coordinate>",
    "operation": "security/grant",
    "operation_id": "<grant-event-id>",
    "rotation_event_id": "<rotation-event-id>",
    "epoch": 2,
    "distribution_count": 3
  }
}
```

### Delegate

```bash
manifest grant delegate --json \
  --team '<team-coordinate>' --principal '<child-pubkey>' \
  --parent-grant-id '<parent-grant-event-id>' --role team-member \
  --policy '<policy-coordinate>' --policy-event-id '<policy-event-id>'
```

A proposal activates nothing. The coordination authority commits it with
`grant issue --parent-grant-id <parent> ...`, and the committed grant must be a
subset of both the proposal and the parent.

### Rotate

```bash
manifest grant rotate-key --json \
  --team '<team-coordinate>' --reason membership-change \
  --policy '<policy-coordinate>' --policy-event-id '<policy-event-id>'
```

```text
rotation	<team-coordinate>	3	<rotation-event-id>	4
```

The JSON result carries a `distribution_commitment` — a digest over the sorted
`(recipient, inner event)` pairs — and a `distribution_count`. It never carries
an inner distribution event.

### Read

```bash
manifest grant list --team '<team-coordinate>'
manifest grant check --signer '<pubkey>' --team '<team-coordinate>' --method task/update
```

```text
grant	<team-coordinate>	<principal>	active	team-member	1	<grant-event-id>
rotation	<team-coordinate>	2	<rotation-event-id>	false	complete
grant	check	allowed	<team-coordinate>	<root-principal>	team-member	
```

## Staged two-authority flow

A private membership change spans two signers and is deliberately allowed to
land in two commands:

1. the coordination authority runs `grant issue` / `grant revoke`, which
   publishes the change, the rotation, and the deliveries. The result reports
   `"staged_for_owner_snapshot": true`;
2. the repository owner runs `manifest team publish --visibility private
   --epoch <n> --epoch-rotation-event-id <rotation>`.

Between the two, the team's authorization is **unresolved**, not denied:
`grant check` exits `7` with `rotation_required`. Submitting the owner snapshot
inside step 1 is also supported; it is admitted only when signed by the owner
that authored the indexed team and when it names that workflow's rotation.

## CAS and conflict behavior

`org publish` and `team publish` take `--expected-event-id`. Omitting it when
an entity is already indexed, or passing a stale value, exits `3` (conflict)
with a `stale_projection` reason. A rotation whose epoch does not extend the
indexed epoch by exactly one, or whose predecessor does not match, exits `3`
with `stale_epoch`. A forked epoch exits `3` before anything is signed.

## Exit codes

| Condition | Exit |
|---|---:|
| success | 0 |
| invalid flags, unknown role, alias method scope, missing private epoch reference | 2 |
| stale CAS, stale epoch, epoch fork, rotation required | 3 |
| unknown organization, team, or grant | 4 |
| relay or response timeout | 5 |
| authorization denied, missing NIP-44 capability | 6 |
| incomplete local evidence, unresolved permission | 7 |
