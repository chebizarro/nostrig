# Slop Audit — Nostr Edge Packages

**Date:** 2026-09-21
**Scope:** `internal/nostr` (7.7k LOC), `internal/coordination`, `internal/notificationworker`, `internal/notificationauthority`, `internal/hygiene`, `internal/sentinel`, `internal/epochcustody`, `internal/identitydaemon`, `internal/blossom`, `internal/backup`, `internal/mutationqueue`, `internal/durable` — 102 non-test Go files, ~28k LOC.
**Mode:** Read-only. No code was edited.
**Target:** Code that *works* but is the **wrong shape** — kludges standing in for the correct implementation, and quality patterns imposing avoidable maintenance cost. Not a bug hunt.

Out of scope per instructions and deliberately **not** reported: protocol semantics (polling vs REQ, EOSE/OK/CLOSED observation, AUTH flow, timeout-driven closes), stubs/missing features, style preferences, backoff `time.Sleep`, `relay.example` fixtures, frame builders inside relay implementations.

---

## Scope notes — what came back clean

Three of the highest-value hypotheses in the brief were checked and **found clean**. Recording them so they are not re-litigated:

- **Hand-rolled crypto / NIP-44 / NIP-59 sealing: none.** Every encryption and sealing path delegates to the vendored fork: `nip44.Encrypt`/`Decrypt`/`GenerateConversationKey` at `internal/blossom/blossom.go:116,185`, `internal/nostr/sealed_content.go:50,77`, `internal/nostr/notification_preferences_seal.go:71,76,190,194,301,310,337,341`, `internal/nostr/notification_preferences_decrypter.go:33,37`; `nip59.GiftWrap`/`GiftUnwrap` at `internal/nostr/notification_delivery.go:107,197` and `internal/nostr/team_key_distribution.go:192,269`. NIP-46 bunker via `nip46.ConnectBunker` at `internal/nostr/signer.go:151`.
- **Hand-rolled `["REQ"]`/`["EVENT"]` frames: none.** Zero occurrences of literal frame construction anywhere in scope or repo-wide outside `third_party/` and `internal/testsupport/fakerelay`.
- **Hardcoded `wss://` relay URLs outside config/tests: none** in any of the twelve scoped packages.
- **Hand-rolled NIP-65 relay-list parsing: none** in first-party code. `internal/nostr` uses `gonostr.Pool`.
- **`//nolint`, `recover()`, `fmt.Println` logging, emoji status logs, regexes >80 chars, `TODO`/`HACK` markers: zero occurrences** in scope.
- **`internal/blossom` is a legitimate policy wrapper**, not a pass-through: it owns mandatory NIP-44 sealing, envelope binding validation, and content-address verification (`blossom.go:88,108,128,138,153`). Not reported.
- **`internal/mutationqueue/eligibility.go` correctly delegates** to the `taskfabric` method registry rather than forking an allowlist (`eligibility.go:19-21`). Exemplary; not reported.

The findings below are therefore concentrated in **registry duplication, duplicated security policy, and duplicated local-state plumbing** — not in the protocol layer.

---

## Findings

