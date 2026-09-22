# Slop Audit — `internal/indexer` + `internal/indexstore`

**Date:** 2026-09-21
**Scope:** `internal/indexer` (~34.3k LOC incl. tests), `internal/indexstore` (~25.9k LOC incl. tests, plus `postgres/`, `sqlite/`, `sqlcore/`, `storetest/`)
**Mode:** Read-only. No code was edited.
**Question asked:** not "where are the bugs" — "where does working code have the wrong shape?"

Every finding below states (1) the correct shape, cited to a real library call, an existing helper in this repo, or a deletion, and (2) the concrete cost of leaving it. Findings where the correct shape would be *larger* than what exists are marked **needs review** and are listed separately.

---

## Summary

The two packages are not sloppy in the usual ways. There is **no** `Println`-as-logging, **no** `//nolint`, **no** `time.Sleep` in tests, **no** regex over 80 characters, **no** ghost dependencies, and the `indexstore` root-vs-`sqlcore` split is genuinely clean (types and canonicalizers in the root, SQL in `sqlcore`, no rule written twice). The `recover()` in `isolation.go` is a narrow, stack-preserving, correctly-scoped containment barrier, not a blanket swallow.

What *is* wrong is shape, and it is concentrated in four places:

1. **A 30-way optional-interface lattice with one production implementation**, consumed through 35 runtime type assertions that make a fail-closed contract uncheckable by the compiler.
2. **2,938 lines of hand-maintained PostgreSQL DDL** that are mechanically derivable from the 2,336 SQLite lines and whose own header claims to be generated — by a generator that does not exist.
3. **The same 26-arm entity dispatch written twice inside one function** in `verify.go`, the second copy discarding every decode error, with three entity types that the first copy never covers.
4. **A shared backend-conformance suite that covers 14 of 38 `sqlcore` families**, leaving the two largest (`hierarchy.go` 632 lines, `intake.go` 595 lines) exercised against SQLite only or not at all.

---

## Findings

| # | Sev | Code | Location | Observed |
|---|-----|------|----------|----------|
| 1 | **structural** | S7 | `internal/indexer/interfaces.go:38–290`, `authorization.go:24–340` | 30 optional authorizer interfaces; one production implementation; 35 type assertions |
| 2 | **structural** | S7/S5 | `internal/indexer/task_owner.go:272–301` | Fabricated `gonostr.Event` with sentinel ID/pubkey to satisfy `materializer.RestoreTask` |
| 3 | **drift** | S4 | `internal/indexstore/postgres/migrations/*.sql` (28 files, 2,938 lines) | Hand-maintained mechanical copy of the SQLite set; header claims "Generated", no generator exists |
| 4 | **drift** | S4/S5 | `internal/indexer/verify.go:144–375` vs `416–502` | Same 26-arm `switch body.Type` twice in one function; second copy discards all decode errors |
| 5 | **drift** | S4 | `internal/indexer/indexer.go:24–86`, 18 files | 30 identical `struct{ mu sync.Mutex }` types + 30 `sync.Map` fields + 30 accessors + 30 unchecked assertions |
| 6 | **drift** | S4 | `internal/indexer/rebuild.go` (12 sites) | 12 copies of an identical 20-line decode preamble across 15 `rebuild*Projections` functions |
| 7 | **confidence** | S2 | `internal/indexstore/storetest/conformance.go:22–38` | 14 shared contracts for 38 `sqlcore` families; `sqlcore/intake.go` has zero `indexstore` tests |
| 8 | **confidence** | S5/S3 | 33 sites, incl. `owner_round.go:344–374`, `task_owner.go:181–189`, `intake.go:115–777` | Every `closeGap` caller discards the error; the justifying comment cites a case `closeGap` already handles |
| 9 | **confidence** | S5 | `rebuild.go:2005–2030`, `checkpoint.go:197`, `gate_owner.go:125`, `verify_deep.go:150` | Discarded `store.Write` / `store.View` errors |
| 10 | **confidence** | S5/S7 | `internal/indexer/intake.go:811–813` | Fail-**open** `return nil` when the `IntakePolicyResolver` assertion fails, inside a fail-closed doctrine |
| 11 | **confidence** | S2 | `internal/indexstore/sqlite/saved_view_test.go`, `cycle_test.go` | Dialect-neutral store assertions duplicated from `storetest/`, so only SQLite runs them |
| 12 | **load** | S4 | `rebuild.go:998,1363,1377,1514,1531,1695,1704,1713` | 8 hand-rolled `sorted*Keys`; 3 sibling helpers in the same files are already generic |
| 13 | **load** | S4 | `internal/indexer/owner_round.go:28–54` vs `66–87` | Two 26-line functions identical except `RLock`/`Lock` |
| 14 | **load** | S4 | `internal/indexer/*.go` (43 sites) | 43 copies of the "open View tx → `ActiveGeneration` → call `tx.X`" read wrapper |
| 15 | **load** | C2 | 141 sites (`indexer` 72, `indexstore` 69) | `fmt.Errorf("%w: …: %v", sentinel, …, err)` — inner error flattened |
| 16 | **load** | S1/S3 | `internal/indexer/verify_deep.go:404–440` | Unreachable `"task"`/`"memory"` guard; comment names three families, code checks two; hand-maintained family literal |
| 17 | **load** | S2/S7 | `internal/indexer/interfaces_test.go:13–72` | `fakeAuthorizer` returns its own constructor fields; the test could call the function directly |
| 18 | **cosmetic** | C2 | `internal/indexstore/storetest/*.go` (44 sites) | `context.Background()` in a package that already holds `*testing.T` |

---

### 1 — 30 optional authorizer interfaces, one production implementation
**structural · S7 · `internal/indexer/interfaces.go:38–290`, `internal/indexer/authorization.go:24–340`**

`interfaces.go` declares 31 interfaces. Thirty of them are entity-family authorizers, and I counted production (non-`_test.go`) implementations for every method on every one. The result:

