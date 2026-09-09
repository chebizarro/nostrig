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
| Local changes | `docs/designs/gonostr-subscription-race.patch`: two `sub.mu` acquisitions in `Subscription.dispatchEvent`.<br>`docs/designs/khatru-blossom-upload-x-tag.patch`: require the computed upload body hash to match an authorization event `x` tag, with a regression test. |
| Why | The subscription patch prevents teardown from closing `sub.Events` concurrently with a send. The Blossom patch prevents a captured upload authorization header from storing different bytes under the signer's pubkey. |
| Tracking | `nostrig-jzr` (`nostrig-uyjt` is the same subscription defect); `nostrig-sxf8` (Blossom upload authorization) |
| Rationale + exit criteria | `docs/designs/gonostr-subscription-race.md` for the subscription patch. Remove either patch when its fix is available in the pinned upstream release and the corresponding regression test passes without the patch. |

This copy is **verbatim upstream plus the registered patches, and nothing else**. That is
not an assertion to take on trust; it is checked mechanically:

```bash
make nostr-fork-verify     # or: ./scripts/verify-nostr-fork.sh
```

which re-downloads the pinned release, applies the registered patches in order, and diffs the
result against this directory. Any drift fails.

Two rules follow from that:

* **Do not edit anything under `fiatjaf.com/nostr/` without updating its registered
  patch.** Change the corresponding patch under `docs/designs/` and re-apply it,
  so the patch files stay the complete description of what we carry — and stay
  submittable upstream.
* **Do not re-sync to a newer upstream without re-applying the patch.** If the
  patch is silently dropped, `TestFetchKeepsThePartialDeliveryOfAStreamThatDied`
  in `internal/nostr` reports a data race under `-race` and `make check` goes red.
  That test is the fork's canary and exists for this.

The fork is meant to be temporary. Patch-specific retirement criteria are recorded above.