| # | Severity | Code | Location | Observed |
|---|---|---|---|---|
| 1 | structural | C1/S4 | `internal/nostr/kinds.go:11-21` | 10 NIP-34 kinds hardcoded; all 10 exist as typed constants in the vendored fork |
| 2 | structural | C1/S4 | `internal/identitydaemon/challenge.go:21` + 2 more | NIP-98 kind 27235 declared 3× under 3 names in 3 packages |
| 3 | structural | S4/security | `internal/identitydaemon/network.go:145` vs `internal/notificationworker/webhook.go:459-487` | Two SSRF blocklists, already diverged by 6 prefixes |
| 4 | structural | S5/S1 | `internal/identitydaemon/challenge.go:111` + 6 more | `requireSameOrigin(x, x)` tautology used as a URL-validity check |
| 5 | structural | S4 | `internal/epochcustody/custody.go:394`, `internal/mutationqueue/store.go:586`, `internal/nostr/outbox.go:208`, `internal/nostr/relayhealth_store.go:127` | 4 hand-rolled flock implementations; 2 already diverged |
| 6 | drift | C1 | 67 sites repo-wide | Kind registries are untyped `int`, forcing `gonostr.Kind(...)` at every use |
| 7 | drift | C1 | `internal/nostr/publisher.go:387,399` | NIP-09 deletion kind as bare `gonostr.Kind(5)` |
| 8 | drift | C1 | `internal/protocol/kinds.go:23` | `KindGiftWrap = 1059` forks a constant two dependencies already export |
| 9 | drift | S4 | `internal/notificationworker/timer_facts.go:193-223` ≡ `customer_timer_facts.go:190-220` | 31 byte-identical lines |
| 10 | drift | S4 | `internal/sentinel/titles.go` vs `internal/search/duplicates.go:187-192` | Hand-copied sentinel with a demonstrably false justification |
| 11 | drift | S4 | `internal/backup/archive.go:357` | `payloadDigest` duplicates `indexstore.DigestBytes` |
| 12 | drift | C1 | `internal/nostr/outbox.go:1697` | `cleanRelayURLs` dedupes un-normalized URLs |
| 13 | drift | C1 | `internal/hygiene/relay_probe.go:102` | `validateRelayURL` duplicates `gonostr.IsValidRelayURL` |
| 14 | confidence | S2 | `internal/nostr/publisher.go:645-699` | 14 exported command builders, **zero** production callers |
| 15 | confidence | S5 | 41 sites across 8 files | `fmt.Errorf("%w: …: %v", Sentinel, err)` flattens the cause |
| 16 | confidence | S5 | `internal/identitydaemon/scim.go:291,385,419,462,588,619` | `_ = s.Reconcile(ctx)` discards state-reconciliation errors |
| 17 | confidence | needs review | `internal/nostr/outbox.go:1666-1694` | Relay rejection classified by substring-sniffing an error string |
| 18 | load | S1 | 28 sites across 14 files | `if ctx == nil` defensive ceremony |
| 19 | load | S5 | 6 sites | `_ = param` dead-parameter markers instead of `_` in the signature |
| 20 | load | S7 | `internal/nostr/notification_preferences_seal.go:201-212` | `reflect`-based typed-nil detection at a sealing boundary |
| 21 | load | S3 | 99 files | `nip34` import alias for a package named `nostr` holding non-NIP-34 code |
| 22 | load | S3 | `internal/nostr/outbox.go:820` vs `internal/identityadapter/adapter.go:52` | Two unrelated `RelayTransport` types |
| 23 | load | S4/S7 | `internal/nostr/publisher.go:39-88` and `:106-139` | `Publish`/`PublishSigned` near-duplicate relay loops |
| 24 | cosmetic | S1 | `internal/nostr/identifiers.go:142-146` | Output mutated to "satisfy hash-like heuristics" |
| 25 | cosmetic | S7 | `internal/sentinel/titles.go:5-12` | `map[string]bool` with one entry behind a function |

---

### 1. structural · C1/S4 · `internal/nostr/kinds.go:11-21`

`kinds.go` is split down the middle. Lines 7-9 correctly source three kinds from the generated registry (`cascadia.CAS_INTENT`, `cascadia.NIP51_TASK_COLLECTION`, `cascadia.CAS_CP_STATE`). Lines 11-21 then hardcode ten NIP-34 kinds as bare integers: `30617, 30618, 1617, 1618, 1619, 1621, 1630, 1631, 1632, 1633`.

**Correct shape.** All ten already exist as typed `Kind` constants in the vendored fork at `third_party/fiatjaf.com/nostr/kinds.go`: `KindRepositoryAnnouncement` (:538), `KindRepositoryState` (:539), `KindPatch` (:428), `KindGitPullRequest` (:429), `KindGitPullRequestUpdate` (:430), `KindIssue` (:431), `KindStatusOpen` (:433), `KindStatusApplied` (:434), `KindStatusClosed` (:435), `KindStatusDraft` (:436). The fork is a first-party `replace` target (`go.mod:65`) with its own verification gate (`Makefile:141`), so it is not an external-drift risk. Ten aliases collapse to ten one-line re-exports or direct use.

**Cost.** False confidence: the file's own doc comment says "Canonical Cascadia task-fabric kinds come from generated cascadia-go bindings," which is true of three constants and false of ten. A reader auditing kind hygiene sees a registry import and stops looking. Drift: these ten integers are the NIP-34 wire contract and are now maintained by hand in a file that claims to be generated-registry-backed.

---

### 2. structural · C1/S4 · `internal/identitydaemon/challenge.go:21`, `internal/protocol/kinds.go:35`, `internal/api/graphql/nip98.go:22`

Kind **27235** is declared three times, under three different names, in three packages:

- `internal/identitydaemon/challenge.go:21` — `ChallengeKind = 27235 // existing NIP-98 kind; this work allocates no new kind`
- `internal/protocol/kinds.go:35` — `KindAppInstallChallenge = 27235`, under a 10-line comment stating it is named there "so the signer and the verifier cannot drift apart about which kind a consent lives in"
- `internal/api/graphql/nip98.go:22` — `KindHTTPAuth = 27235`

The `protocol/kinds.go` comment states the exact purpose the other two copies defeat. `identitydaemon` already imports `internal/nostr` (`challenge.go:17`) and is one hop from `protocol`.

**Correct shape.** `gonostr.KindHTTPAuth` (`third_party/fiatjaf.com/nostr/kinds.go:507`), already typed as `Kind`. `cascadia-go/nip98/nip98.go:24` (`const Kind = 27235`) is a second existing source. Either way, one constant; the other two declarations delete.

