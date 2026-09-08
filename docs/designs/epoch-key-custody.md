# Epoch-key custody in the CLI (nostrig-d7ar)

Status: landed. Extends [content encryption boundary](content-encryption-boundary.md),
which sealed memory content and then found no CLI could write one.

## The sentence this exists to make true

`nostrig-4tlr` landed sealing, landed the protocol rules for a sealed memory,
and then had to ship `--sensitivity private` as a *rejected* flag value:

> Only the plaintext sensitivities are offered here. private, secret, and
> encrypted-required are real and accepted by the protocol, but writing one
> means sealing the content under the team epoch key, and this CLI has no
> epoch-key custody to seal with.

The reason was structural rather than incidental, and a grep shows it exactly.
`TeamKeyDistributor` had two production callers — `manifest grant rotate-key`
and the identity daemon's rotation path. `TeamKeyReceiver` had **none**: its
only callers were `cmd/team-epoch-prototype` and tests. An epoch key could be
generated, committed to, gift-wrapped, published and delivered, and then
received by nothing. The lock had a key and the key had no keyhole.

This document is the keyhole.

## What custody is, and what it refuses to be

Custody is a workspace-local durable record of the epoch keys this workspace
has *legitimately been given*. It is not a key store in the sense of holding
anything an operator typed. No flag accepts key material, no flag prints it, and
the only way a key enters custody is by being unwrapped from an envelope
addressed to this workspace's own signer.

Three rules shape the implementation.

**1. The key is never at rest in the clear.** What lands on disk is a NIP-44
payload the holder sealed *to itself*: the conversation key is
ECDH(own secret, own public), so the workspace signer — and only the workspace
signer — reopens it. A copied `.manifest/` directory is a directory of
ciphertext. The invariant is enforced rather than asserted: `Record.validate`
refuses any record whose "ciphertext" decodes to exactly 32 bytes, on the way in
*and* on the way out, so the bug this design exists to prevent cannot be written
even by this package.

**2. The key is never rendered.** `TeamEpochKey` already implements no `String`,
`Format` or JSON method. Custody holds that line: `manifest grant keys` prints
team, epoch, rotation event and observation time, and there is no accessor that
yields material to a formatter. The sync command's output is counts and public
coordinates.

**3. Custody is durable and process-safe.** It reuses the mutation queue's
precedent exactly — a JSON document under the workspace state directory,
replaced atomically, guarded by a polled advisory `flock`, refusing symlinks and
non-regular files. That is not decoration: a second `manifest` process must not
be able to interleave a read-modify-write and lose an adopted epoch, and a
symlinked custody file could redirect a write of sealed key material outside the
workspace.

Note this corrects an assumption worth stating: the CLI has **no operational
sqlite**. Its writable durable state is `.manifest/mutation-queue.json` via
`durable.JSONFile`; sqlite in this tree is the read-only index and the
server-side stores. Custody follows the state the CLI actually has.

## The shape

```
internal/epochcustody
  Store       .manifest/epoch-keys.json + epoch-keys.lock
  Record      team, epoch, rotation_event_id, holder, key_ciphertext, observed_at
  Custodian   Adopt(ReceivedEpochKey) -> Record        seals to self, persists
              Resolve(team, epoch)    -> TeamEpochKey  reopens
              ResolveLatest(team)     -> key, epoch
  Observe     REQ kind-1059 #p=<self> -> Receive -> Adopt
```

CLI surface, both under `grant` beside the rotation that produces the keys:

- `manifest grant sync-keys` — the receiving half of `grant rotate-key`. It
  publishes nothing; receiving a key is not an event.
- `manifest grant keys` — what this workspace holds, never what it holds.

Write path: `cliapp.SealMemoryPayload` is the single door. Every path that
writes a sealed memory from this CLI goes through it, so its rules cannot be
satisfied by one command and skipped by another.

## Ordering, which is load-bearing

The binding sealed inside the ciphertext names the memory ID, so the identity
must be fixed before the seal. That is safe *only* because `protocol.MemoryID`
derives from `(repository, scope, scope_ref, owner, key)` and never from title
or body — so clearing the plaintext afterwards cannot move the record. If the
memory ID had been content-derived, sealing would have been circular.

The same fact is why a sealed memory may not use an auto key. An auto key is
`"auto-" + sha256` over the very title and body being sealed, published in the
clear; an attacker with a guess could confirm it. The CLI refuses an absent
`--key` for a sealing sensitivity *before* generating one, so the plaintext
digest is never computed at all rather than computed and then rejected.

## Which epoch a seal uses — stated, not assumed