| Interface | Methods | Production impls | Where | Verdict |
|---|---|---|---|---|
| `Authorizer` | 2 | 4 | `coordination/authorizer.go:116`, `history/relay.go:389`, `testsupport/bdfixture/index.go:748`, (`coordination.PolicyAuthorizer` is a different return type) | **keep** — the one real seam; two genuine consumers |
| `RelaySource`, `RelaySubscription` | 2 / 3 | ≥1 + frozen-relay replay impl | `nostr_source.go`, `history/relay.go` | **keep** — I/O boundary with a real second implementation |
| `MemoryAuthorizer` | 2 | 2 | `history/relay.go:397`, `bdfixture/index.go:759` | **borderline** — both are non-`coordination` replay shims, not policy |
| `CollaborationEntityAuthorizer` | 2 | **1** | `coordination/authorizer.go:152,156` | **S7** |
| `OrganizationTeamAuthorizer` | 2 | **1** | `coordination/team_policy.go:36,41` | **S7** |
| `RoleGrantAuthorizer` | 1 | **1** | `coordination/team_policy.go:63` | **S7** |
| `WorkflowConfigurationAuthorizer` | 1 | **1** | `coordination/workflow.go:121` | **S7** |
| `TemplateAuthorizer` | 1 | **1** | `coordination/template.go:69` | **S7** |
| `SecurityOperationAuthorizer` | 1 | **1** | `coordination/team_policy.go:82` | **S7** |
| `IntakeAuthorizer` | 3 | **1** | `coordination/intake.go:82,106,134` | **S7** |
| `IntakePolicyResolver` | 1 | **1** | `coordination/intake.go:203` | **S7** (see finding 10) |
| `ProjectAuthorizer` | 1 | **1** | `coordination/project.go:185` | **S7** |
| `CustomerAuthorizer` | 1 | **1** | `coordination/customer.go:27` | **S7** |
| `ConversationAuthorizer` | 2 | **1** | `coordination/conversation.go:22,36` | **S7** |
| `SLAPolicyAuthorizer` | 1 | **1** | `coordination/sla_policy.go:21` | **S7** |
| `AbuseBudgetAuthorizer` | 1 | **1** | `coordination/abuse_budget.go:29` | **S7** |
| `RetentionPolicyAuthorizer` | 1 | **1** | `coordination/retention_policy.go:41` | **S7** |
| `PolicyAuthorizer` | 1 | **1** | `coordination/repository_policy.go:24` | **S7** |
| `CompactionRecordAuthorizer` | 1 | **1** | `coordination/retention_policy.go:70` | **S7** |
| `IdentityAuthorizer` | 2 | **1** | `coordination/identity.go:20,33` | **S7** |
| `RoutingRulesAuthorizer` | 1 | **1** | `coordination/routing_rules.go:21` | **S7** |
| `CycleAuthorizer` | 1 | **1** | `coordination/cycle.go:176` | **S7** |
| `SavedViewAuthorizer` | 1 | **1** | `coordination/saved_view.go:128` | **S7** |
| `DashboardAuthorizer` | 1 | **1** | `coordination/dashboard.go:61` | **S7** |
| `AppRegistrationAuthorizer` | 1 | **1** | `coordination/app_registration.go:50` | **S7** |
| `ViewUserIntentAuthorizer` | 1 | **1** | `coordination/saved_view.go:234` | **S7** |
| `NotificationPreferencesAuthorizer` | 1 | **1** | `coordination/notification.go:78` | **S7** |
| `InboxStateAuthorizer` | 1 | **1** | `coordination/notification.go:92` | **S7** |
| `NotificationDeliveryAuthorizer` | 1 | **1** | `coordination/notification.go:174` | **S7** |
| `ProjectHealthAuthorizer` | 1 | **1** | `coordination/project.go:270` | **S7** |

**Twenty-seven of the thirty resolve to exactly one production type: `*coordination.IndexerAuthorizer`.** The interfaces do not carve a boundary — they carve *one struct* into 27 named slices, each with a `_test.go` fake on the other side.

The cost is not the interfaces themselves; it is the consumption pattern they force. `authorization.go` contains 35 runtime type assertions of the form:

```go
authorizer, ok := i.authorizer.(TemplateAuthorizer)   // authorization.go:96
if !ok {
    return FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("template authorization resolver is unavailable"))
}
```

repeated verbatim 32 times with only the interface name and the noun in the error string changing.

Each interface's doc comment justifies its separateness with the same sentence — "so an Indexer configured with an authorizer that predates templates keeps compiling and leaves template entities unresolved instead of admitting them" (`interfaces.go:81–85`, and near-identically at `:57`, `:71`, `:131`, `:219`, `:227`, `:235`). That is an S3 narrative comment defending a property the repo does not need: there is one authorizer, it lives in the same module, and a missing method would be a *compile error caught in CI* rather than a silent runtime quarantine. The design pays a permanent runtime cost to buy compile-time tolerance for a version skew that cannot occur inside a single Go module.

**Correct shape:** collapse the 27 single-implementation interfaces into the existing `Authorizer` interface (`interfaces.go:38`) — the one seam that genuinely has multiple production implementations (`coordination/authorizer.go:116`, `history/relay.go:389`, `testsupport/bdfixture/index.go:748`). `*coordination.IndexerAuthorizer` already implements every method, so widening `Authorizer` is a pure deletion on the production side: 27 interface declarations and ~200 lines of doc comment go, 32 type-assertion blocks in `authorization.go` collapse to direct calls, and `authorization.go` loses roughly half its 645 lines. The `history.frozenRelayAuthorizer` (`history/relay.go:389–401`) implements only 4 of the methods today and would need the rest — but its existing four bodies are one-line constant returns, so that is a mechanical addition, not a design problem.

**Cost of leaving it:** (a) *false confidence* — the phrase "fail-closed" appears in 20 doc comments, but the mechanism enforcing it is a runtime `ok` check the compiler never sees. Finding 10 below is that mechanism failing exactly once, silently, in production code. (b) *churn* — adding entity family #31 requires touching `interfaces.go`, `authorization.go`, `coordination/`, and every test fake, in four coordinated edits, none of which the compiler will force you to complete. (c) *cognitive load* — a reader tracing "who decides whether this template is admitted" must resolve a type assertion, find the one concrete type, and then discover that the interface never mattered.

---

### 2 — A fabricated Nostr event manufactured to satisfy a function signature
**structural · S7/S5 · `internal/indexer/task_owner.go:272–301`**

`localCheckpointEvent` builds a `*gonostr.Event` out of a `protocol.TaskCheckpointV3` the caller already holds — re-marshalling the content, re-deriving the `d` tag, hand-rebuilding twelve tags — and finishes with:

```go
id, _ := gonostr.IDFromHex(strings.Repeat("1", 64))      // task_owner.go:298
pubkey, _ := gonostr.PubKeyFromHex(strings.Repeat("2", 64))
return &gonostr.Event{ID: id, PubKey: pubkey, ...}
```

It exists only because `materializer.RestoreTask` takes an event (`internal/materializer/bootstrap.go:19`). And the very first thing `RestoreTask` does is turn it straight back into a checkpoint:

```go
checkpoint, err := protocol.ValidateTaskCheckpointEvent(checkpointEvent)   // bootstrap.go:20
if checkpointEvent.ID.Hex() == strings.Repeat("0", 64) || checkpointEvent.PubKey.Hex() == strings.Repeat("0", 64) {
    return nil, materializerError(CodeInvalidEvent, "verified checkpoint ID and signer are required")
}
```

So the indexer does `TaskCheckpointV3 → JSON → fake event → validate → TaskCheckpointV3`, and the sentinel constants `"1"*64` and `"2"*64` are chosen specifically to walk past the guard that says a verified ID and signer are required. The four indexer call sites are `checkpoint.go:72`, `checkpoint.go:115`, `task_owner.go:246`, `rebuild.go:1853`. The five `internal/taskfabric` call sites (`mutation_bundle.go:217`, `materializer_state.go:106`, `comment_mutation.go:86`, `compensation.go:333`) pass *real* signed events — so the event-shaped signature is right for them and wrong for the indexer.