**Cost.** Security surface and false confidence. 27235 is the kind an *authorization artifact* is signed under. Three independent declarations mean three places a kind change must land, and the one place that documents why co-location matters is not the one the signer at `challenge.go:39` reads.

---

### 3. structural · S4/security · `internal/identitydaemon/network.go:145-153` vs `internal/notificationworker/webhook.go:459-487`

Two hand-maintained private/reserved-address blocklists guard two outbound-fetch paths against SSRF.

`webhook.go:459-487` is the better one: 26 prefixes parsed once into package-level `netip.Prefix` vars. `network.go:145` is a `[]string` **literal re-declared inside the function body** and re-parsed via `netip.MustParsePrefix` on every call, with 18 prefixes.

They have already drifted. `network.go` omits `2001::/23`, `2002::/16`, `3fff::/20`, `64:ff9b:1::/48`, `::/128` and `192.88.99.0/24`. The `2000::/3` fallback at `network.go:151` does not catch the first three, because Teredo and 6to4 space sits *inside* `2000::/3`. The OIDC/SAML metadata fetcher therefore accepts addresses the webhook guard rejects.

**Correct shape.** One table in a leaf package. The repo already has the exact precedent: `internal/sentinel` exists solely to hold a shared value "without importing any domain package" (`internal/sentinel/titles.go:1-3`) and has zero imports. A sibling leaf holding the blocklist as package-level `netip.Prefix` vars — lifted verbatim from `webhook.go:459-487` — is smaller than maintaining two tables, and removes the per-call parse.

**Cost.** Security surface, and the drift is already realised rather than hypothetical. Two copies of one security policy also mean a reviewer who hardens one has no signal that the other exists.

---

### 4. structural · S5/S1 · `internal/identitydaemon/challenge.go:111`, `saml.go:64,67`, `saml_request.go:97,100` (×2), `runtime.go:76`

Seven call sites invoke `requireSameOrigin(x, x)` — the same argument twice — to mean "is `x` a canonical absolute HTTPS URL". `requireSameOrigin` (`network.go:157-167`) canonicalises both arguments and compares the results, so with identical inputs the comparison is tautological and only the parse error survives.

**Correct shape.** `canonicalHTTPS(raw)` (`network.go:121-139`) is the actual primitive; it already returns `error` as its fifth value and is what `requireSameOrigin` calls twice. `if _, _, _, _, err := canonicalHTTPS(x); err != nil` is the direct expression, at every one of the seven sites.

**Cost.** Cognitive load and false confidence on a security-relevant path. `requireSameOrigin(config.ACSURL, config.ACSURL)` reads to an auditor as an enforced same-origin check on the SAML ACS URL. It is not — it is a URL shape check wearing an origin check's name. The two genuine same-origin enforcements (`oidc.go:93,216`) become indistinguishable from the five that enforce nothing.

---

### 5. structural · S4 · `internal/epochcustody/custody.go:394-437`, `internal/mutationqueue/store.go:586-635`, `internal/nostr/outbox.go:208-225`, `internal/nostr/relayhealth_store.go:127-145`

Four hand-rolled `syscall.Flock` advisory-lock helpers in scope (seven repo-wide, adding `internal/taskfabric/journal.go:1181`, `internal/taskfabric/materializer_state.go:252`, `internal/abusebudget/store.go:185`). All four in scope guard a `durable.JSONFile` read-modify-write — i.e. they are the missing half of a primitive the repo already extracted.

They have visibly diverged into three behaviours:

- `outbox.go:217` and `relayhealth_store.go:137` use blocking `LOCK_EX`: no timeout, no context.
- `custody.go:394-437` and `store.go:586-635` are the same ~45-line polled `LOCK_EX|LOCK_NB` loop with identical doc comments ("It is polled rather than blocking so a stuck holder surfaces as a conflict instead of an unbounded hang") — but only `store.go:626-633` honours context during the poll, via `select` on `ctx.Done()` and a timer. `custody.go:435` still uses bare `time.Sleep(lockPollInterval)` and only samples `ctx.Err()` once per iteration. **This confirms the `time.Sleep` the brief flagged**: it is not a backoff, it is the poll interval of a lock acquisition that a sibling copy already converted to a context-aware wait.

`checkRegularFile` is likewise declared twice with identical bodies (`custody.go:374`, `store.go:119`).

**Correct shape.** `internal/durable`, whose package doc already states the intent — "small, reusable primitives for versioned local state… the command journal can share the same state directory and atomic persistence rules without coupling journal and relay-delivery schemas" (`internal/durable/jsonfile.go:1-3`). A `durable.FileLock(ctx, path, timeout)` returning `func()` is one function; four call sites become one line each and `checkRegularFile` deduplicates with it.

