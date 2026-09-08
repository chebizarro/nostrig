# third_party

Third-party source vendored into this repository on purpose, as opposed to the
module cache. Everything here is a *patched* copy of an upstream release: if a
dependency needs no patch, it belongs in `go.mod` and nowhere else.

Each entry is referenced from the root `go.mod` by a `replace` directive, and
each carries upstream's own licence file unchanged.

## `fiatjaf.com/nostr`

| | |
| --- | --- |
| Upstream | `https://relay.ngit.dev/npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6/nostrlib.git` (nostr-native ngit/GRASP remote, not GitHub) |
| Forked at | `v0.0.0-20260708011110-a7bfc0e9da62` |
| Licence | The Unlicence (public domain) — `LICENSE`, unmodified |
| Local change | One patch, `docs/designs/gonostr-subscription-race.patch`: two `sub.mu` acquisitions in `Subscription.dispatchEvent` |
| Why | Upstream closes `sub.Events` from its teardown goroutine while `dispatchEvent` sends on it holding nothing. The lock the closer takes is taken by no sender, so it excludes nothing. Data race, and a latent unrecoverable `send on closed channel`. |
| Tracking | `nostrig-jzr` (`nostrig-uyjt` is the same defect via the other arm of the same `select`) |
| Rationale + exit criteria | `docs/designs/gonostr-subscription-race.md` |

This copy is **verbatim upstream plus that one patch, and nothing else**. That is
not an assertion to take on trust; it is checked mechanically:

```bash
make nostr-fork-verify     # or: ./scripts/verify-nostr-fork.sh
```

which re-downloads the pinned release, applies our patch to it, and diffs the
result against this directory. Any drift fails.

Two rules follow from that:

* **Do not edit anything under `fiatjaf.com/nostr/` directly.** Change
  `docs/designs/gonostr-subscription-race.patch` and re-apply, so the patch stays
  the single description of what we carry — and stays submittable upstream.
* **Do not re-sync to a newer upstream without re-applying the patch.** If the
  patch is silently dropped, `TestFetchKeepsThePartialDeliveryOfAStreamThatDied`
  in `internal/nostr` reports a data race under `-race` and `make check` goes red.
  That test is the fork's canary and exists for this.

The fork is meant to be temporary. Retirement criteria are in the design note.