**Correct shape:** add `materializer.RestoreTaskFromCheckpoint(config, *protocol.TaskCheckpointV3, basis, authority)` and make the existing `RestoreTask` a three-line wrapper that calls `protocol.ValidateTaskCheckpointEvent` (`internal/protocol/validate.go:370`) and delegates. The body already exists — it is `bootstrap.go:20` onward. On the indexer side this is a pure deletion: `localCheckpointEvent` (30 lines, including four swallowed errors at `:273`, `:274`, `:298`, `:299`) goes away entirely.

**Cost of leaving it:** *security surface and false confidence.* `RestoreTask`'s zero-check reads as "this checkpoint came from a verified signed event." For four of nine call sites it means nothing — the ID is a hardcoded string of ones. Any future strengthening of that guard (signature check, pubkey allowlist, ID recomputation) will either break the indexer or, worse, be written to accommodate the sentinel and thereby be permanently defanged. Secondary cost: the hand-rebuilt tag set at `:277–296` duplicates whatever canonical checkpoint-event construction lives elsewhere and will drift the first time a tag is added.

---

### 3 — 2,938 lines of PostgreSQL DDL that claim to be generated but are not
**drift · S4 · `internal/indexstore/postgres/migrations/` (28 files, 2,938 lines) vs `internal/indexstore/sqlite/migrations/` (28 files, 2,336 lines)**

Every PostgreSQL migration opens with this header (`postgres/migrations/0001_corpus_and_coverage.sql:1–22`):

> `-- PostgreSQL mirror of 0001_corpus_and_coverage.sql`
> `-- Generated from the SQLite migration of the same version and kept in lockstep with it`
> `-- Dialect deltas, and only these: BLOB -> BYTEA, INTEGER -> BIGINT, TEXT -> TEXT COLLATE "C"`

The header is accurate about the deltas and false about the generation. I verified both halves:

- Applying exactly those three substitutions to each PostgreSQL file and stripping comments and blank lines produces output **byte-identical to the SQLite file for all 28 pairs** (0 differing pairs).
- There is **no generator**: no `go:generate` anywhere under `internal/indexstore/`, and nothing in `scripts/` (which contains only `race-load-test.sh`, `run-bd-compat-live.sh`, `run-disposable-signet-acceptance.sh`, `run-team-acceptance-live.sh`, `validate-bd-name-release.sh`, `validate-deployment.sh`, `verify-nostr-fork.sh`).

All 28 headers carry the word "Generated."

**Correct shape:** a ~40-line `go:generate` program that reads `sqlite/migrations/*.sql`, applies the three documented substitutions, and writes `postgres/migrations/`, plus a CI check that regenerating produces no diff. The substitution table is already written down, in English, in every file header. The deletion is 2,938 lines of checked-in SQL replaced by a generator and a golden check. `sqlcore/migrate.go:48` already takes each dialect's embedded FS and directory as parameters, so the loading side needs no change at all.

**Cost of leaving it:** *drift, and the specific kind that is invisible.* `sqlcore/migrate.go` requires both backends to report the same schema version — which the header itself explains at `0001:3–6` — so a missing file fails loudly. A *diverged* file does not: an author adding a column, an index, or a `CHECK` constraint to `sqlite/migrations/0029_*.sql` and hand-porting it can silently omit the index, and the two backends will then have the same schema version and different physical schemas. Nothing tests for this: per the migration probe and confirmed against `storetest/conformance.go:22–38`, there is no DDL-equivalence assertion anywhere — the only cross-backend check is the behavioural conformance suite, which covers 14 of 38 families (finding 7). The two largest uncovered families, `hierarchy` and `intake`, are precisely the ones whose correctness depends most on indexes being present.

---

### 4 — The same 26-arm entity switch written twice in one function, the second copy discarding every error
**drift · S4 + S5 · `internal/indexer/verify.go:144–375` and `:416–502`**

`(*Indexer).ingest` decodes the event once (`verify.go:81`) and then switches on `body.Type` **twice**.

The first switch (`:146–374`) decodes each entity family to extract `repository`, `teamCoordinate`, `organizationCoordinate` and friends, and rejects properly on failure:

```go
case protocol.EntityTemplate:
    payload, decodeErr := protocol.DecodeTemplate(*body)
    if decodeErr != nil {
        return i.rejectRaw(ctx, source, raw, encoding, digest, indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)
    }
```

The second switch (`:418–501`) re-decodes the identical `*body` to get the payload it just threw away, and discards the error every time:

```go
case protocol.EntityTemplate:
    payload, _ := protocol.DecodeTemplate(*body)        // verify.go:443
    return i.processTemplate(ctx, source, record, *body, payload, attempt)
```

Twenty-six `, _ :=` decodes at `:425, 428, 431, 434, 437, 440, 443, 446, 449, 452, 455, 458, 461, 464, 467, 470, 473, 476, 479, 482, 485, 488, 491, 494, 497, 500`.

For 23 of them the discard is *defensible* — the first switch already proved the decode succeeds. For **three it is not**. `protocol.EntityPolicy` (`:463`), `protocol.EntityIdentityAuthority` (`:466`) and `protocol.EntityIdentityBinding` (`:469`) appear **only in the second switch**; the first switch handles them through its `default: repository = body.Scope` arm (`:372–373`) and never decodes them. So a malformed policy or identity-binding entity produces a **zero-value payload that is then processed as though it were valid** — `i.processPolicy(ctx, source, record, *body, protocol.RepositoryPolicy{}, attempt)`. The typed failure that should be named here is the one the sibling arms already use: `i.rejectRaw(..., indexstore.RejectStageProtocolStructure, indexstore.ReasonMalformedProtocol)`.

There is also a dead decode at `:161–167`: `formula, decodeErr := protocol.DecodeFormula(*body)` followed by `repository = body.Scope` and `_ = formula` — the decode result is explicitly discarded, so the call exists solely as a validity check written in the most confusing available form.

**Correct shape:** one switch. Have each arm produce both the coordinate fields and the typed payload in a single pass, and keep the existing `rejectRaw` error path for all 26 families including the three currently missing. This is a deletion of ~85 lines and it fixes the three unguarded decodes as a side effect. The classification-per-family shape already exists in this package and is done correctly — see `lineageEventStanding` (`owner_round.go:161–171`), whose doc comment states the principle: "It is one function so a new family cannot quietly disagree."

**Cost of leaving it:** *drift plus a live escape hatch.* Twenty-six families must be listed identically in two places 250 lines apart; the three that are already out of sync are proof the invariant does not hold. And because the second switch discards errors unconditionally, the failure mode for the next missed family is not a compile error or a rejection — it is a zero-value payload admitted into the fold.

