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
| Local changes | `docs/designs/gonostr-subscription-race.patch`: two `sub.mu` acquisitions in `Subscription.dispatchEvent`.<br>`docs/designs/khatru-blossom-upload-x-tag.patch`: require the computed upload body hash to match an authorization event `x` tag, with a regression test.<br>`docs/designs/khatru-blossom-upload-short-read.patch`: fill the upload-sniffing prefix with `io.ReadFull`, with a chunked-reader regression test.<br>`docs/designs/khatru-blossom-report-body.patch`: read report JSON through a 1 MiB bound, with delivery and oversize regressions.<br>`docs/designs/khatru-blossom-expiration-tag.patch`: reject expiration tags without a value before indexing, with a signed malformed-event regression test.<br>`docs/designs/khatru-blossom-expiration-value.patch`: reject non-numeric expiration values instead of parsing them as zero, with a signed malformed-value regression test.<br>`docs/designs/khatru-blossom-client-defects.patch`: fix five client-side defects: (1) NewClient panics on unparseable URL; (2) signing failures propagate as errors; (5) MirrorBlob sends correct JSON key `url`; (9) Check sends authorization; (10) size tag on upload and descriptive content.<br>`docs/designs/khatru-blossom-auth-lifetime.patch`: add max-lifetime bound (5 minutes) rejecting far-future/past auth events, and replay cache keyed on auth event ID, with regression tests.<br>`docs/designs/khatru-blossom-http-unification.patch`: unify HTTP stack on fasthttp (Download/DownloadToFile use httpCall), add streaming DownloadStream with configured net/http client, wire ctx.Done() cancellation into httpCall with results.<br>`docs/designs/gonostr-reconnect-cursor.patch`: preserve the caller's inclusive `since` cursor across hidden pool reconnects so backdated events created during an outage remain eligible for the replacement REQ. |
`docs/designs/nip44-extended-length-padding.patch: base the extended-length branch padding on size + 4 so the 6-byte header keeps the same padded-length buckets as the 2-byte path, and mirror the +4 offset in Decrypt padding check.<br>docs/designs/khatru-blossom-vendor-compile.patch: fix khatru SupportedNIPs type ([]string → []any) and Blossom authorization.CheckAndRecord type ([32]byte → hex string) to compile against the nostrlib version used by this fork.`: base the extended-length branch's padding on `size + 4` so the 6-byte header keeps the same padded-length buckets as the 2-byte path, and mirror the +4 offset in `Decrypt`'s padding check. |
| Why | The subscription patch prevents teardown from closing `sub.Events` concurrently with a send. The vendor-compile patch fixes two compile-time incompatibilities introduced by nostrlib API changes (SupportedNIPs type and CheckAndRecord signature). The Blossom patches prevent a captured upload authorization header from storing different bytes under the signer's pubkey, prevent legal short reads from corrupting upload bytes and hashes, restore report-body delivery without allowing unbounded reads, and refuse malformed signed expiration tags rather than panicking or silently treating non-numeric values as expired. The client-defects patch prevents NewClient from panicking on bad URLs, propagates signing errors instead of silently omitting auth, sends the correct JSON key for mirror requests, adds authorization to HEAD/check requests, and includes a BUD-02 `size` tag on uploads with descriptive content. The auth-lifetime patch adds a 5-minute max-lifetime bound and replay protection keyed on event ID. The http-unification patch ports Download from net/http DefaultClient to the shared fasthttp stack with configured timeouts, adds streaming download via a configured net/http client (fasthttp buffers responses), and wires context cancellation into every HTTP call. The reconnect-cursor patch prevents the pool's internal reconnect from advancing `since` to wall-clock receipt time; existing event-ID deduplication paths can absorb replay overlap. | The nip44 padding patch fixes the extended-length branch (>65535 bytes) computing padding from the plaintext length alone, which shifts the on-wire padded length 4 bytes off the spec's power-of-two buckets and mirrors that offset on decrypt. |
| Tracking | `nostrig-jzr` (`nostrig-uyjt` is the same subscription defect); `nostrig-sxf8` (Blossom upload authorization); `nostrig-mbk5` (upload short reads); `nostrig-ds0a` (report body read); `nostrig-59tz` (expiration tag bounds); `nostrig-k31x` (expiration value parsing); `nostrig-doy6` (vendor client defects); `nostrig-mxgn` (auth lifetime and replay protection); `nostrig-ri2j` (HTTP unification, streaming download, context cancellation); `nostrig-6l67` (inclusive reconnect cursor) | `nostrig-tapd` (nip44 extended-length padding); `nostrig-va4y` (khatru `SupportedNIPs` `[]any` and Blossom `CheckAndRecord` compile fix) |
| Rationale + exit criteria | `docs/designs/gonostr-subscription-race.md` for the subscription patch; each Blossom patch above is its upstream-submittable rationale. Remove a patch when its fix is available in the pinned upstream release and its corresponding regression test passes without the local patch. Specifically, retire `gonostr-reconnect-cursor.patch` when upstream preserves an inclusive outage-covering cursor (or exposes a terminal reconnect signal used by first-party supervisors) and `TestSubscribeReconnectPreservesInclusiveSinceCursor` passes against that upstream implementation. |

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