**Cost.** Drift already realised: a context-cancellation fix landed in one of two identical copies. Four copies means the next fix has three places to miss, and the blocking variants at `outbox.go` and `relayhealth_store.go` carry the unbounded hang the other two copies' comments say they exist to prevent.

---

### 6. drift · C1 · 67 sites repo-wide

`internal/protocol/kinds.go:12-35` and `internal/nostr/kinds.go:11-21` declare kinds as untyped integer constants. The fork types kinds as `type Kind uint16` (`third_party/fiatjaf.com/nostr/kinds.go:5`). Consequence: every consumer casts. 67 `gonostr.Kind(...)` conversions in non-test code, e.g. `internal/hygiene/relay_probe.go:54`, `internal/epochcustody/observe.go:100`, `internal/coordination/policy_loader.go:225`, `internal/nostr/maintainers.go:110`, `internal/converter/pipeline.go:252-254,317-320`, `internal/taskfabric/relay.go:1837`.

**Correct shape.** Declare the registry constants at the fork's type: `KindOperation gonostr.Kind = 1900`. All 67 conversions then delete, and an untyped integer can no longer be passed where a kind is expected.

**Cost.** Churn and load — the cast is noise at every filter and every comparison — plus a lost type check: today `gonostr.Kind(someUnrelatedInt)` compiles identically to `gonostr.Kind(protocol.KindOperation)`.

---

### 7. drift · C1 · `internal/nostr/publisher.go:387,399` (also `internal/beads/query.go:96`)

`BuildTaskTombstone` constructs `&gonostr.Event{Kind: gonostr.Kind(5), …}` and `ValidateTaskTombstone` checks `ev.Kind != gonostr.Kind(5)`. Kind 5 is NIP-09 deletion. A third site queries it at `internal/beads/query.go:96`.

**Correct shape.** `gonostr.KindDeletion` (`third_party/fiatjaf.com/nostr/kinds.go:390`), already `Kind`-typed, already imported into all three files as `gonostr`. Three-character-per-site change, no new declaration.

**Cost.** Drift and load: deletion is a destructive kind, and `gonostr.Kind(5)` at a build site and a validate site 12 lines apart must be kept in agreement by eye.

---

### 8. drift · C1 · `internal/protocol/kinds.go:23`

`KindGiftWrap = 1059` is declared with a comment explaining it is "named here so the query that asks for one and the receiver that opens one cannot drift apart." Two dependencies already export it: `cascadia.NIP59_GIFT_WRAP` (`cascadia-go/kinds.go:11`) and `gonostr.KindGiftWrap` (`third_party/fiatjaf.com/nostr/kinds.go:419`, typed).

`internal/nostr/kinds.go:7-9` demonstrates the cascadia import pattern works, and `internal/taskfabric/relay.go:1837` already uses `cascadia.NIP59_GIFT_WRAP` directly — so kind 1059 is referenced from two different sources within the same repo today.

**Correct shape.** Alias one of the two, or delete and use `gonostr.KindGiftWrap` at the single consumer (`internal/epochcustody/observe.go:100`).

**Cost.** Drift — two live sources for one transport kind — against a comment asserting single-sourcing.

---

### 9. drift · S4 · `internal/notificationworker/timer_facts.go:193-223` ≡ `internal/notificationworker/customer_timer_facts.go:190-220`

`BuildSLATimerEvaluationInput` and `buildCustomerSLATimerEvaluationInput` share a 31-line byte-identical tail: submitter parse, `Roots.ResolveRoot`, `RepositoryCoordinateOwner`, `Authority.ResolveRecipientRead`, `RecipientFacts` construction, and the preferences-matching loop with its `notificationPreferenceFacts` call and error wrap. The two functions diverge legitimately in their store reads and deadline derivation; the recipient/authority/preferences resolution is not a divergence, it is a copy.

**Correct shape.** Extract the 31 lines as `func (r IndexFactRepository) recipientFactsForIntake(ctx, request, source) (string, notification.RecipientFacts, error)` in the same package. Both call sites become three lines.

**Cost.** Drift on an authorization path. The block resolves *recipient read visibility* — a change to how visibility or preference-opening is handled must land twice, and there is no compiler or test signal if it lands once.

---

### 10. drift · S4 · `internal/sentinel/titles.go` vs `internal/search/duplicates.go:187-192` and `internal/taskmodel/model.go:1054-1056`

`internal/sentinel` is a 12-line package whose doc comment states its whole reason for existing: values "shared across layers… without importing any domain package" (`titles.go:1-3`). It has **zero imports**.

`internal/search/duplicates.go:187-192` hand-copies it anyway:

```go
// isSentinelTitle mirrors sentinel.IsSentinelTitle. The search package is a
// stdlib-only purity fold, so it cannot import internal/sentinel directly.
// When a new sentinel is added to internal/sentinel it must be duplicated here.
func isSentinelTitle(s string) bool { return s == "[purged]" }
```

