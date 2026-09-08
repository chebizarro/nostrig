# The go-nostr subscription close/send race (nostrig-uyjt, nostrig-jzr)

`make check` has been red on a clean tree for ten remediation sessions. The cause
is a single data race inside `fiatjaf.com/nostr`, reached through two different
arms of the same `select`. This note records what the race is, why the obvious
remedies are blocked, what the fix is, and the evidence that the fix is causal.

## The defect

Two goroutines that the dependency owns touch `sub.Events` with no happens-before
edge between them.

The teardown goroutine, `relay.go:668-690` (`PrepareSubscription.func3`), waits on
the subscription context and then closes the channel:

```go
sub.mu.Lock()
close(sub.Events)          // relay.go:685
```

The dispatch goroutine, `subscription.go:88-106` (`dispatchEvent.func1`), checks an
atomic and then sends on that same channel:

```go
if sub.live.Load() {
    select {
    case sub.Events <- evt:  // subscription.go:92 (pre-EOSE) and :101 (post-EOSE)
    case <-sub.Context.Done():
    }
}
```

The upstream comment above the close reads "do this so we don't have the
possibility of closing the Events channel and then trying to send to it". That
intent is never realised. `sub.mu` is acquired in **exactly one place in the whole
module** — the closer at `relay.go:684`. No sender ever takes it. The lock has no
counterparty, so it establishes no mutual exclusion at all.

`sub.live` cannot stand in for the lock. The closer's
`sub.live.CompareAndSwap(true, false)` happens at `relay.go:672`, thirteen lines
before the close, but nothing orders a sender's `live.Load()` against it: a sender
can read `live == true`, be descheduled, and resume inside the send after the
channel is closed. That is the reported race, and it is also a latent
`send on closed channel` panic — unrecoverable, because the send runs on a
goroutine the dependency spawned and no caller can wrap it in `recover`.

This is **not** a detector false positive, so suppression was never available. The
channel is not "drained before close"; there is simply no synchronisation.

### uyjt and jzr are one defect, not two

`nostrig-uyjt` cites `subscription.go:101` and `nostrig-jzr` cites
`subscription.go:92`. Those are the post-EOSE and pre-EOSE arms of the same
`select`, in the same function, racing the same `close` at `relay.go:685`. They are
one defect with two entry points. Both were reproduced in this session with
identical detector signatures; the fix covers both. `uyjt`'s description calling it
"a different call site" is inaccurate and should be corrected to a duplicate of
`jzr`.

## Why the obvious remedies were blocked

**(a) Dependency bump — blocked.** The pin is
`v0.0.0-20260708011110-a7bfc0e9da62`; the newest published version is
`v0.0.0-20260902034142-316ef6591fa2`. Diffing `subscription.go` and `relay.go`
between them shows `dispatchEvent` byte-identical and the closer byte-identical.
The race is present in current upstream head. The bump additionally *costs*
something: head changes `EndOfStoredEvents` from `chan struct{}` to
`chan EndOfStoredEvent`, a breaking change landing exactly on our seam at
`internal/nostr/client.go:826`. Upgrading buys a migration and fixes nothing.

**(b) Upstream report — blocked on a credential, and this is why the bead kept
bouncing.** The module does not live on GitHub. Its origin, per the module cache
metadata, is

```
https://relay.ngit.dev/npub180cvv07tjdrrgpa0j7j7tmnyl2yr6yr7l8j4s3evf6u64th6gkwsyjh6w6/nostrlib.git
```

a nostr-native (ngit/GRASP) remote. Filing an issue there means publishing a NIP-34
event signed by a nostr identity. No agent session has a key to sign with, which is
exactly what `nostrig-jzr`'s note records — "OPERATOR ACTION: file the upstream
go-nostr issue" — and exactly why ten sessions claimed the bead and none closed it.
This is an operator task, not an engineering one. The prepared patch below is what
should accompany it.