`ResolveLatest` seals under **the newest epoch this workspace holds**, not the
team's current epoch. Those differ when the team has rotated and this workspace
has not synced. The consequence is real and is not hidden: content sealed under
a stale epoch is unreadable to a member who joined after that epoch, because
they were never given that key. Custody deliberately does not guess the current
epoch from the local index, because a workspace cannot seal under a key it does
not hold, and silently sealing under an epoch it cannot reopen would be worse
than sealing under an old one it can.

## A defect this work surfaced, in code it did not touch

`manifest grant rotate-key` sets each delivery's `not_after` to **one hour**
after the rotation, and `TeamKeyReceiver.Receive` refuses an expired delivery.

A member whose CLI does not sync inside that hour therefore cannot obtain that
epoch's key from a relay **at all**, and must wait for the next rotation. For an
interactive CLI — as opposed to the daemon the window was presumably sized for —
one hour is short enough that the ordinary case is failure. It is recorded here
rather than widened silently, because the window is a property of the rotation
command and changing it is a separate argument to make about how long a
gift-wrapped key may sit on a relay.

This is also precisely why custody caches the *key* rather than the *envelope*:
caching envelopes would inherit the expiry and stop working after an hour.

## Mutation verification

Thirteen mutations, eleven caught, two recorded.

Caught: raw key material persisted instead of sealed; `Adopt` accepting a
delivery addressed elsewhere; `ResolveLatest` picking arrival order over epoch;
custody keyed without the holder (a stranger finds the member's record); a
stranger opening the holder's record; re-adoption duplicating rather than
replacing; the validator permitting raw material; sealing leaving plaintext body
on the wire; sealing accepting an auto key; the binding not naming the record;
the REQ not addressing this member; the REQ asking for the wrong kind.

Two survived and are recorded rather than papered over:

- **`Adopt`'s recipient check is unreachable through `Observe`.** `Receive`
  already refuses a delivery whose recipient is not the unwrapping key, so
  nothing addressed elsewhere ever reaches `Adopt`. The check earns its place
  for the *direct* caller — `Adopt` is exported and takes a `ReceivedEpochKey`
  by value — and is covered there rather than through a sync. The redundancy is
  recorded beside the rule, per 4tlr's precedent with the `scope != team` rule.
- **Sealing's `scope != team` check was initially redundant** for the same
  reason 4tlr found: with `scope_ref` empty, a non-team scope is already refused
  for want of a team. The test was strengthened rather than the rule removed —
  a personal memory naming a *real* team coordinate is the shape that would
  otherwise be sealed under a key its scope has no claim on, and that case now
  makes the rule load-bearing.

The first mutation run produced a false "survived" because three mutations had
accumulated: with raw-material persistence still applied, `Adopt` refused for
the wrong reason and the recipient test passed anyway. Mutations are only
meaningful in isolation. A second false positive came from a mutation that
merely broke compilation (an unused import), which reports as "caught" without
any test having an opinion.

## How this could still leak — enumerated

Defended:

- **Key material at rest.** Sealed to the workspace signer; a stolen state
  directory yields ciphertext. Asserted directly against the bytes on disk, for
  four encodings, plus a positive check that what *is* there is a NIP-44 v2
  frame.
- **Key material in output.** No command renders it; no type can format it.
- **A different signer.** Both by lookup (custody is keyed by holder, so a
  stranger cannot even name the record) and by cipher (reaching past the lookup
  to the holder's record still yields `ErrUnsealable`).
- **Relay-dependent membership.** The non-member case is proved against a relay
  that hands back *every* envelope including members', because a relay is not
  obliged to filter honestly and custody must not depend on it doing so.
- **Concurrent writers.** Advisory `flock`, atomic replace, symlink refusal.
- **Membership oracle from local state.** A non-member and an unsynced member
  get the identical `ErrNotHeld`, because it is the identical fact: this
  workspace cannot seal for that epoch.

Not defended, deliberately, and named rather than discovered later:

- **Custody discloses membership to anyone who reads the file.** Team, epoch and
  rotation event are plaintext in `epoch-keys.json`. They are already public on
  the relay, but the *conjunction* — that this machine's signer is a member of
  these teams — is local knowledge the file now writes down. Custody is
  `0600` under a `0700` directory, which is the mutation queue's posture, and
  that is the whole of the protection.
- **A compromised signer is total.** Custody is sealed to the signer, so an
  attacker who has the signer has every epoch key the workspace ever adopted,
  including epochs the member has since been removed from. Adopting is
  permanent: there is no expiry, no rotation-driven eviction, and no forward
  secrecy *within* one workspace's own history. Removal defends the future, not
  this file's past.
- **The one-hour delivery window**, above.
- **Stale-epoch sealing**, above.
- **Everything 4tlr named stays named.** The memory key is plaintext and is the
  largest residual leak; owner, scope, expiry and sensitivity are plaintext;
  existence, count and timing are observable. Custody changes none of that — it
  only makes the sealed path reachable from a CLI.