The stated justification is false. `internal/sentinel` imports nothing at all, so importing it keeps `search` at stdlib-plus-one-leaf; it cannot transitively pull in a domain package because it has no edges. `internal/taskmodel/model.go:1054-1056` adds a third surface — a pure forwarding re-export `func IsSentinelTitle(s string) bool { return sentinel.IsSentinelTitle(s) }` — which four call sites use instead of the original.

**Correct shape.** `import "…/internal/sentinel"` in `search`, delete `isSentinelTitle`; delete the `taskmodel` re-export and point `internal/reconcile/reconcile.go:161` and `internal/beads/import.go:476,508` at `sentinel.IsSentinelTitle` directly.

**Cost.** False confidence, and a comment that *instructs future maintainers to duplicate*. The package was extracted to prevent exactly this and the extraction is defeated by a rationale that does not survive checking.

---

### 11. drift · S4 · `internal/backup/archive.go:357-360`

```go
func payloadDigest(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}
```

is line-for-line `indexstore.DigestBytes` (`internal/indexstore/types.go:799-802`). `internal/backup/archive.go:11` **already imports `indexstore`** and uses it for `RelayStream` and `ReasonCode` at `:177,179`. A third copy exists at `internal/beads/import.go:327` (`digestHex`).

**Correct shape.** `indexstore.DigestBytes`. Delete `payloadDigest`; the two call sites in `internal/backup/fingerprint.go:65,74` change name only.

**Cost.** Low individually, but this is the archive-integrity digest — it should have exactly one definition, and naming it three ways makes "is the backup digest the same digest the index uses" a question requiring a diff rather than a glance.

---

### 12. drift · C1 · `internal/nostr/outbox.go:1697-1712`

`cleanRelayURLs` trims whitespace and dedupes on the **raw** string. The pool it feeds normalizes: `Pool.EnsureRelay` calls `NormalizeURL(url)` at `third_party/fiatjaf.com/nostr/pool.go:139` (and at `:131, 195, 424, 480, 730, 762`). So `wss://relay.example` and `wss://relay.example/` survive dedup as two entries, then collapse to one connection — producing two `RelayDelivery` records and two acknowledgement slots for one relay, against quorum arithmetic (`requiredAcks`, `outbox.go:1608`) that counts entries.

**Correct shape.** `gonostr.NormalizeURL` (`third_party/fiatjaf.com/nostr/normalize.go:13`) before the dedup map, and `gonostr.IsValidRelayURL` (`third_party/fiatjaf.com/nostr/utils.go:13`) to drop non-relay entries. Both are already in the module this file imports as `gonostr`.

**Cost.** Fragility in quorum accounting, and a normalization boundary that exists in the dependency but not at the caller — the classic shape where two layers disagree about identity.

---

### 13. drift · C1 · `internal/hygiene/relay_probe.go:102-116`

`validateRelayURL` parses the URL, checks `Scheme != "ws" && Scheme != "wss"`, and checks `Host == ""`.

**Correct shape.** `gonostr.IsValidRelayURL` (`third_party/fiatjaf.com/nostr/utils.go:13-22`) is the same parse and the same scheme check. The file already imports `gonostr` (`relay_probe.go:12`). Keeping the local wrapper is defensible *only* for its richer error strings and the extra empty-host check; if those are wanted, it should delegate to `IsValidRelayURL` and add the host check, not re-derive both.

**Cost.** Low — drift on relay URL acceptance between the hygiene probe and the pool that actually dials. Reported for completeness of the C1 sweep. (Note `relay_probe.go:108` also uses `%v` rather than `%w` on the parse error — see finding 15.)

---

### 14. confidence · S2 · `internal/nostr/publisher.go:645-699`

Fourteen exported event builders — `BuildClaimDispatch`, `BuildClaimDispatchAtRevision`, `BuildAssignCommand`, `BuildAssignCommandAtRevision`, `BuildCloseCommand`, `BuildCloseCommandAtRevision`, `BuildQueueEnqueueCommand{,ForRepo,AtRevision}`, `BuildQueueDequeueCommand{,ForRepo,AtRevision}`, `BuildQueueListCommand{,ForRepo}` — have **zero production callers**. Verified by grep across `internal`, `cmd`, `sdk`, `test`. The only consumers are `internal/taskfabric/*_test.go` and `internal/nostr/publisher_test.go`.

Six of the fourteen have no callers at all, not even tests: `BuildClaimDispatchAtRevision`, `BuildAssignCommandAtRevision`, `BuildCloseCommand`, `BuildQueueEnqueueCommand`, `BuildQueueEnqueueCommandForRepo`, `BuildQueueDequeueCommand`, `BuildQueueDequeueCommandForRepo`, `BuildQueueListCommand`.