**(c) A wrapper in `internal/nostr/` — impossible, not merely undesirable.** Both
racing goroutines are spawned by the dependency: the closer by
`PrepareSubscription`, the sender by `dispatchEvent` off the connection reader. No
nostrig-side code sits between them, so no wrapper can serialise them. Nor can we
dodge the window by not cancelling: teardown also fires from
`r.connectionContext.Done()` when a relay dies mid-stream, entirely inside the
dependency. The earlier sessions' conclusion — "nothing here can close the window"
— is correct for in-repo code. The only local form that works is a patched fork
behind a `replace` directive.

**(d) Suppression — rejected on the merits**, per the mechanism above.

## The fix

Take the lock the closer already takes, around the send:

```go
sub.mu.Lock()
if sub.live.Load() {
    select {
    case sub.Events <- evt:
    case <-sub.Context.Done():
    }
}
sub.mu.Unlock()
```

applied to both arms. The full diff is in
`docs/designs/gonostr-subscription-race.patch`; it applies cleanly to the pinned
version and to upstream head.

**It cannot deadlock.** A sender holds `sub.mu` only while parked in a `select`
that always retains a `<-sub.Context.Done()` arm. The closer reaches
`sub.mu.Lock()` only *after* `<-sub.Context.Done()` has already returned. So
whenever the closer is contending for the lock, the sender's context arm is
already ready: the sender makes progress, unlocks, and the closer proceeds. The
lock is never held across an indefinite block.

**It introduces no new failure class.** Sends become serialised per subscription,
which costs nothing real — the consumer reads an unbuffered channel one value at a
time regardless — and it does not weaken ordering, which was already unordered
because each dispatch got its own goroutine. If a consumer never reads and the
context is never cancelled, a sender parks holding the lock, but that program was
already hung on the same unbuffered send before the patch; the liveness dependency
on the context is unchanged.

## Evidence that the fix is causal

The concern with a timing-sensitive race is a fix that reshuffles scheduling rather
than adding the missing edge. Two things rule that out here.

First, the mechanism is a *specific missing lock acquisition*, and the patch adds
exactly that acquisition and nothing else. It changes no timing constant, no buffer
size, no goroutine count.

Second, the repo already contains a test that reaches this race deterministically —
`TestFetchKeepsThePartialDeliveryOfAStreamThatDied` in
`internal/nostr/liveness_partial_test.go`, carrying `//go:build !race` precisely
because of it. Running that body under `-race` is a controlled experiment rather
than a statistical one:

| Build | Deterministic probe, `-race`, `-count=20` |
| --- | --- |
| pinned dependency, unpatched | **DATA RACE** (`subscription.go:92` vs `relay.go:685`) |
| pinned dependency, patched | 20/20 clean |

Load tests on the two acceptance tests the bead names, with the patch, under
`-race -gcflags=all=-d=checkptr=0`:

| Test | Result |
| --- | --- |
| `TestABrowserAndACLIQueueOfflineAndConvergeOnTheSameProjection`, `-count=50` | ok, 338.8s, zero races |
| `TestClientsRecoverSubscriptionGapsBeforeClaimingFreshness`, `-count=50` | ok, 93.2s, zero races |

Baseline, unpatched, the convergence test raced within four runs
(`subscription.go:101` vs `relay.go:685`).

And the gate itself. `make check` — red on a clean tree for ten sessions, on
account of this race alone — passes with the fork in place:

```
make check     ->  exit 0, 214 packages ok, 0 data races, 0 failures
```

That is the whole suite: `test`, `vet`, `race`, `api-contract`, the five
acceptance suites and `acceptance-postgres`. `go build ./...`, `go vet ./...` and
`make image` are clean alongside it.

## What was landed

The owner's decision was to carry the patched fork rather than stay red waiting
on an upstream that cannot be reached without a key. Landed:

* `third_party/fiatjaf.com/nostr/` — upstream `v0.0.0-20260708011110-a7bfc0e9da62`
  copied verbatim, with the patch above applied. Nothing else is changed.
* `go.mod` — one line: `replace fiatjaf.com/nostr => ./third_party/fiatjaf.com/nostr`.
  `go.sum` is untouched, and the `require` line still names the version we forked
  from, which is what tells the verifier what to diff against.