---

### 5 — Thirty structurally identical mutex types, `sync.Map` fields, accessors and assertions
**drift · S4 · `internal/indexer/indexer.go:24–86` and `:142–290`, plus 17 other files**

There are **30** declarations of `type xOwner struct{ mu sync.Mutex }` across 18 files: `abuse_budget.go:13`, `app_registration.go:13`, `conversation.go:16,17`, `dashboard.go:16`, `identity.go:12,13`, `notification.go:18,24,29`, `project_health.go:14`, `repository_policy.go:12`, `project.go:15`, `workflow_configuration.go:16`, `customer.go:12`, `cycle.go:18`, `indexer.go:88–92,97`, `intake.go:18,21`, `retention_policy.go:13`, `routing_rules.go:13`, `saved_view.go:17,20`, `sla_policy.go:13`, `template.go:16`. Every one is byte-identical. None has a second field or a single method.

Each gets a `sync.Map` field on `Indexer` (`indexer.go:24–86`), each field carries a hand-written type comment the compiler does not check —

```go
tasks      sync.Map // map[indexstore.TaskKey]*taskOwner
templates  sync.Map // map[string]*templateOwner, keyed by repository+scope+template id
```

— and each gets a three-line accessor ending in an unchecked type assertion (`indexer.go:142–290`, 19 in this file alone):

```go
func (i *Indexer) templateOwner(key indexstore.TemplateKey) *templateOwner {
    value, _ := i.templates.LoadOrStore(key.Repository+"\x00"+key.Scope+"\x00"+key.TemplateID, &templateOwner{})
    return value.(*templateOwner)
}
```