The surviving eight are also a forwarding lattice, not an API: `BuildQueueEnqueueCommand` → `…ForRepo` → `…AtRevision` → `BuildContextVMCommand`, each layer contributing one `""`.

**Correct shape.** Two subtractions. (a) Delete the eight with no callers at all. (b) Move the six that only tests use into a test-support package — the repo already has `internal/testsupport/` with `bdfixture`, `fakerelay` and `liveacceptance` for exactly this. `BuildContextVMCommand` (`publisher.go:624`) is the real primitive and stays.

**Cost.** False confidence, which is the expensive part: `internal/taskfabric/contextvm_test.go` and `serve_test.go` exercise the ContextVM server against commands built by a builder no shipping code path uses, so the tests certify agreement between two test-only artifacts. Plus a 14-symbol exported surface that reads as supported API.

---

### 15. confidence · S5 · 41 sites across 8 files

`fmt.Errorf("%w: <context>: %v", ErrSentinel, err)` — the sentinel is wrapped, the actual cause is flattened to text. Counts: `internal/mutationqueue/store.go` ×13, `internal/epochcustody/custody.go` ×7, `internal/backup/stream.go` ×6, `internal/backup/restore.go` ×5, `internal/nostr/team_key_distribution.go` ×4, `internal/mutationqueue/model.go` ×3, `internal/hygiene/snapshot.go` ×2, `internal/notificationworker/facts.go` ×1. Plus bare `%v` with no sentinel at `internal/hygiene/relay_probe.go:108`.

**Correct shape.** `fmt.Errorf("%w: <context>: %w", ErrSentinel, err)` — multiple `%w` verbs have been supported since Go 1.20 and this module is `go 1.25.0` (`go.mod:3`). No structural change; the verb changes.

**Cost.** Lost confidence in diagnosis. `errors.Is(err, fs.ErrPermission)` and `errors.As(err, &pathErr)` return false across every one of these boundaries, so an operator debugging a locked queue or an unreadable archive gets a string where a typed cause exists. These are the integrity paths — `ErrIntegrity`, `ErrArchiveIntegrity`, `ErrForeignEnvelope` — where the cause matters most.

---

### 16. confidence · S5 · `internal/identitydaemon/scim.go:291,385,419,462,588,619` and `scim_store.go:332`

Six `_ = s.Reconcile(r.Context())` calls discard the error from the SCIM reconciliation pass, each immediately before re-reading the record the reconcile was supposed to have updated (`scim.go:292,386,463`). A failed reconcile is therefore indistinguishable from a successful one, and the handler returns the pre-reconcile record as if it were post-reconcile. `scim_store.go:332` additionally has a bare `_ = users` discarding a computed value.

**Correct shape.** Reconcile already returns `error`; the handlers already have an error path (`scimError`, `scim.go:219`). Either propagate, or — if a reconcile failure genuinely should not fail the request — log it. There is no third correct option, and `_ =` is a silent choice of neither.

**Cost.** Swallowed errors on an identity-provisioning state path, which is the category where silent partial success is most expensive. Six sites means no single reviewer sees it as a pattern.

---

### 17. confidence · **needs review** · `internal/nostr/outbox.go:1666-1694`

`publishFailureReason` classifies a delivery failure by lowercasing `cause.Error()` and substring-matching a hand-maintained table of eight NIP-01 machine-readable prefixes (`nip01RejectionPrefixes`, `:1666-1668`), looking for each prefix at the start of the message *or* after a space.

This is a string-typed reconstruction of information that was structured one layer down. It is **not** reported as a straightforward finding, because the cause is in the vendored fork: `Relay.Publish` flattens the OK frame's reason into an untyped error at `third_party/fiatjaf.com/nostr/relay.go:528-529` (`err = fmt.Errorf("msg: %s", reason)`). With that API, `outbox.go` has no structured value to read, and the substring table is a reasonable local response.

**Marked needs review** rather than actionable: the correct shape (a `PublishError{OK bool; Reason string}` type in the fork, plus an `errors.As` here) is a change to vendored code with its own verification gate (`Makefile:141`, `scripts/verify-nostr-fork.sh`), and sizing that against the ~30 lines it would remove is an owner decision. Noting it so the fork-side option is on the record.

**Cost if left.** Fragility: `strings.Contains(message, " "+prefix)` matches `"error:"` anywhere after a space, so a transport error whose message happens to contain `" error:"` is classified as a relay rejection. The comment at `:1678-1681` argues this is safe because classification is "a labelling decision and never an admission decision" — which is true today and is load-bearing on that remaining true.

---

### 18. load · S1 · 28 sites across 14 files

