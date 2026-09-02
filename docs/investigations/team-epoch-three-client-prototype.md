# Three-client team epoch prototype

## What this proves

Exactly one claim: **a member removed from a private team cannot decrypt the
next epoch key.**

That is the Phase 2 acceptance criterion "removed members cannot decrypt future
private events", reduced to the one mechanism the organization/team policy
workstream owns — group-key epochs and their distribution.

## What it does not prove

- It does **not** prove that task, memory, attachment, notification, or search
  content is encrypted. None of it is. Epoch-key groundwork is plumbing; each
  consumer workstream adopts the epoch key on its own schedule.
- It does not prove anything about relay behavior, delivery reliability, or
  storage. It runs three clients in one process with no network.
- It does not prove forward secrecy for **past** epochs. Revocation is
  forward-only by design: a removed member keeps whatever it already decrypted.
  The prototype checks the complementary fact — that re-presenting an old
  envelope yields the old key, never the new one.
- It does not prove key custody or recovery. Epoch keys are transient and are
  never persisted by anything in this repository.

## Threat model

The adversary is a former team member who:

- holds a valid signing key that once held an active grant;
- retains every gift wrap it was ever sent, including the epoch it could open;
- can read every public event, including the rotation commitments; and
- cannot compromise the coordination authority's key or another member's key.

The claim is that after the authority revokes that member's grant and rotates
the epoch, the adversary gains no access to the new key.

The mechanism is not secrecy of the rotation: rotations are public. It is that
the rotation commits to a **recipient digest** derived from the reduced grant
state, and every distribution is a NIP-44 payload encrypted to one committed
recipient inside a NIP-59 gift wrap. A removed member is not in the reduced
member set, so no envelope is addressed to it, and the rotation that named a
different set would be refused by every client's reducer.

## Running it

```bash
go run ./cmd/team-epoch-prototype
```

It exits non-zero unless every assertion holds. The same proof runs under
`go test ./cmd/team-epoch-prototype`, so it is covered by the ordinary gate
rather than by a command someone has to remember.

## Expected output

Stable JSON on stdout — booleans, public keys, event IDs, and digests only. No
key material, no ciphertext, no secrets:

```json
{
  "team": "30910:<owner>:team:...",
  "epoch1_recipients": ["<member-a>", "<member-b>"],
  "epoch1_recipient_digest": "<sha256>",
  "epoch2_recipients": ["<member-a>"],
  "epoch2_recipient_digest": "<sha256>",
  "epoch2_commitment": "<sha256>",
  "removed_member_excluded": true,
  "member_a_decrypted_epoch2": true,
  "member_b_decrypted_epoch2": false,
  "member_b_replay_of_epoch1_refused": true,
  "reduction_deterministic_under_permutation": true,
  "pass": true
}
```

Public keys differ on every run: each client generates a fresh key, so a passing
run cannot be an artifact of a fixture.

## Scenario

1. An owner acts as both repository owner and coordination epoch authority.
2. Members A and B each receive a `security/grant`.
3. `security/key-rotate` commits epoch 1 over the digest of `{A, B}`; the epoch
   key is distributed to both.
4. `security/revoke` retires B's grant, cascading to anything delegated from it.
5. `security/key-rotate` commits epoch 2 over the digest of `{A}` alone.
6. A fresh epoch key is distributed only to the committed recipient set.

## Assertions

| Assertion | Why it matters |
|---|---|
| `removed_member_excluded` | The reduced grant state, not an operator's list, decides who is addressed. |
| `member_a_decrypted_epoch2` | The mechanism still delivers to those entitled to it; exclusion is not achieved by breaking delivery. |
| `!member_b_decrypted_epoch2` | The claim itself. |
| `member_b_replay_of_epoch1_refused` | Re-presenting a retained envelope returns the old key, never the new one. |
| `reduction_deterministic_under_permutation` | Every permutation of the same events yields the same projection, so two clients cannot disagree about who holds the next key. |

## Limitations to carry forward

- The prototype uses local private-key signers. Production root and maintainer
  signing is NIP-46; the distribution interfaces are satisfied by both signers,
  but bunker latency and failure modes are not exercised here.
- Distribution is all-or-nothing in one process. In production, a cancellation
  may leave some gift wraps undelivered while the public rotation stands; a
  recipient that never received its envelope reports unavailable key material
  separately from authorization completeness.
- Only one team and one organization are involved. Hierarchy depth, subteam
  scoping, and cross-team isolation are covered by unit tests rather than here.