(The `, _` here is `LoadOrStore`'s `loaded` bool, not an error — legitimate.)

**Correct shape:** one `type gate struct{ mu sync.Mutex }` plus a generic wrapper, which this module can express — `go.mod:3` declares `go 1.25.0`:

```go
type gateMap[K comparable] struct{ m sync.Map }
func (g *gateMap[K]) get(k K) *gate { v, _ := g.m.LoadOrStore(k, &gate{}); return v.(*gate) }
```

That deletes 30 type declarations, 30 comments, and 30 assertions, and turns the key type from a comment into a compile-checked parameter. The repo already uses exactly this idiom next door: `sortedSavedViewKeys[T any]` (`rebuild.go:998`), `sortedCycleKeys[T any]` (`cycle.go:608`), `sortedDashboardKeys[T any]` (`dashboard.go:338`).

**Cost of leaving it:** *cognitive load and comment drift.* The struct's 30 field comments are the only documentation of what each map is keyed by, and they are already inconsistent with the code they describe — `templates` is commented `map[string]*templateOwner, keyed by repository+scope+template id` and is indeed keyed by a `"\x00"`-joined string, while `savedViews` is commented `map[indexstore.SavedViewKey]*savedViewOwner` and keyed by the struct. Two different keying conventions, distinguishable only by reading each accessor. With a typed `gateMap[K]` the compiler states the key and the comments become unnecessary.

---

### 6 — Twelve copies of the same rebuild preamble across fifteen near-identical functions
**drift · S4 · `internal/indexer/rebuild.go`**

`rebuild.go` has 15 functions with the signature `(ctx, generation string, inputs []indexstore.ReplayInput) error`: `:586, 642, 708, 797, 847, 1020, 1095, 1148, 1198, 1257, 1389, 1456, 1548, 1722, 2046`. Twelve of them open with a literally identical 20-line block (12 occurrences of the string `decode replay event`, 9 of `decode replay protocol`):

```go
for _, input := range inputs {
    if !effectiveAllow(input.Authorization) { continue }
    var event gonostr.Event
    if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
        return fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
    }
    decoded, err := protocol.DecodeEvent(&event)
    if err != nil {
        return fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
    }
    entity, ok := decoded.(*protocol.CollaborationEntity)
    if !ok || entity.Type != protocol.EntityX { continue }
    ...
}
```

The strongest case: `rebuildWorkflowConfigurationProjections` (`:1389–1444`) and `rebuildTemplateProjections` (`:1456–1512`) are token-for-token identical across 56 lines apart from the substitutions `WorkflowConfiguration↔Template` and `EntityWorkflowConfiguration↔EntityTemplate`. Both end with the same `for key := range sorted…Keys { fold; store.Write{ Put…Revision; Replace…Projection } }` tail.

**Correct shape:** one generic driver, expressible under `go 1.25.0`:

```go
func replayEntityFamily[K comparable, R any](
    inputs []indexstore.ReplayInput, kind protocol.EntityType,
    decode func(protocol.CollaborationEntity) (R, error),
    key func(R) (K, error),
) (map[K][]R, error)
```

The twelve bodies then shrink to a decode function, a key function, and a fold+write tail. Note the preamble is itself already a *half*-extracted abstraction — `effectiveAllow` (`team_policy_owner.go:561`) and `replaceableEntityWins` (`team_policy_owner.go:566`) were factored out; the decode was not.

**Cost of leaving it:** *drift and churn.* Twelve copies of an error-classification decision (`ErrCorruptCanonicalJSON` for the JSON layer, `ErrIntegrityViolation` for the protocol layer) that must stay in agreement, in a function whose entire purpose is determinism. Adding an entity family means adding a sixteenth 55-line near-clone, which is why the file is 2,281 lines.

---

### 7 — The shared conformance suite covers 14 of 38 `sqlcore` families
**confidence · S2 · `internal/indexstore/storetest/conformance.go:22–38`**

`storetest.Run` is the cross-backend contract, invoked by both dialects (`sqlite/store_test.go:18`, `postgres/postgres_test.go:83`). It composes 14 family contracts plus a handful of inline subtests:

```
runMemoryContract, runFormulaMoleculeGateContract, runTeamPolicyContract,
runWorkflowConfigurationContract, runTemplateContract, runProjectContract,
runCycleContract, runSavedViewContract, runNotificationContract, runQueryContract,
runSearchContract, runHygieneContract, runImportContributionContract,
runReplayOrderingContract, runCompactionDeletionContract
```

`sqlcore/` has **38** non-test files. The families with no shared contract include: `hierarchy.go` (**632 lines — the largest file in the package**), `intake.go` (**595**), `notification_worker.go`, `query_projection.go`, `identity.go`, `integrity.go`, `conversation.go`, `dashboard.go`, `customer.go`, `app_registration.go`, `duplicates.go`, `abuse_budget.go`, `repository_policy.go`, `retention_policy.go`, `routing_rules.go`, `sla_policy.go`, `imports.go`, `history.go`.

Worse, I searched the whole `internal/indexstore` tree: **the string `Intake` appears in zero `_test.go` files under `internal/indexstore/`.** `sqlcore/intake.go`'s 595 lines have no store-level test in their own package at all — they are only exercised transitively through `internal/indexer` tests, every one of which opens a **SQLite** store (`indexer/admission_instant_test.go:24`, `ceilings_test.go:22`, `app_registration_test.go:137`). Hierarchy fares only slightly better: its sole coverage is `sqlite/hierarchy_test.go`.

`make check` does run the PostgreSQL tier (`Makefile:506–525`, Docker `postgres:16-alpine` with `--lc-collate=C`), and CI runs `make check` (`.github/workflows/ci.yml:29`). So this is not "Postgres is untested" — it is "Postgres is tested for 14 families and structurally untestable for 24."

**Correct shape:** move the dialect-neutral assertions into new `storetest/` contracts and register them in `Run` — the pattern is already established 15 times over in the same function, and `storetest/hierarchy` has a ready-made source in `sqlite/hierarchy_test.go:TestHierarchyAliasResolutionTraversalAndReservations`, which the probe classified as fully dialect-neutral. Start with `hierarchy` and `intake` (1,227 of the uncovered lines).

**Cost of leaving it:** *false confidence, compounding finding 3.* The conformance suite is the only thing standing between the hand-maintained PostgreSQL DDL and a silent schema divergence. Because it covers 14 of 38 families, a missing index or a dropped `CHECK` in the PostgreSQL copy of the intake or hierarchy tables would pass `make check` green. `sqlcore/hierarchy.go:417` uses `instr(tree.path,?||c.task_id||?)>0`, which is *rewritten* for PostgreSQL by the regex in finding 19 — and there is no cross-backend test that would notice if that rewrite were wrong.

---

### 8 — Thirty-three discarded `closeGap` errors, justified by a case `closeGap` already handles
**confidence · S5 + S3 · 33 sites**

`closeGap` is defined at `task_owner.go:303–310` and **already normalizes the benign case**:

```go
func (i *Indexer) closeGap(ctx context.Context, gapID string) error {
    err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
        return tx.CloseGap(ctx, gapID, receivedAt(SourceEnvelope{}))
    })
    if errors.Is(err, sql.ErrNoRows) { return nil }
    return err
}
```

Every one of its 33 callers discards the result: `authorization.go:427`, `checkpoint.go:193,201`, `formula_owner.go:74`, `gate_owner.go:120,129`, `intake.go:115,116,257,258,327,329,740,771,777`, `molecule_owner.go:99`, `memory_owner.go:86,89,229`, `notification.go:706`, `owner_round.go:344,345,367,373,374`, `rebuild.go:2028`, `task_owner.go:181,183,186,189`, `team_policy_owner.go:72,137`.

The justification is written out at `owner_round.go:359–361`:

> "Gaps are closed after the projection transaction commits, not inside it, because **closing a gap that was never opened is not an error here** and must not roll back the projection."

That is precisely the `sql.ErrNoRows` case `closeGap` already converts to `nil`. So after the stated reason is subtracted, every `_ =` is discarding what remains: a real write failure, a closed connection, a serialization conflict, a cancelled context. The typed failure that should be surfaced is whatever `store.Write` returns after the `ErrNoRows` filter — at minimum it should be logged through `i.options.Logger` (already threaded and used at `rebuild.go:96`).

The consequence is not cosmetic. Coverage gaps feed the repository's completeness verdict: `coverage.go:31` reads `tx.OpenGaps(ctx, repository)` into `result.OpenGaps`, and `coverage.go:37` passes them to `indexstore.AggregateCoverage` to produce `result.State, result.Reason`; `hierarchy.go:243` iterates `result.Evidence.OpenGaps`.

**Correct shape:** `closeGap` already owns the "not an error" policy. Make the callers propagate — or, where the call is genuinely post-commit best-effort, log at warn via `i.options.Logger` rather than assigning to `_`. The hierarchical-error idiom is already present in this file family (`errors.Join` at `rebuild.go:93,102,110`).

**Cost of leaving it:** *silent, permanent false negatives in the health surface.* A transient write failure during gap closure leaves a repository reporting incomplete coverage forever, with no log line, no error return, and no way for an operator to distinguish it from a genuinely incomplete index. The comment that makes this look considered is the reason nobody will re-examine it.

---

### 9 — Discarded store writes and reads
**confidence · S5 · four sites**

Distinct from finding 8 because these discard `store.Write`/`store.View` directly:

- `rebuild.go:2005–2009` — `failGeneration` discards `MarkGenerationFailed`. A rebuild that fails *and* fails to record the failure leaves a staging generation stuck in `GenerationStaging` indefinitely. This is called on ten separate failure paths (`rebuild.go:123, 152, 157, 164, 171, 178, 190, 205, 229`).
- `rebuild.go:2011–2024` — `syncSeedGaps` discards the `View` error and then branches on `if !found { continue }`, making a database read failure indistinguishable from "task absent," silently skipping seed-gap synchronization for the remaining keys.
- `checkpoint.go:197` and `gate_owner.go:125` — discarded `OpenGap` writes. A failed *open* is worse than a failed close: the index never records that it has an unanswered question.
- `verify_deep.go:150` — `discardShadowGeneration`. This one is **legitimate and documented** (`verify_deep.go:146–148`): the verification answer is already computed and a cleanup error must not be reported as drift. Listed for completeness, not as a finding.

**Correct shape:** `failGeneration` and `syncSeedGaps` should return errors and be joined into the caller's `errors.Join(scanErr, err)` chain, which `rebuildRepository` already threads through every other path (`rebuild.go:93–232`). For `syncSeedGaps`, separating the read error from `!found` is a two-line change.

**Cost:** *fragility and unrepairable state.* A generation stuck in `staging` is invisible to the activation logic and accumulates; the operation designed to repair a corrupt index is the one that cannot report that it failed to repair it.

---

### 10 — A fail-open `return nil` inside the fail-closed doctrine
**confidence · S5/S7 · `internal/indexer/intake.go:810–813`**

```go
func (i *Indexer) putIntakePolicySnapshot(ctx context.Context, generation, repository string, replace bool) error {
    resolver, ok := i.authorizer.(IntakePolicyResolver)
    if !ok {
        return nil                                    // intake.go:813
    }
```

`interfaces.go:126–127` states the contract for this exact interface:

> "A nil resolver, or one that cannot resolve, **leaves admission unresolved. It never falls back to a permissive default.**"

Every one of the 32 sibling assertions in `authorization.go` honours that by returning `FailClosedAuthorization(AuthorizationResult{}, fmt.Errorf("… resolver is unavailable"))` (e.g. `authorization.go:317–320` for the adjacent `IntakeAuthorizer`). This one returns `nil` — success — and no policy snapshot is written. The caller at `intake.go:768` treats that as success and proceeds to `refreshRepositoryIntakes`.

I am reporting this as *the cost of the shape in finding 1*, not as an independent bug claim: with 33 hand-written type assertions each individually responsible for reproducing the fail-closed convention, one diverging is a statistical certainty, and the compiler has no opinion. It is the single best piece of evidence that the 30-interface lattice buys nothing and costs correctness.

**Correct shape:** finding 1. Fold `IntakePolicyResolver` into `Authorizer`; the assertion and its divergent branch both disappear. As an interim, the branch should mirror `authorization.go:317`.

---

### 11 — Dialect-neutral store assertions living in SQLite-only test files
**confidence · S2 · `internal/indexstore/sqlite/saved_view_test.go`, `cycle_test.go`, `hierarchy_test.go`**

`sqlite/` holds 15 test files, several large: `saved_view_test.go` (438), `query_search_test.go` (392), `cycle_test.go` (347), `migrate_test.go` (541). Some of their contents are legitimately dialect-specific — the migration tests read `sqlite_master` and `pragma_table_info`, and several corruption tests reach in with raw SQL `UPDATE`s to poison a row, which has no portable spelling.

But others assert plain store-contract behaviour that `storetest/` already owns for both backends: `TestSavedViewRowsAreGenerationScopedAndDisposable`, `TestSavedViewProjectionIsCompareAndSet`, `TestViewIntentsAreKeyedByOwner`, `TestCycleRowsAreGenerationScopedAndDisposable` — all duplicating `storetest/saved_view.go` and `storetest/cycle.go`. And `TestHierarchyAliasResolutionTraversalAndReservations` is dialect-neutral with **no** `storetest/` counterpart at all.

**Correct shape:** move the dialect-neutral cases into the existing `storetest/saved_view.go` and `storetest/cycle.go` (deleting the SQLite duplicates), and promote the hierarchy test into a new `storetest/hierarchy.go` registered in `Run` alongside the other 14 (`conformance.go:24–38`). Keep the `sqlite_master` / `pragma_*` / raw-SQL-corruption tests where they are; they belong to the dialect.

**Cost of leaving it:** *false confidence plus maintenance tax.* Two copies of the same assertion must be kept in step, and the copy that runs against both backends is the one you would drop if you only noticed one. Meanwhile the hierarchy contract — 632 lines of `sqlcore` — is asserted only against SQLite, so the PostgreSQL `instr → strpos` rewrite at `postgres/postgres.go:100` protecting `sqlcore/hierarchy.go:417` has no test that would catch it breaking.

---

### 12 — Eight hand-rolled key sorters beside three generic ones in the same files
**load · S4 · `rebuild.go:998, 1363, 1377, 1514, 1531, 1695, 1704, 1713`**

`sortedProjectKeys`, `sortedProjectCoordinates`, `sortedTemplateKeys`, `sortedWorkflowConfigurationKeys`, `sortedOrganizationKeys`, `sortedTeamKeys`, `sortedTeamCoordinates` are all monomorphic — each pinned to one concrete map value type — while `sortedSavedViewKeys[T any]` (`rebuild.go:998`), `sortedCycleKeys[T any]` (`cycle.go:608`) and `sortedDashboardKeys[T any]` (`dashboard.go:338`) in the same package are already generic over the value. Three of the eight (`sortedOrganizationKeys:1695`, `sortedTeamKeys:1704`, `sortedTeamCoordinates:1713`) are 8-line functions that do nothing but sort map keys by a single string field.

**Correct shape:** under `go 1.25.0`, `sortedTeamCoordinates` and `sortedProjectCoordinates` are `slices.Sorted(maps.Keys(m))` — one line each, stdlib. `sortedOrganizationKeys`/`sortedTeamKeys` are `slices.SortedFunc(maps.Keys(m), func(a, b K) int { return cmp.Compare(a.Coordinate, b.Coordinate) })`. The remaining four become `[T any]` following the `sortedSavedViewKeys` pattern eleven lines above them. Net deletion ~60 lines and the `sort` import in several files.

**Cost:** cognitive load and the invitation to write a ninth. The multi-field comparators (`sortedTemplateKeys:1519–1528`) are hand-written if-ladders where `cmp.Or(cmp.Compare(...), cmp.Compare(...))` says the same thing in one expression.

---

### 13 — Two round-opening functions identical except the lock mode
**load · S4 · `internal/indexer/owner_round.go:28–54` and `:66–87`**

`beginRepositoryRound` and `beginExclusiveRepositoryRound` are the same 26-line body — same two-pass loop, same `ensureActiveGeneration`, same `store.View`/`ActiveGeneration` read, same `errIntegrity("active generation disappeared for " + repository)` tail — differing only in `gate.RLock()/gate.RUnlock` versus `gate.Lock()/gate.Unlock`.

Both are carrying substantial explanatory comments (`:11–26` and `:56–64`) that say the same thing twice, the second explicitly: *"The generation is resolved inside the exclusive hold for the same reason the shared round resolves it inside the read hold."*

**Correct shape:** one function taking a `sync.Locker`. `i.repositoryGate(repository)` returns `*sync.RWMutex` (`indexer.go:648`), whose `RLocker()` method yields a `sync.Locker` for the shared case — stdlib, no new abstraction:

```go
func (i *Indexer) beginRound(ctx context.Context, repository string, lock sync.Locker) (string, func(), error)
```

with two three-line call-site wrappers. Deletes ~26 lines and one of the two comment blocks.

**Cost:** low but real. This is the locking protocol for the entire package; two copies is two places for the two-pass retry reasoning to diverge.

---

### 14 — Forty-three copies of the same read wrapper
**load · S4 · `internal/indexer/*.go`, 43 sites**

Forty-three functions in the package are this exact nine-line shape (e.g. `indexer.go:200–211` `Cycle`, `:213–224` `ListCycles`, `:242–254` `AppRegistration`, `:256–268` `ListAppRegistrations`, `:291–302` `SavedView`):

```go
func (i *Indexer) X(ctx context.Context, key K) (R, bool, error) {
    var record R; var found bool
    err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
        generation, ok, e := tx.ActiveGeneration(ctx, key.Repository)
        if e != nil || !ok { return e }
        record, found, e = tx.X(ctx, key, generation)
        return e
    })
    return record, found, err
}
```

**Correct shape:** two generic helpers under `go 1.25.0`:

```go
func readOne[K, R any](ctx context.Context, i *Indexer, repo string, f func(indexstore.ReadTx, string) (R, bool, error)) (R, bool, error)
func readMany[R any](ctx context.Context, i *Indexer, repo string, f func(indexstore.ReadTx, string) ([]R, error)) ([]R, error)
```

Each of the 43 collapses to one line. ~300 lines deleted.

**Cost:** cognitive load and one specific hazard. The `if e != nil || !ok { return e }` line conflates "read failed" with "no active generation" and returns `nil` for the latter — a decision made 43 times independently. If that policy ever needs to change (e.g. to return a typed `ErrNoActiveGeneration`), it is a 43-site edit with no compiler assistance.

---

### 15 — `%w` for the sentinel, `%v` for the actual error, 141 times
**load · C2 · 72 sites in `indexer`, 69 in `indexstore`**

The package-wide idiom is:

```go
return fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
```

The sentinel is wrapped so `errors.Is(err, ErrCorruptCanonicalJSON)` works; the *underlying* error is flattened to text, so the `*json.SyntaxError` (with its `Offset`), the `*json.UnmarshalTypeError` (with its `Field`), the `sql.ErrNoRows`, and any `context.Canceled` underneath are all unreachable by `errors.Is`/`errors.As`.

**Correct shape:** `fmt.Errorf` has supported multiple `%w` verbs since Go 1.20; this module is on `go 1.25.0` (`go.mod:3`). `"%w: decode replay event %s: %w"` preserves both chains with a one-character edit per site. The repo already knows multi-error joining — `errors.Join` is used throughout `rebuild.go:93,102,110,123`.

**Cost:** low individually, systemic in aggregate. A caller cannot distinguish "the stored JSON is truncated" from "the context was cancelled mid-read" without string matching, in a package whose error vocabulary (`ErrCorruptCanonicalJSON`, `ErrCorruptReplayBasis`, `ErrIntegrityViolation`) is otherwise carefully typed. Note `errIntegrity` (`project_health.go:308`) is the correct shape for the sentinel-only case and is used in only two places.

---

### 16 — Unreachable guard, drifted comment, and a hand-maintained coverage literal
**load · S1 + S3 · `internal/indexer/verify_deep.go:404–440`**

Three problems in one 36-line span:

```go
for _, name := range names {
    // Tasks, memories and intakes already have per-record comparisons above;
    // re-reporting them here would double-count one disagreement.
    if name == "task" || name == "memory" { continue }      // :407–409
```

1. The guard is **unreachable**. `names` is built from the keys of `snapshotFamilies` (`:429–440`), whose literal contains exactly 15 keys — `formula, molecule-run, gate, dependency, organization, team, role-grant, team-security, project, project-health, cycle, saved-view, view-user-intent, dashboard, app-registration`. Neither `"task"` nor `"memory"` is among them, and `RepositoryProjectionSnapshot.Tasks`/`.Memories` (`indexstore/types.go:553–554`) are deliberately excluded from the map. The guard can never fire.
2. The comment names **three** families ("Tasks, memories and intakes") and the code checks **two**. Classic S3 drift.
3. `families := map[string]any{...}` (`:431`) is hand-coupled to `RepositoryProjectionSnapshot` (`types.go:550–588`). Today it is complete — 15 of the 17 record slices, correctly excluding the two compared per-record. Nothing enforces that. The struct's own field comments (`types.go:563–587`) narrate each family's addition ("Cycles joins for the same reason", "Dashboards joins for the same reason saved views did"), which is exactly the sequence of edits that will eventually miss this map.

**Correct shape:** delete the guard (2). For (3), the `map[string]any` is a *legitimate* use of `any` — heterogeneous slices being individually `json.Marshal`ed, which no generic signature improves. The correct shape is not to change the type but to make the coverage checkable: a small test that reflects over `RepositoryProjectionSnapshot`'s slice fields and asserts each is either in `snapshotFamilies` or in an explicit `deepVerifyExcluded` set. `deepVerifyFamilies` (`verify_deep.go:158`) already documents the exclusion rationale in prose; this turns that prose into an assertion.

**Cost:** *false confidence.* `DeepVerify` reports "recomputed X projections differ from the served ones" and a clean report reads as "this generation is verified." When family #18 lands and the literal is not updated, the report stays clean and stops meaning anything, silently.

---

### 17 — A fake that returns its own constructor arguments
**load · S2/S7 · `internal/indexer/interfaces_test.go:13–72`**

`fakeAuthorizer` holds `result AuthorizationResult` and `err error`, and both methods `return f.result, f.err`. `TestFailClosedAuthorization` then does:

```go
result, err := test.authorizer.DecideOperation(context.Background(), AuthorizedEvent{}, protocol.Operation{})
got := FailClosedAuthorization(result, err)                     // :64–65
```

The fake is a pass-through: the test constructs `(result, err)`, hands them to an object that hands them straight back, and passes them to the function under test. The interface plays no part.

**Correct shape:** delete `fakeAuthorizer` and the `var _ Authorizer = fakeAuthorizer{}` assertion; the table becomes `{result AuthorizationResult; err error; want …}` and the body becomes `got := FailClosedAuthorization(test.result, test.err)`. The test's coverage is unchanged — it was never testing the interface. (The `zero-value` and `mismatch` cases at `:53–59` are the valuable ones and survive verbatim.)

**Cost:** low, but it is the template. This is the S7 pattern from finding 1 reproduced in miniature: an interface introduced so a fake can be written, and a fake that exists so the interface has a second implementor. The `_ = Authorizer(fakeAuthorizer{})` line makes the count of implementations look like two.

---

### 18 — `context.Background()` in a package that holds `*testing.T`
**cosmetic · C2 · `internal/indexstore/storetest/*.go`, 44 sites**

`storetest.Run(t *testing.T, factory Factory)` (`conformance.go:22`) and `Factory func(testing.TB) indexstore.Store` (`:19`) mean every contract function already has a `testing.TB`. Yet 44 sites call `context.Background()`: `conformance.go` ×17, `search.go` ×6, `compaction.go`/`notification.go`/`replay_order.go` ×3 each, `project.go`/`query.go` ×2, and one each in `cycle.go`, `hygiene.go`, `memory.go`, `saved_view.go`, `team_policy.go`, `template.go`, `workflow.go`, `formula_molecule_gate.go`.

**Correct shape:** `t.Context()` — stdlib since Go 1.24, and this module is on `go 1.25.0` (`go.mod:3`). It is cancelled when the subtest finishes.

**Cost:** low but it hits exactly where it hurts most. This is the suite gating a two-backend store. A store call that blocks (a PostgreSQL serialization wait, a SQLite lock) under `context.Background()` never cancels, so the failure surfaces as a whole-package 10-minute timeout panic with a goroutine dump instead of a named failing subtest. Against the containerized PostgreSQL tier in `make check` (`Makefile:506–525`) that is the difference between a five-second diagnosis and an afternoon.

---

## Needs review — correct shape may be larger than what exists

### 19 — Regex rewriting of SQL text between dialects
**`internal/indexstore/postgres/postgres.go:82–112`**

`sqlcore` holds one SQL corpus written in SQLite idiom, and the PostgreSQL dialect adapts it at execution time with three regexes:

```go
scalarMinPattern = regexp.MustCompile(`(?i)\bMIN\(([^(),]+),([^(),]+)\)`)
scalarMaxPattern = regexp.MustCompile(`(?i)\bMAX\(([^(),]+),([^(),]+)\)`)
instrPattern     = regexp.MustCompile(`(?i)\binstr\(`)
insertIgnorePattern = regexp.MustCompile(`(?i)\bINSERT\s+OR\s+IGNORE\s+INTO\b`)
```

I checked these against the current corpus and they are correct. The `[^(),]` character classes deliberately require exactly one depth-zero comma so that *aggregate* `MIN`/`MAX` do not match — verified against the single-argument aggregates at `sqlcore/hygiene.go:44` (`MAX(v.created_at)`) and `sqlcore/migrate.go:508` (`MAX(version)`), and the two-argument scalars at `sqlcore/write.go:54–55,138–139`. The reasoning is documented at `postgres.go:82–85`.

The fragility is future-tense and silent: a scalar `MIN(COALESCE(a,0), b)` would not match (nested parens), would pass through unrewritten, and PostgreSQL would then interpret it as an **aggregate** `MIN` — a different result with no error. Given finding 7, no test would catch it.

The *nominally* correct shape is dialect-emitting methods on `sqlcore.Dialect` — `d.Least(a, b)`, `d.Greatest(a, b)`, `d.Contains(haystack, needle)`, `d.InsertIgnore(table)` — following the interface's established pattern (`BindMarker`, `BeginWriteStatement`, `SchemaMigrationsDDL`, `CoerceArg` are all already text- or value-emitting dialect methods on the same type, `postgres.go:68–151`). But that means rewriting every affected statement in `sqlcore` from literal SQL strings into string-building calls, which is a larger and less readable change than the four regexes it removes. **Marking needs review** rather than asserting the shape. A cheaper partial: a `go vet`-style test that greps the `sqlcore` corpus for two-argument `MIN`/`MAX` containing `(` and fails.

---

## Explicit non-findings

Worth recording, because they are where I expected slop and did not find it:

- **`rebuild.go` is not a kludge standing in for an incremental index.** `RebuildRepository` (`rebuild.go:52`) builds into a *staging generation*, re-reads the corpus under the write gate, verifies that an identical input-set digest produced an identical projection (`:181–203`), and only then activates atomically (`:229–232`). That is the correct architecture for a deterministic replay index, and the determinism check is the thing that makes rebuild trustworthy. `RebuildMode` (`:246–261`) selects the *replay basis*, not incrementality. The corpus is streamed, not materialized (`rebuildCorpus` doc at `:19–25`, and the "Local ceilings are advisory… it streams now" note at `:84–89`), with a design doc at `docs/designs/streaming-rebuild.md`. The 2,281 lines are a duplication problem (findings 6, 12), not an architecture problem.
- **`isolation.go:39–80` is not a blanket recover.** `containFold`/`containFoldAttributed` recover exactly one fold, retain `debug.Stack()`, never convert a panic into a success, wrap a sentinel via `Unwrap()`, and the doc comment explicitly disclaims the unrecoverable cases (`:50–53`). The lazy attribution callback (`:59–65`) exists to avoid decoding every event twice on the hot path. This is the correct shape.
- **`indexstore` root vs `sqlcore` is cleanly split.** Types, `Canonical*` functions and `Query.Validate()` live in the root; SQL lives in `sqlcore`, which *calls* the root canonicalizers on both read and write. No validation rule, ordering rule or predicate is implemented twice. This was the largest S4 hypothesis going in and it does not hold.
- **The `postgres`/`sqlite` Go packages are thin and correct.** 352 and 667 non-test lines respectively, consisting of driver setup, `Dialect` implementations, and genuinely dialect-specific search (`tsvector` at `postgres.go:222–265` vs FTS5 at `sqlite.go:107–162`) and integrity checks. No duplicated business logic.
- **Migration file sets are in 1:1 correspondence.** 28 files each, matching versions and names, no ordering drift. The problem is that they are hand-maintained copies (finding 3), not that they have diverged *yet*.
- **`indexer.go`'s 19 `value, _ := …LoadOrStore(…)` are legitimate.** The discarded value is `loaded bool`, not an error.
- **`verify_deep.go:431`'s `map[string]any` is a legitimate use of `any`** (heterogeneous slices for individual marshalling). The problem there is coverage-by-literal, not the type.
- **`sqlcore/core.go:248` and `sqlcore/migrate.go:172` `context.Background()` are correct** — a `ROLLBACK` must execute even when the caller's context is already cancelled.
- **No C5, no S6, no S8.** Zero `fmt.Print`/`log.Print`/`println` in non-test code across both packages; zero `//nolint`; zero `time.Sleep` in any test in scope; zero regex literals over 80 characters; `go build ./internal/indexer/... ./internal/indexstore/...` is clean.

---

## Top 5

1. **`interfaces.go` — 30 optional authorizer interfaces, 27 of which have exactly one production implementation (`*coordination.IndexerAuthorizer`), consumed through 35 hand-written type assertions in `authorization.go`.** The lattice buys compile-time tolerance for a version skew that cannot occur within one Go module, and pays for it by making "fail closed" a runtime convention the compiler cannot check. Finding 10 is that convention already broken once, silently, in production intake code. *Correct shape: widen the existing `Authorizer` interface — the one seam with genuine multiple implementations — and delete 27 declarations plus ~half of `authorization.go`'s 645 lines.*

2. **`postgres/migrations/` — 2,938 lines of hand-maintained DDL whose own headers say "Generated from the SQLite migration," by a generator that does not exist.** All 28 pairs are byte-identical after the three substitutions the headers themselves document; no `go:generate`, nothing in `scripts/`. Nothing tests for schema equivalence. *Correct shape: a ~40-line generator plus a no-diff CI check.*

3. **`verify.go` — the same 26-arm entity switch written twice inside one function, the second copy discarding every decode error, with three entity types the first copy never covers.** `EntityPolicy` (`:463`), `EntityIdentityAuthority` (`:466`) and `EntityIdentityBinding` (`:469`) fall through the first switch's `default` and are decoded only at `:463–471` with `, _`, so a malformed one is processed as a zero-value payload. *Correct shape: one switch, keeping the `rejectRaw`/`ReasonMalformedProtocol` path all 23 sibling arms already use.*

4. **`storetest/` — 14 shared contracts for 38 `sqlcore` families.** `sqlcore/hierarchy.go` (632 lines) is exercised only via `sqlite/hierarchy_test.go`; `sqlcore/intake.go` (595 lines) has **zero** tests anywhere in `internal/indexstore`. Combined with finding 2, the conformance suite is the only guard against PostgreSQL schema drift and it does not cover the two largest families. *Correct shape: promote the dialect-neutral cases from `sqlite/*_test.go` into new `storetest/hierarchy.go` and `storetest/intake.go` and register them in `Run` — the pattern is already there 15 times.*

5. **33 `_ = i.closeGap(…)` sites discarding real write failures, defended by a comment describing a case `closeGap` already handles.** `closeGap` (`task_owner.go:303`) converts `sql.ErrNoRows` to `nil`; what the callers discard is everything else. Open gaps feed the repository completeness verdict (`coverage.go:31–37`), so a transient failure leaves a repository permanently reporting incomplete coverage with no log line and no error return. *Correct shape: propagate, or log through the `i.options.Logger` already threaded into this struct.*