`if ctx == nil { return …, fmt.Errorf("context is nil") }` appears 28 times: `internal/nostr/signer.go` ×5, `internal/nostr/outbox.go` ×5, `internal/nostr/client.go` ×3, `internal/nostr/notification_preferences_decrypter.go` ×3, `internal/nostr/publisher.go` ×2, `internal/nostr/notification_preferences_seal.go` ×2, and one each in `internal/backup/create.go:90`, `restore.go:93`, `internal/coordination/policy_loader.go:209`, `internal/notificationworker/{worker.go:109, adapter.go:178, timer_scheduler.go:55, wrap_publisher.go:32, daemon.go:113}`.

**Correct shape.** Deletion. A nil `context.Context` is a programming error, not an input condition — `staticcheck` SA1012 flags passing one, and every caller in this repo passes a real context. Where a nil ctx would genuinely arrive, the nil-pointer panic is the correct and more informative outcome.

**Cost.** Load and false confidence: 28 branches that no test can meaningfully exercise, each with a bespoke error string, at the top of the functions a reader most wants to understand. They also crowd out the *useful* guards beside them (`signer == nil`, `p.pool == nil`), making the whole preamble read as skippable.

---

### 19. load · S5 · 6 sites

`_ = ctx` / `_ = payload` / `_ = scope` / `_ = users` used as in-body markers that a parameter is intentionally unused: `internal/coordination/repository_policy.go:25,26`, `internal/coordination/retention_policy.go:78`, `internal/coordination/cycle.go:102`, `internal/identitydaemon/scim_store.go:332`, `internal/identitydaemon/saml/parse.go:129`.

**Correct shape.** Go already expresses this in the signature: `func (a *IndexerAuthorizer) DecidePolicy(_ context.Context, event indexer.AuthorizedEvent, _ protocol.RepositoryPolicy) (…)`. The intent moves to where a caller reads it, and the body loses two statements.

**Cost.** Load, and a small correctness hazard: `_ = payload` at `retention_policy.go:78` sits *below* a five-line comment explaining why the payload is deliberately not consulted. If someone later starts using `payload`, the discard statement remains, compiles, and the comment silently becomes wrong. An unnamed parameter cannot rot that way.

---

### 20. load · S7 · `internal/nostr/notification_preferences_seal.go:201-212`

`nilDecrypter` uses `reflect.ValueOf(decrypter).Kind()` and `IsNil()` to detect an interface holding a typed nil, and is called at the top of a sealed-preferences open path (`:140`).

**Correct shape.** Do not let a typed nil in. `Decrypter` (`:53`) has exactly one production implementation path; a constructor that rejects nil at construction time, or a caller-side `if d == nil` at the one place the value originates, removes the need for reflection entirely.

**Cost.** Reflection at an encryption boundary to compensate for a construction-site invariant that is not enforced. It works, but it means the type `Decrypter` does not mean "a usable decrypter", and every future consumer must know to call `nilDecrypter` rather than `!= nil`.

---

### 21. load · S3 · 99 non-test files

`nip34 "github.com/chebizarro/nostrig/internal/nostr"` — the package is named `nostr`, and the aliased name describes roughly 10 of its 44 files. `internal/nostr` holds the outbox, the reliable publisher, relay health, NIP-46 signing, NIP-44 sealed content, NIP-59 delivery, team key distribution and the Manifest v3 schema — almost none of it NIP-34.

Worth flagging because it actively misdirects: `internal/identitydaemon/challenge.go:17` imports `nip34` to obtain `nip34.Signer` for a **NIP-98** challenge, so the import line asserts the wrong NIP in a file about a third one.

**Correct shape.** Drop the alias (the package name `nostr` is already distinct from the `gonostr` alias used for the fork), or alias it to something true of the package.

**Cost.** Load at 99 import sites, and a misleading signal in exactly the security-artifact file where kind provenance matters (see finding 2).

---

### 22. load · S3 · `internal/nostr/outbox.go:820` vs `internal/identityadapter/adapter.go:52`

`nostr.RelayTransport` is an interface with one method (`Publish`). `identityadapter.RelayTransport` is a concrete struct wrapping a `*cliapp.Runtime` with an `Execute` method. Unrelated shapes, same name, both reachable in files that import both packages — and `internal/identityadapter/adapter_test.go:118` type-asserts against one while `internal/nostr/outbox_test.go:90` takes the other as a parameter.

**Correct shape.** Rename the concrete one — `identityadapter.RelayExecutor` matches its actual method.

**Cost.** Load only; no behavioural risk, since the two never meet in one expression today. Listed because it is cheap to fix and the ambiguity compounds with finding 21.

---

### 23. load · S4/S7 · `internal/nostr/publisher.go:39-88` and `:106-139`

`Publisher.Publish` and `Publisher.PublishSigned` are near-identical: same preamble guards, same `for _, relayURL := range relays` loop, same `p.pool.EnsureRelay` + `fmt.Sprintf("connect: %v", err)` + `relay.Publish` + `RelayPublishResult` accumulation. `Publish` additionally signs unsigned events inside the loop; `PublishSigned` refuses unsigned input up front.