* `scripts/verify-nostr-fork.sh` (`make nostr-fork-verify`) — re-downloads that
  release, applies the patch, and diffs the result against the vendored tree.
  It fails on any drift, so "verbatim plus one patch" is checked, not trusted.
* `scripts/race-load-test.sh` (`make race-load`) — the load-test harness, plus a
  `--prove-necessary` mode described below.
* `internal/nostr/liveness_partial_test.go` — the `//go:build !race` exclusion is
  **removed**. That test only ever carried the tag because of this race; with the
  fork it is clean under `-race`, so it now runs in the `race` target and serves
  as the fork's canary.
* `third_party/README.md` — provenance, licence, and the two handling rules
  (never edit the vendored tree directly; never re-sync without re-applying).
* `Dockerfile` — one extra `COPY third_party ./third_party` *before*
  `go mod download`. This is not cosmetic: a `replace` to a local path makes the
  replacement tree part of the module graph, so `go mod download` fails outright
  if the directory is absent, and the image build previously copied `go.mod` and
  `go.sum` alone at that point. Copying the fork as its own layer, ahead of
  `COPY . .`, keeps the dependency layer cacheable. `make image` was verified
  after the change. CI needs nothing: it uses a full `actions/checkout` with no
  sparse paths and no `go mod verify`.

The fork is a nested module with its own `go.mod`, so `./...` does not descend
into it: it is never built or vetted as part of this module's own package set,
only consumed through the `replace`.

## Retiring the fork

The fork is a liability, not an asset, and should be dropped as soon as it stops
being load-bearing. The exit criterion, stated honestly:

1. **An operator with a nostr key files the defect upstream**, attaching
   `gonostr-subscription-race.patch`, at the ngit remote named under "(b) Upstream report" above. This
   is `nostrig-jzr`'s standing OPERATOR ACTION. Nothing in this repository can do
   it, and until someone does, step 2 cannot begin.
2. **Upstream fixes it** — by taking this patch or by some other means.
3. **A published version contains the fix**, and we bump the pin to it.
4. Then, and only then: drop the `replace`, delete `third_party/fiatjaf.com/nostr/`,
   delete `scripts/verify-nostr-fork.sh` and the `nostr-fork-verify` target, and
   keep `TestFetchKeepsThePartialDeliveryOfAStreamThatDied` running under `-race`
   as the permanent guard.

Before deleting anything, run

```bash
./scripts/race-load-test.sh --prove-necessary
```

which drops the `replace`, re-runs the deterministic canary against stock
upstream, and restores the directive. It prints `STILL RACES` (keep the fork) or
`CLEAN` (upstream fixed it; proceed). Today it prints `STILL RACES`.

Three things worth being honest about rather than discovering later:

* **This may never happen.** Upstream is a nostr-native remote with no
  conventional issue tracker and no response-time expectation. If step 1 or 2
  stalls indefinitely, the fork is permanent in practice. That is a worse outcome
  than an upstream fix but a better one than a red `make check`, which is the
  trade the owner accepted.
* **The bump will cost a migration regardless.** Every upstream version newer than
  our pin changes `EndOfStoredEvents` from `chan struct{}` to
  `chan EndOfStoredEvent`, which lands on `internal/nostr/client.go:826`. Whoever
  performs step 3 pays for that separately from the race.
* **Re-syncing the fork for an unrelated reason is the likeliest way to lose the
  patch.** If a future change needs a newer `fiatjaf.com/nostr` before upstream
  fixes this, the patch must be re-applied to the new base and
  `docs/designs/gonostr-subscription-race.patch` updated. Forgetting is not
  silent: the canary starts reporting a data race and `make check` goes red.
  `make nostr-fork-verify` will also fail, because the recorded base version and
  the vendored tree will no longer agree.

`nostrig-uyjt` closes as a duplicate of `nostrig-jzr`; `nostrig-jzr` stays open,
because it is the upstream filing, and the filing has not happened.