Separately, `Publisher` (`:35`) and `ReliablePublisher` (`outbox.go:858`) are two publisher types over the same `gonostr.Pool`, of which only the latter owns policy (outbox durability, quorum, circuit breaking, relay health).

**Correct shape.** `Publish` is expressible as "sign, then `PublishSigned`" — the signing loop (`:63-71`) hoists out of the relay loop, which is also what the `PublishSigned` doc comment at `:95-99` argues is correct ("Publish signs before sending, which is exactly wrong for an event carrying proof of work"). One relay loop remains.

**Cost.** Load and drift: two copies of the per-relay result-accumulation contract, including the `"connect: "` prefix that callers string-match. Note the `%v` at `:33` and `:60` — `fmt.Sprintf("connect: %v", err)` discards the cause into a `string` field, which is finding 15 in structural form.

---

### 24. cosmetic · S1 · `internal/nostr/identifiers.go:142-146`

```go
// Ensure at least one digit to satisfy hash-like heuristics.
if !hasDigit(s) {
	d := byte('0' + (sum[8] % 10))
	s = s[:beadsSuffixLen-1] + string(d)
}
```

`beadsHashSuffix` mutates its own output so that some unnamed downstream "hash-like heuristic" will accept it. No such heuristic exists in this repo — grep for `hasDigit` returns only this function and its one use.

**Correct shape.** Delete, or name the consumer. If a real validator requires a digit, that requirement belongs in `ParseDisplayAlias` (`:158`), which already validates suffix charset and length and is the function that defines what a valid suffix is.

**Cost.** Cosmetic, but it is a kludge with no identified beneficiary that silently reduces the suffix's entropy by replacing its last character. A reader cannot evaluate whether it is still needed because the comment names no consumer.

---

### 25. cosmetic · S7 · `internal/sentinel/titles.go:5-12`

```go
var sentinelTitles = map[string]bool{"[purged]": true}
func IsSentinelTitle(s string) bool { return sentinelTitles[s] }
```

A package-level map with one entry, behind a function, for one string comparison.

**Correct shape.** `const SentinelPurged = "[purged]"` plus the predicate, or keep the predicate and drop the map. Note this is *not* an argument to delete the package — finding 3 proposes using it as precedent, and finding 10 shows its existence is load-bearing.

**Cost.** Cosmetic. Listed because the map is what makes the function look expensive enough to justify the `search` package's copy in finding 10.

---

## Top 5

1. **Finding 1 — `internal/nostr/kinds.go:11-21`: ten NIP-34 kinds hardcoded beside three registry-sourced ones.** All ten exist as typed constants in the vendored fork (`third_party/fiatjaf.com/nostr/kinds.go:428-436,538-539`). The file's doc comment claims registry provenance that holds for three of thirteen. Highest-leverage C1 fix in scope: ten one-line aliases, and the file stops lying about itself.

2. **Finding 3 — two divergent SSRF blocklists.** `internal/identitydaemon/network.go:145-153` (18 prefixes, re-parsed per call) vs `internal/notificationworker/webhook.go:459-487` (26 prefixes, package-level). Already drifted by six prefixes including `2001::/23` and `2002::/16`, which the `2000::/3` fallback at `network.go:151` does not cover. One security policy, two copies, drift realised. Precedent for the shared leaf package already exists at `internal/sentinel/titles.go:1-3`.

3. **Finding 5 — four hand-rolled flock implementations, two already diverged.** `outbox.go:208` and `relayhealth_store.go:127` block unboundedly; `custody.go:394` and `store.go:586` are the same polled loop, but only `store.go:626-633` honours context — `custody.go:435` still polls with `time.Sleep`. `internal/durable` exists for precisely this ("small, reusable primitives for versioned local state", `jsonfile.go:1-3`) and already owns the write half of every one of these call sites.

4. **Finding 4 — `requireSameOrigin(x, x)` at seven sites.** A tautological self-comparison standing in for "is this a canonical HTTPS URL", on SAML ACS URLs, SAML entity IDs, SSO URLs and the daemon's public base URL. `canonicalHTTPS` (`network.go:121`) is the primitive and already returns the only error that survives. Makes five sites that enforce nothing indistinguishable from the two that genuinely enforce same-origin (`oidc.go:93,216`).

5. **Finding 14 — fourteen exported command builders with zero production callers.** `publisher.go:645-699`. Eight have no callers at all; the other six are used only by `internal/taskfabric/*_test.go`, which exercises the ContextVM server against commands no shipping path produces. Pure subtraction: delete eight, move six to `internal/testsupport/`.

**Honourable mention — Finding 10**, for being the clearest single artefact of agent-shaped drift in scope: a hand-copied sentinel whose comment instructs future maintainers to keep duplicating it, justified by a claim ("the search package… cannot import internal/sentinel directly") that is false — `internal/sentinel` has zero imports, which is the entire reason it was extracted.
