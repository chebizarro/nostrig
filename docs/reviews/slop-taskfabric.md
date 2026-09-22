# Slop Audit — `internal/taskfabric`

**Date:** 2026-09-21
**Scope:** `internal/taskfabric` (~36k LOC non-test, ~65k with tests). Largest files:
`dualwrite.go` (2388), `relay.go` (2117), `methods.go` (1958), `serve.go` (1771),
`authz.go` (1640), `journal.go` (1394).
**Mode:** read-only. No code was modified.
**Question asked:** not "is it broken" — it isn't, tests are green and it runs — but "is it the
*wrong shape*": kludges standing in for the correct implementation, and quality patterns that
impose avoidable maintenance cost.

Every finding states (1) **the correct shape**, cited to a primitive that already exists in this
repo, and (2) **the cost** of leaving it. Where the correct shape would be *larger* than what
exists, the item is marked **needs review** rather than prescribed.

**Explicitly out of scope** (not reported): Nostr protocol semantics, stubs/unwired features,
missing functionality, style preferences.

---

## What came back clean

Stated up front because it narrows the result to real signal. Across all non-test files in
`internal/taskfabric` there are **zero** occurrences of:

- `//nolint` directives (0 in the whole package)
- `recover()`
- `interface{}` — the package uses `any` throughout
- `fmt.Print*` as logging; the package uses `slog` (`observability.go:482`)
- emoji status logs
- `regexp.MustCompile` — no regexes at all, so **S8: none**
- `errors.New(fmt.Sprintf(...))`
- `context.Background()` buried in a call chain — the single use is a correct shutdown context
  (`observability.go:681`)
- `time.Sleep` in non-test code

The three `time.Sleep` calls in tests (`materializer_state_process_test.go:265`,
`triage_accept_test.go:390`, `:476`) are **not** sleep-as-synchronization: each is a
deadline-bounded `os.Stat` barrier poll for a genuinely cross-process test. Correctly shaped;
see finding 19 for the duplication around them only.

The slop here is **structural**: an unterminated migration, and a registry that was replaced by
two hand-maintained switch statements instead of being extended.

---

## Findings

| # | Sev | Code | Location | Observed |
|---|-----|------|----------|----------|
| 1 | **Structural** | S5/S9 | `dualwrite.go` (whole file), `cmd/manifest/main.go:911` | Dual-write is a migration scaffold with no terminal state in code and no tracked completion |
| 2 | **Structural** | S4 | `serve.go:346-434` + `dualwrite.go:345-1330` | Two parallel hand-maintained dispatch tables over one registry; 51 copy-pasted refusal strings |
| 3 | **Structural** | S5 | `dualwrite.go:365,414,437,…,1403` (25 sites) | `preparer, _ = h.Ledger.(XPreparingLedger)` — provably unreachable in production, `ok` discarded |
| 4 | **Structural** | S5 | `rich_handlers.go:39-41` | Duplicate-link/purge-marker check silently skipped when a capability assertion fails |
| 5 | **Structural** | S5 | `dualwrite.go:1906` | Journal write of the reconciliation reason swallowed on the durable state path |
| 6 | **Structural** | S4 | `authz.go:80` vs `authz.go:1444` | Two hand-maintained copies of the closed role vocabulary, already drifted in order |
| 7 | **Drift** | S4 | `atomic.go:362` | Third `statusString` mapper, drifted: `STATUS_DEFERRED` reported as `"open"` |
| 8 | **Drift** | S4 | `serve.go:317-322` vs `authz.go:1610` | Two param accessors with different coercion, both on the authorization path |
| 9 | **Drift** | S7/S1 | 26 `*PreparingLedger` interfaces across 26 files | One production impl, zero test fakes, re-widened by runtime assertion |
| 10 | **Drift** | S4 | `cycle_membership.go` / `project_membership.go` | Whole-module twins: same request shape, same method set, same result builder |
| 11 | **Drift** | S4 | `serve.go:1396` vs `serve.go:1414` | `annotateQuality` / `annotateQueueQuality` identical but for one branch |
| 12 | **Drift** | S4/C5 | `observability.go:556-590` vs `internal/metrics` | Two Prometheus exposition writers in one response body; half the series untyped |
| 13 | **Drift** | S4 | `sync.go:440` (+3 copies) | `cleanStrings` duplicated byte-for-byte 4× across the repo, one already exported |
| 14 | **Confidence** | S2 | `rich_mutation_test.go:88,89,210-212`, `operation_compiler_test.go:107` | Wire-visible element IDs asserted by recomputing them with the production hash |
| 15 | **Confidence** | S5/S7 | `relay.go:57,58,66` | Three test-only nil-checked function seams on the production ledger struct |
| 16 | **Confidence** | S7 | `relay.go:2039` | `validateIntent` forwarder whose only callers are three test assertions |
| 17 | **Load** | S6 | `relay.go:1990-2037` | `serveRelayEvent`: 48-line, 12-param function with zero callers, duplicating the live path |
| 18 | **Load** | S1/S9 | `dualwrite.go:37,78`, `relay.go:47,1519`, `cmd/manifest/main.go:921` | Boolean flag with exactly one legal value, plumbed 4 layers, dead on arrival |
| 19 | **Load** | S9/S1 | `authz.go:693-1316` | 624-line function; `"repo_addr is required"` hand-written 28× against a registry that declares it |
| 20 | **Load** | S1 | `dualwrite.go:57-76` | Ceremony validating that the caller sorted and de-duplicated its own input slice |
| 21 | **Load** | S3 | `claim_coordinator.go:386` | 11 parameters, 3 of them booleans, one string whose meaning depends on a boolean |
| 22 | **Load** | S3 | `dualwrite.go:194-196` | Doc comment describes a design ~20 of the function's paths abandoned |
| 23 | **Load** | S4 | `triage_accept_test.go:381-390,468-477` | Barrier-wait loop inlined twice next to an existing same-package helper |
| 24 | **Cosmetic** | S5 | `atomic.go:212` | `data, _ := json.Marshal(e)` on the conflict-response path |
| 25 | **Cosmetic** | S3 | `observability.go:598-607` | `Metrics`'s doc comment is attached to `metricsRepository` |
| 26 | **Cosmetic** | C2 | `hierarchy_mutation.go:431` | `%v` for an error in a string that already uses `%w` for a sentinel |

---

### 1. Dual-write is a migration scaffold with no terminal state and no tracked completion
**Structural · S5/S9 · `dualwrite.go` (2388 lines), `cmd/manifest/main.go:911`**

`docs/deployment.md:173-182` names the design: "Dual-write migration and cutover … Promote
through **shadow mode → dual-write → V3-authoritative**." The code implements exactly one of
those three stages. `grep -rn "V3Authoritative|v3-authoritative|AuthoritativeV3|ShadowMode|
shadow-mode" --include="*.go" .` over the entire repository returns **nothing**: neither the
stage before dual-write nor the stage after it exists. `DualWriteConfig.Enabled`
(`dualwrite.go:33`) is therefore not a migration-phase selector; it is a binary between
"dual-write" and "51 methods refuse to execute" (finding 2). And `bd list --status=open` (23
issues), `bd search dual-write`, `bd search cutover` and `bd search migration` return **no issue
tracking the cutover**. The largest file in the package is a temporary bridge that nothing is
scheduled to remove.

**The correct shape:** a tracked beads issue that names the completion criteria, which
`docs/designs/dual-write-runtime-contract.md` already specifies (the deployment doc cites it for
"the complete gate, rollback matrix, canary list, and evidence checklist"). The criteria are
written down; only the tracking and the terminal code path are missing. Until the target state
exists in code, every finding below that is caused by dual-write (2, 3, 18, 22) is permanent
rather than transitional.

**The cost:** false confidence and compounding churn. Every new mutation family must be written
twice (finding 2) because the scaffold is load-bearing. Readers cannot tell whether
`LegacyResult`, `CompatibilityEvent` and `StrictShadowEquivalence` are architecture or debris,
so nobody deletes them — and the doc's promise of a V3-authoritative end state makes the
scaffold look transitional to reviewers indefinitely.

---

### 2. Two parallel hand-maintained dispatch tables over one registry
**Structural · S4 · `serve.go:346-434` and `dualwrite.go:345-1330`**

`methodRegistry` (`methods.go:342`) is a 148-entry table-driven registry, and
`MethodDescriptor` (`methods.go:328-340`) already carries behaviour as data: a
`Handler methodHandler` function value, plus `Mutation`, `Resource`, `AllowedRoles`,
`Parameters`, `OfflineQueue`. The mutation surface does not use it. Instead:

- `serve.go dispatch` has a switch with **28** arms whose entire body is
  `return nil, fmt.Errorf("<family> publication requires durable dual-write execution")`
  (`serve.go:350,352,354,356,358,360,362,366,368,370,374,376,380,384,386,390,394,396,398,400,402,406,414,416,418,424,434` …).
- `dualwrite.go PrepareIntent` has a second switch, written as ~20 chained
  `if descriptor.Mutation == MutationX { … }` blocks, carrying **23** more of the same strings
  (`dualwrite.go:351,433,523,558,596,644,681,727,772,800,828,856,887,926,954,1003,1059,1110,1158,1206,1241,1289,1325`).

51 refusal strings, 56 including the variants elsewhere. Worse, the ~20 blocks in
`PrepareIntent` are the same 9 steps copy-pasted: authorize → `DualWrite.Enabled` check →
preparer field → assertion fallback → nil check → `decodeSignedEventParam(params, "x_event")` →
`signer == caller` → `preparer.PrepareXPublish(...)` → nil-bundle check → build `PreparedIntent`.
Compare `dualwrite.go:517-551` (workflow) with `:552-584` (template) with `:585-620` (triage):
they differ only in the mutation constant, the field name, the param name, and the request type.

**The correct shape:** a `Preparer` field on `MethodDescriptor` alongside the `Handler` field
that already exists (`methods.go:336`), populated per registry entry. Both switches collapse to
one table lookup and the 51 strings become one. The idiom is already established in this exact
struct, and `read_service.go:73-108` already demonstrates dispatch driven off
`descriptor.Handler` rather than a string switch. Net effect is a deletion of several hundred
lines, not an addition.

**The cost:** drift and churn, at the worst possible ratio. Adding one entity family today means
touching the registry, the `serve.go` refusal switch, the `dualwrite.go` preparation block, a new
`*PreparingLedger` interface (finding 9), a new `*EntityPublishRequest` struct, and a new
`Handler` field — six edits for one feature, five of them mechanical. Omitting any one of them
fails at runtime rather than at compile time, because both switches fall through to error
strings rather than to exhaustive type checks.

---

### 3. 25 capability fallbacks that can never fire, with `ok` discarded
**Structural · S5 · `dualwrite.go:365,414,437,527,562,600,648,685,731,776,804,832,860,891,930,958,1007,1063,1114,1162,1210,1245,1293,1372,1403`**

Every entity block in `PrepareIntent` reads:

```go
preparer := h.WorkflowMutations
if preparer == nil {
    preparer, _ = h.Ledger.(WorkflowConfigurationPreparingLedger)   // dualwrite.go:527
}
if preparer == nil {
    return nil, fmt.Errorf("handler does not support workflow configuration preparation")
}
```

The fallback cannot succeed. `Handler.Ledger` is typed `Ledger` (`serve.go:35`), and
`*RelayLedger` is the only production type in the repository with a `GetTask` method
(`relay.go:76`) — so it is the only possible production `Handler.Ledger`, and `Serve` assigns
exactly that (`relay.go:1533`). `*RelayLedger` has **six** `Prepare*` methods —
`PrepareCommentMutation` (`relay.go:276`), `PrepareCommentMutationFromBundle` (`:406`),
`PrepareTaskMutation` (`:484`), `PrepareTaskCompensation` (`:507`), `PrepareQueueMutation`
(`:826`), `PrepareClaimMutation` (`:868`) — and no embedded types (`relay.go:44-68` is all
named fields). The 25 entity preparers live on separate structs: `PrepareCycleCreate` is on
`*CycleMutationPreparer`, `PrepareSavedViewCreate` on `*SavedViewMutationPreparer`, and so on.
So `h.Ledger.(CyclePreparingLedger)` is statically guaranteed to fail, the discarded `ok`
silently confirms it, and control reaches the nil check that was already true one line earlier.

**The correct shape:** delete the fallback. The typed `Handler` fields immediately above each
site (`serve.go:63-110`: `MemoryMutations`, `WorkflowMutations`, `TemplateMutations`,
`CustomerMutations`, …) are the real and only wiring, and the `if preparer == nil` refusal that
follows already covers the unwired case.

**The cost:** cognitive load and false confidence, 25×. The code advertises a second supported
wiring topology that does not exist, so a reader cannot tell which field is authoritative, and
the `, _` teaches that a failed capability assertion here is expected and benign. It is the same
`interface{}` map-hopping pattern the package otherwise avoids, done with interfaces.

---

### 4. A correctness check that silently skips itself
**Structural · S5 · `rich_handlers.go:39-41`, `dualwrite.go:151-157`**

`rich_handlers.go:39` guards the duplicate-link and purge-marker validation:

```go
reader, ok := ledger.(duplicateTaskStateReader)
if !ok {
    return nil          // "no error" == "target is a valid duplicate"
}
```

Returning `nil` from a validator means *approved*. The check is skipped, not deferred, and
nothing records that it was skipped. One layer down, `preparationLedger.DuplicateTaskState`
(`dualwrite.go:151-157`) repeats the pattern and converts a missing capability into
`(TaskStateV3{}, false, nil)` — the same wire as "the target genuinely has no V3 state", which
`rich_handlers.go:47-49` then treats as "a legacy-only target cannot contain a V3 duplicate link
or purge marker" and also approves. Two stacked silent approvals on a state-integrity path.

**The correct shape:** the same file's own idiom for a capability it requires — the neighbouring
sites return an error (`linked_mutation.go:64-67`: "handler ledger does not support linked task
mutations"; `triage_accept.go:156-158`; `revert_mutation.go:107-109`). Better still, remove the
runtime question: `*RelayLedger` implements `DuplicateTaskState` unconditionally (`relay.go:87`),
so the capability is statically known and the type can be narrowed at the call site.

**The cost:** security surface. A ledger wiring change — or a test fake reused in a new place —
turns a duplicate/purge integrity check into a no-op, and no test can catch it because the
no-op path returns the success value.

---

### 5. Swallowed journal write on the durable reconciliation path
**Structural · S5 · `dualwrite.go:1906`**

```go
if errors.As(err, &reconcile) {
    _, _ = e.Journal.SaveWorkflowError(current.EventID, CommandOperationsQuorum,
        MutationWorkflowError{Code: reconciliationRequiredCode, Message: reconcile.Reason}, e.now())
}
return current, nil, err
```

This is the only unchecked `Journal` call in the executor's state machine. Its immediate
neighbours in the same `switch` all check: `AdvanceMutation` at `dualwrite.go:1892-1895`,
`AdvanceMutation` at `:1911-1915`, `SaveMutationReceipt` at `:1919-1923`. The journal exists so
that the reason a command stalled survives a crash; if this write fails, the operator gets a
command stuck at `CommandOperationsQuorum` with no recorded cause, and the process continues as
though the reason were durable.

**The correct shape:** the pattern used three lines below it — `if err != nil { return current,
nil, err }` — or, if the reconciliation error must take precedence, `errors.Join` the two so
neither is lost. The surrounding code is the citation (`dualwrite.go:1893`).

**The cost:** false confidence on the recovery path. The journal's whole value proposition is
that the failure reason is recoverable; this is the one place that quietly opts out of it.

---

### 6. Two hand-maintained copies of the closed role vocabulary, already drifted
**Structural · S4 · `authz.go:80` and `authz.go:1444`**

`serviceRoles()` declares the closed vocabulary:

```go
// authz.go:80
return []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleWorker,
    RoleReviewer, RoleReadOnly, RoleGuest, RoleNotificationWorker, RoleIntegrationBot, RoleTriager}
```

`allowedRole` iterates a second copy, in a **different order**:

```go
// authz.go:1444
for _, role := range []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher,
    RoleTriager, RoleWorker, RoleReviewer, RoleReadOnly, RoleGuest, RoleNotificationWorker, RoleIntegrationBot} {
```

`RoleTriager` is last in one and fifth in the other. In `allowedRole` the order is load-bearing:
first match wins, so it is the role-selection priority. In `serviceRoles()` it is not. The two
lists have already disagreed, and the doc comment above `allowedRole` (`authz.go:1439-1443`)
carefully explains *its* order ("the two service roles come after the human ones … integration-bot
last") without noting that the vocabulary is also declared elsewhere with different ordering.

**The correct shape:** `allowedRole` iterates `serviceRoles()`, and `serviceRoles()` is declared
in priority order with its comment moved there. The canonical list already exists at
`authz.go:79-81`; the fix is deleting the inline literal.

**The cost:** drift on the authorization path. Adding a role requires editing two lists, only one
of which has semantics attached, and the compiler will not notice if you edit one. The existing
divergence means one of the two is already wrong about intent.

---

### 7. A third status mapper, drifted: `STATUS_DEFERRED` becomes `"open"`
**Drift · S4 · `atomic.go:362-375`**

```go
// atomic.go:362
func statusString(issue *beadspb.Issue) string {
    switch issue.Status {
    case beadspb.Status_STATUS_IN_PROGRESS: return "in_progress"
    case beadspb.Status_STATUS_BLOCKED:     return "blocked"
    case beadspb.Status_STATUS_CLOSED:      return "closed"
    default:                                return "open"
    }
}
```

Two canonical mappers already exist and are byte-identical to each other:
`internal/nostr.StatusString` (`publisher.go:701-714`) and `taskmodel.StatusString`
(`model.go:912-925`). Both handle `beadspb.Status_STATUS_DEFERRED → "deferred"`. The local copy
does not, so a deferred task is reported as `"open"`. Both canonical mappers are **already
imported into the files that use the local one**: `serve.go:19` imports `internal/nostr` as
`nip34` and `serve.go:22` imports `taskmodel`, and `serve.go:1169` already calls
`nip34.StatusString(i.Status)` — one line of the same file, for the same field, using the right
helper. The drifted copy is called from `atomic.go:246` (the `ConflictError.Status` field
returned to clients) and `serve.go:553` (the `already_exists` conflict).

**The correct shape:** `nip34.StatusString(issue.Status)`, cited `internal/nostr/publisher.go:701`
and already in use at `serve.go:1169`.

**The cost:** drift with a client-visible symptom. A conflict response tells a caller a deferred
task is `open`, while a read of the same task through `taskResult` says `deferred`. This is the
same defect class already tracked as `nostrig-9orw` ("Three local mirrors of
taskmodel.IsSentinelTitle exist"), so the pattern is known.

---

### 8. Two parameter accessors with different coercion, both on the authorization path
**Drift · S4 · `serve.go:317-322` vs `authz.go:1610-1624`**

`dispatch` defines a local accessor:

```go
// serve.go:317
get := func(k string) string {
    if v, ok := p[k]; ok { return strings.TrimSpace(fmt.Sprint(v)) }
    return ""
}
```

`fmt.Sprint` stringifies whatever arrived: JSON `30617` becomes `"30617"`, `true` becomes
`"true"`, a nested object becomes `map[...]`. The package's canonical accessor refuses instead:

```go
// authz.go:1610
func stringParam(p map[string]any, key string) string {
    ...
    s, ok := value.(string)
    if !ok { return "" }
    return strings.TrimSpace(s)
}
```

Both are used on the same `params` map on the same request, and `get` feeds
authorization-relevant inputs: `get("repo_addr")` at `serve.go:325` (projection visibility) and
`serve.go:343` (`h.authorizeRepo`). Meanwhile `resolveAuthorizationRepo` resolves the same
`repo_addr` via `stringParam` (`authz.go:698`). So one non-string `repo_addr` resolves to a
coerced value in one gate and to empty in the other.

**The correct shape:** `stringParam(p, k)`, cited `authz.go:1610`, which is already used
throughout `dualwrite.go`, `triage_accept.go` and `authz.go` for exactly this. Delete the `get`
closure.

**The cost:** security surface plus drift. Two coercion policies for one field on one request
path means the authorization gate and the visibility gate can disagree about which repository
the caller named, and the difference is invisible at the call site (`get` and `stringParam` read
identically).

---

### 9. 26 single-implementation interfaces that own no policy
**Drift · S7/S1 · `abuse_budget_mutation.go:24`, `app_install.go:36`, `app_registration_mutation.go:45`, `atomic.go:116`, `compensation.go:231,302`, `conversation_mutation.go:32`, `customer_mutation.go:34`, `cycle_mutation.go:64`, `dashboard_mutation.go:42`, `formula_mutation.go:24`, `gate_mutation.go:24`, `identity_mutation.go:18`, `memory_mutation.go:31`, `molecule_lifecycle.go:123`, `molecule_mutation.go:142`, `notification_delivery_mutation.go:41`, `notification_state_mutation.go:60`, `project_health.go:54`, `project_mutation.go:67`, `retention_mutation.go:62`, `routing_rules_mutation.go:24`, `saved_view_mutation.go:62`, `sla_policy_mutation.go:24`, `team_policy_mutation.go:61`, `template_mutation.go:33`, `triage_mutation.go:73`, `view_user_intent_mutation.go:50`, `workflow_mutation.go:33`**

31 `*PreparingLedger` interfaces are declared in the package. For 26 of them, counting
implementations of the interface's distinguishing method across the whole repository yields
**exactly one production implementation and zero test fakes** (24 of 26 have zero fakes;
`Triage` and `Memory` have one test implementation each). Each is a single-method interface
paired 1:1 with a single `*XMutationPreparer` struct, and each is consumed at exactly one call
site — the `PrepareIntent` block of finding 2, which then re-widens it by runtime assertion
(finding 3).

They own no policy: no interface has more than one implementation to choose between, no
interface is used for substitution in a test, and no interface has a second method that would
make the abstraction a contract rather than a name.

**The correct shape:** type each `Handler` field as the concrete preparer it is always assigned —
`WorkflowMutations *WorkflowConfigurationMutationPreparer` rather than
`WorkflowConfigurationPreparingLedger` — which deletes 26 interface declarations and, with them,
the 25 fallback assertions of finding 3. The package already does exactly this for the
substitutable seams that genuinely have two implementations and a fake:
`MaterializerStateRepository`, `EventPublisher` (`sync.go:17`, 1 prod impl but 4 real consumers
across packages) and `indexstore.Store` (`serve.go:207`, with `internal/indexstore/storetest`
providing the shared fake). The distinction is already drawn in this codebase; these 26 are on
the wrong side of it.

**The cost:** cognitive load at scale, and it is the mechanism that makes finding 2 expensive.
Each new entity family costs a fresh interface whose only reader is the compiler, and a reader
tracing "who prepares a saved view" must follow field → interface → assertion → concrete type
instead of reading one field declaration.

---

### 10. Whole-module twins: cycle membership and project membership
**Drift · S4 · `cycle_membership.go` and `project_membership.go`**

The two files are structural copies:

| | `project_membership.go` | `cycle_membership.go` |
|---|---|---|
| request | `ProjectMembershipRequest{Repository, Project, TaskID, ExpectedProjectEventID}` (`:24`) | `CycleMembershipRequest{Repository, Cycle, TaskID, ExpectedCycleEventID, …}` (`:38`) |
| add | `PrepareAddTask` (`:45`) | `PrepareAddTask` (`:95`) |
| remove | `PrepareRemoveTask` (`:54`) | `PrepareRemoveTask` (`:100`) |
| core | `prepare(ctx, request, add bool)` (`:58`) | `prepare(ctx, request, add bool)` (`:104`) |
| result | `projectMembershipResult` (`:139`) | `cycleMembershipResult` (`:280`) |

Even the doc comments match verbatim: "renders the deterministic command result"
(`project_membership.go:138`, `cycle_membership.go:279`). The result builders are the clearest
case — identical `add`→`"add"`/`"remove"` derivation, identical map modulo the `"project"` vs
`"cycle"` key, identical conditional `task_revision` — diverging only in the extra
`previous_cycle` key.

**The correct shape (result builders):** one helper taking the scope key as a parameter, since
both already receive `Repository` and `TaskID` and produce the same five fields. The
`previous_cycle` key is additive at the one call site that has it. This is a straight deletion of
~15 lines, citing `project_membership.go:139-152` and `cycle_membership.go:281-298` as the two
bodies to fold.

**The correct shape (whole module): needs review.** Unifying the preparers would mean a generic
scoped-membership abstraction over two different index readers (`IndexstoreCycleTaskReader`
`cycle_membership.go:255` vs the project reader) and two different CAS tokens, which is plausibly
*larger* than the duplication. Flagged, not prescribed.

**The cost:** drift. A fix to membership CAS semantics or to the result contract must be found and
applied twice, and the two already differ in whether the `unchanged` flag comes from a plan
object or a bare bool.

---

### 11. `annotateQuality` and `annotateQueueQuality`
**Drift · S4 · `serve.go:1396-1412` and `serve.go:1414-1424`**

The second function is the first one with a single branch removed:

```go
// serve.go:1396                                  // serve.go:1414
if h == nil || h.Quality == nil || len(ids) == 0   // identical
quality, err := h.Quality.GetQuality(ctx, ids)     // identical
if err != nil { r["quality_error"] = ...; return } // identical
if len(ids) == 1 { r["quality"] = q; return }      // ← absent in the queue variant
r["quality"] = quality                             // identical
```

The behavioural difference is confined to `len(ids) == 1`: for a queue holding exactly one task,
`r["quality"]` is a map keyed by task ID; via the task variant it is the bare quality value. Two
response shapes for one field, selected by which of two near-identical helpers the call site
reached for.

**The correct shape:** one `annotateQuality` whose single-ID unwrap is explicit at the call site
(the queue caller passes the full slice and the task caller passes one ID), citing
`serve.go:1396` as the body to keep. If the shape difference is deliberate, it needs a comment
saying so — currently nothing distinguishes them but the name.

**The cost:** drift with a client-visible response-shape inconsistency, and the 11 duplicated
lines must be fixed twice.

---

### 12. Two Prometheus exposition writers in one response body
**Drift · S4/C5 · `observability.go:556-590`, `:701-712`; `internal/metrics`**

`handleMetrics` builds `/metrics` two different ways in one buffer. The registry way, last:

```go
o.operational.Write(&b)      // observability.go:592
```

`metrics.Registry` / `metrics.Family` (`internal/metrics/metrics.go:125-240`) own name, help,
kind, label names, and bounded label vocabularies (`Closed`, `Capped`, `metrics.go:78,90`), and
`Family.Write` emits `# HELP` and `# TYPE` headers (`metrics.go:227`). The hand-rolled way,
first: 11 bare counters through a local `writeMetric` that emits `"%s %d\n"` and nothing else
(`observability.go:701-703`), two event gauges through `writeEventMetrics`
(`observability.go:705-712`), and four inline `fmt.Fprintf` calls for the histogram family
(`observability.go:583-588`).

So a scrape of this endpoint receives `nostrig_events_processed_total`,
`nostrig_conflicts_total`, `nostrig_denials_total`, `nostrig_outbox_queue_depth`,
`nostrig_ready` and six more with **no `# TYPE`** — counters and gauges indistinguishable — while
the series below them in the same body are fully typed.

**The correct shape (the 13 counters and gauges):** register them as
`metrics.NewFamily(name, help, metrics.KindCounter, nil, nil)` on the registry that
`serviceObserver` already holds (`observability.go:619`, `metrics.Operational.Registry()`
`operational.go:151`) and drop `writeMetric`/`writeEventMetrics`. `metrics.KindCounter` and
`KindGauge` already exist (`metrics.go:65-67`), and `Registry.Write` already does the rendering
(`metrics.go:288`).

**The correct shape (the histogram): needs review.** `metrics.Kind` has only counter and gauge
(`metrics.go:64-67`), so moving the latency histogram to the registry means adding a histogram
kind — plausibly larger than the four `Fprintf` lines it would replace. Not prescribed.

**The cost:** drift plus a real observability defect. Untyped series degrade to untyped in
Prometheus, so rate() on the counters is unguarded and the dashboards cannot tell a counter from
a gauge; and cardinality discipline (the `Vocabulary` bounds) applies to half the endpoint.

---

### 13. `cleanStrings` duplicated byte-for-byte four times
**Drift · S4 · `sync.go:440`; also `cmd/manifest/main.go:1213`, `internal/beads/relay_backend.go:374`, `internal/cliapp/signer.go:244`**

Four identical 14-line trim-drop-empty-dedupe helpers. `sync.go:440`,
`cmd/manifest/main.go:1213` and `internal/beads/relay_backend.go:374` are character-for-character
identical; `internal/cliapp.CleanStrings` (`signer.go:244`) differs only in the loop variable
name and a `make` capacity hint — **and is already exported**. `taskfabric`'s copy is used
heavily, including on the dual-write config path (`dualwrite.go:81`).

**The correct shape:** one exported helper. `cliapp.CleanStrings` cannot be the home —
`internal/cliapp` imports `internal/taskfabric` (`interchange_client.go:15`), so the dependency
runs the wrong way — so the move is into a leaf package; `internal/envutil` (`env.go`, two
functions, imports nothing local) is the existing candidate. This is a *move* of a body that
already exists verbatim four times, not new code.

**The cost:** drift, low blast radius but four-way. The four copies agree today; nothing keeps
them agreeing, and one of them gates dual-write repository/policy resolution.

---

### 14. Wire-visible IDs asserted by recomputing them with the production hash
**Confidence · S2 · `rich_mutation_test.go:88,89,210,211,212`, `operation_compiler_test.go:107`**

```go
// rich_mutation_test.go:88
{protocol.OpSetAdd, "skills", stableMutationID("set", intent.CommandID, "skills", "rust"), nil},
```

`stableMutationID` (`operation_compiler.go:1024-1031`) is `sha256` over NUL-separated parts. Its
output is an `ElementID` on published `protocol.Operation` values — a wire-visible,
content-addressed identity that remote clients and the indexer key on. Six assertions establish
that the compiler's element IDs equal `stableMutationID(...)` by calling `stableMutationID`.
That tautology holds for any implementation: drop the NUL separator, reorder the parts, change
the `"set"` prefix, or swap the hash, and all six assertions still pass while every published
element ID changes.

**The correct shape:** pinned golden vectors, which this package already has and already uses for
exactly this purpose — `testdata/v1/mutation-contract.json` with the
`-update-mutation-contract` regeneration flag (`mutation_contract_test.go:17`, path at `:79`).
Its own doc comment states the principle: "the contract is exported rather than described"
because "a browser that kept its own copy of that mapping would drift from it silently"
(`mutation_contract_test.go:18-31`). Element IDs are the same category of frozen value.

**The cost:** false confidence on a wire contract. The test suite currently cannot detect a
change to the identity function, which is the one thing about it that must never change
silently.

---

### 15. Three test-only function seams on the production ledger struct
**Confidence · S5/S7 · `relay.go:57,58,66`**

`RelayLedger` carries three unexported function fields, each guarded by a nil check in
production code:

- `claimTaskLoader` (`relay.go:57`), read at `relay.go:1012-1013`, assigned only at
  `claim_coordinator_test.go:122`
- `claimQueueLoader` (`relay.go:58`), read at `relay.go:1019-1020`, assigned only at
  `claim_coordinator_test.go:123`
- `taskStateEvents` (`relay.go:66`), assigned only at `dualwrite_create_test.go:200`,
  `supersede_frontier_cas_test.go:181`, `workflow_acceptance_test.go:197`

Its own comment concedes the shape: "production leaves it nil and reads from the configured
relays" (`relay.go:65-66`). So production carries three branches that are always false, and the
tests that matter most — frontier CAS, supersede, workflow acceptance — exercise a different
code path from the one that ships.

**The correct shape:** `internal/testsupport/fakerelay` (`fakerelay/fakerelay.go`), which already
exists and is used by 14 test files across the repo including `internal/nostr`'s own client,
publisher, reconnect and liveness suites (`internal/nostr/client_test.go`,
`publisher_publish_test.go`, `reconnect_cursor_test.go`, `liveness_test.go`) and the
opshardening acceptance journeys. `internal/taskfabric` is the package that substitutes the
relay with private struct fields instead.

**The cost:** confidence. Three seams mean the substituted path and the shipped path differ at
precisely the fetch boundary these tests are meant to cover, and the production struct grows
fields no production caller sets.

---

### 16. A forwarder that exists for its tests
**Confidence · S7 · `relay.go:2039-2041`**

```go
func validateIntent(ev *gonostr.Event, recipient string, verify serveVerifier) error {
    return validateIntentEvent(ev, recipient, verify, false)
}
```

Its only callers are three assertions at `serve_test.go:671,674,682`. No production code calls
it.

**The correct shape:** delete it and have the three test lines call
`validateIntentEvent(ev, recipient, verify, false)` — same package, same file
(`relay.go:2043`), already the signature every production caller uses
(`relay.go:2011` in the dead function of finding 17, and the live `commandProcessor` path).

**The cost:** load, and a small confidence cost: a production-looking function whose default
argument is chosen by the test rather than by a caller.

---

### 17. A dead 48-line, 12-parameter twin of the live serve path
**Load · S6 · `relay.go:1990-2037`**

```go
func serveRelayEvent(ctx context.Context, relays []string, signer nip34.Signer,
    contextSigner casnostr.Signer, handler *Handler, unwrap serveUnwrapper, wrap serveWrapper,
    publishWrapped serveWrappedPublisher, responsePublisher EventPublisher,
    reportError serveErrorReporter, verify serveVerifier, event *gonostr.Event) error
```

`grep -rn "serveRelayEvent" --include="*.go" .` over the whole repository returns exactly one
line: the declaration. Zero callers, including in tests. The body implements
verify → unwrap → `validateIntentEvent` → `HandleIntent` → wrap → publish — the same pipeline
the live `commandProcessor` owns, minus the command journal, i.e. an obsolete pre-durability
path. Its 12 parameters are, field for field, what `commandProcessor` already holds as struct
fields (`command_processor.go:25-42`: `handler`, `signer`, `contextSigner`, `relays`, `unwrap`,
`wrap`, `publishWrapped`, `reportError`, `verify`).

**The correct shape:** deletion. The live path is `commandProcessor` (`command_processor.go:25`),
constructed at `relay.go:1817`.

**The cost:** load and false confidence. 48 lines of plausible, compiling, tested-looking serve
logic that no request reaches, sitting in the middle of the 2117-line relay file, where a reader
tracing "how is an intent served" will find it first and find that it does not journal.

---

### 18. A boolean flag with exactly one legal value, plumbed through four layers
**Load · S1/S9 · `dualwrite.go:37,78`; `relay.go:47,1519`; `cmd/manifest/main.go:878,921`**

`--strict-v2-shadow` is a CLI flag (`cmd/manifest/main.go:921`, default `true` via
`envBool("MANIFEST_STRICT_V2_SHADOW", true)`). It flows into
`DualWriteConfig.StrictShadowEquivalence` (`dualwrite.go:37`). The only code that reads that
field is its own validator:

```go
// dualwrite.go:78
if !c.StrictShadowEquivalence {
    return fmt.Errorf("dual-write requires strict V2 shadow equivalence")
}
```

Setting the flag to `false` makes the server refuse to start whenever dual-write is enabled —
and dual-write is the only mode in which mutations execute (findings 1, 2). The flag therefore
has one legal value. It is then copied onto `RelayLedger.StrictShadowEquivalence`
(`relay.go:1519`), where it is **never read**: `grep` for the identifier across the package
returns the declaration (`relay.go:47`), the assignment (`relay.go:1519`), and nothing else.

**The correct shape:** delete the flag, the config field, the validator arm, and the dead
`RelayLedger` field. The strict behaviour is unconditional in the planner already, which is why
nothing reads the field.

**The cost:** config sprawl and false confidence. An operator reading `serve --help` believes
there is a safety knob to relax under pressure; there is not. The dead `RelayLedger` field
suggests the ledger branches on it; it does not. And the test that pins this
(`serve_test.go:261-265`, "cutover without strict V2 shadow equivalence was accepted") ratifies
the knob's existence rather than its behaviour.

---

### 19. A 624-line function that hand-writes a check the registry already declares
**Load · S9/S1 · `authz.go:693-1316`**

`resolveAuthorizationRepo` is one function spanning 624 lines: a switch over
`descriptor.Resource` mixing parameter parsing (`stringParam`, `paramList`), index IO
(`h.lookupAuthzTask`, `authz.go:706`), coordinate policy
(`teamPolicyCoordinateAnchor`, `:1377`), and error formatting. Within it, the literal
`"repo_addr is required"` appears **28 times**.

`repo_addr` is already declared required, per method, in the registry:
`ParameterExpectations{Required: []string{"repo_addr", …}}` (`methods.go:346,353,…`). And the
registry-driven gate that enforces it already exists:

```go
// read_service.go:135
for _, name := range descriptor.Parameters.Required {
    value, present := params[name]
    if !present || value == nil {
        return fmt.Errorf("method %s requires parameter %q", descriptor.Name, name)
    }
    ...
}
```

`validateProjectedReadParams` is applied to the read gateway only (`read_service.go:70`). Its own
doc comment states the principle — "The descriptor is the only authoritative statement of what a
method reads" — and notes that the equivalent on the mutation surface is enforced by the "bd
parameter rules", which are a *test*-level class rule
(`bd_parameter_rule_test.go`, package `taskfabric_test`), not a runtime gate. So the mutation
path re-derives at runtime, 28 times, what the registry already declares and one sibling
function already checks generically.

**The correct shape:** run `validateProjectedReadParams(descriptor, p)` — cited
`read_service.go:117` — from `dispatch` (`serve.go:298`) before authorization, and delete the 28
inline presence checks. The remaining per-resource logic in `resolveAuthorizationRepo` is the
part that genuinely differs (task-repository cross-checks, coordinate anchoring) and can then be
split by resource family.

**The cost:** load and drift. 624 lines is past the point where the switch can be read as a
table; the 28 identical strings mean a change to the refusal wording or to the trimming/empty
rule is a 28-site edit; and the same requirement now has three sources of truth (registry, read
gateway, this function) plus a test rule.

---

### 20. Validating that the caller sorted its own input
**Load · S1 · `dualwrite.go:57-76`**

```go
configuredCapabilities := append([]materializer.AuthorityCapability(nil), c.MigrationAuthorization.Capabilities...)
capabilities := append([]materializer.AuthorityCapability(nil), configuredCapabilities...)
sort.Slice(capabilities, ...)
for i, capability := range capabilities {
    ...
    if configuredCapabilities[i] != capability {
        return fmt.Errorf("dual-write migration capabilities must be sorted")
    }
    ...
    if i > 0 && capabilities[i-1] == capability {
        return fmt.Errorf("dual-write migration capabilities must be unique")
    }
}
```

`Validate` copies the slice twice, sorts one copy, compares it element-wise to the other to
assert the caller pre-sorted, and separately asserts uniqueness. It also requires
`MigrationAuthorization.Outcome == materializer.AuthorizationAllow` (`:54`) — a field with one
legal value on this path, like finding 18. The sole production producer of this slice is
`parseV3MigrationCapabilities` in `cmd/manifest/main.go:857`, one call away.

**The correct shape:** sort and de-duplicate at the boundary — the package already has the
primitive for the string form of exactly this (`cleanStrings`, `sync.go:440`, trim-drop-dedupe)
and `validMigrationCapability` (`dualwrite.go:86`) for membership. Normalise on ingest, validate
membership only.

**The cost:** load. Twenty lines and two slice copies express "the operator typed the flags in
alphabetical order", which is not an invariant worth an error message; and the "must be sorted"
refusal will read to an operator as a protocol requirement rather than an implementation
artifact.

---

### 21. Eleven parameters, three of them booleans
**Load · S3 · `claim_coordinator.go:386`**

```go
func (c *ClaimCoordinator) planClaimOperations(ctx context.Context, resources ClaimResources,
    resolved coordination.ResolvedPolicy, worker string, duration time.Duration, now time.Time,
    releaseOnly bool, releaseLeaseID string, projectV2Lifecycle bool, soft bool)
    (*MutationBundle, *ClaimPlan, error)
```

Three booleans plus `releaseLeaseID`, whose meaning depends on `releaseOnly`. A call site reads
as `..., true, leaseID, false, true)` with nothing at the call site naming the flags.

**The correct shape:** the request-struct idiom this package already uses for exactly this
shape — `ClaimMutationRequest` (`atomic.go:131-141`: repository, queue, task, worker, requested
duration, command event, caller, at) and `ClaimResources` (`atomic.go:146-155`). The mode
booleans are also already modelled as data elsewhere: `descriptor.Handler == handleTaskRelease`
distinguishes release from claim at `dualwrite.go:311`.

**The cost:** load, on the claim/lease correctness path. Adding a fourth mode means a fourth
positional boolean, and a transposed pair of `bool` arguments compiles silently.

---

### 22. A doc comment describing a design the function abandoned
**Load · S3 · `dualwrite.go:194-196`**

```go
// PrepareIntent runs the existing registry handler against a preparation
// adapter. This preserves every callback validation and legacy result field.
```

Two of `PrepareIntent`'s paths do that: the comment path (`dualwrite.go:1446-1450`, building
`commentPreparationLedger` and calling `preparedHandler.dispatch`) and the task path
(`:1468-1480`, building `preparationLedger`). The other ~20 paths do not go near the registry
handler — they call a preparer directly (`dualwrite.go:517-620` and the rest of finding 2) and
hand-roll the prologue `dispatch` would have run: request unmarshal (`:207-210`), method-tag
fallback (`:211-213`), `methodDescriptor` (`:214`), `decodeParamObject` (`:219`), `h.authorize`
(`:224`, `:240`, `:259`, `:311`, `:519`, `:554`, `:590`, …), and `h.authorizeRepo` (`:264`,
`:313`) — each a duplicate of `serve.go:299-345`. On the task path, where `dispatch` *is* called,
`h.authorize` therefore runs twice per request.

**The correct shape:** correct the comment, and lift the shared prologue into one helper that
both `dispatch` and `PrepareIntent` call — the pieces are already single functions
(`methodDescriptor`, `decodeParamObject`, `h.authorize`, `h.authorizeRepo`), so this is
extraction, not new logic.

**The cost:** cognitive load and drift on the authorization path. The comment sends a reader
looking for registry-handler semantics that 20 of 22 paths do not have, and the duplicated
prologue means two places must agree on which resource ID and repository each method authorizes
against.

---

### 23. Barrier-wait loop inlined twice beside an existing helper
**Load · S4 · `triage_accept_test.go:381-390` and `:468-477`**

The same ten-line deadline-bounded `os.Stat` poll appears twice in `triage_accept_test.go`. The
same package already factors it:

```go
// materializer_state_process_test.go:250
func waitForMaterializerCASFile(path string, timeout time.Duration) error
```

Both files are `package taskfabric`, so the helper is in scope.

**The correct shape:** call the existing helper (renaming it to drop the `Materializer`
qualifier, since the body is scope-agnostic), cited
`materializer_state_process_test.go:250-265`.

**The cost:** load only. Three copies of a timing-sensitive wait mean a flake fix (raising the
deadline, handling a different `os` error) has to be found three times.

---

### 24. Marshal error dropped on the conflict-response path
**Cosmetic · S5 · `atomic.go:211-214`**

```go
func (e *ConflictError) responseData() json.RawMessage {
    data, _ := json.Marshal(e)
    return data
}
```

`ConflictError` is a flat struct of strings and a `[]string`, so `Marshal` will not fail today —
which is why this is cosmetic rather than a defect. It is listed because the return value feeds
the JSON-RPC `Error.Data` clients parse (`serve.go:242`, `:262`), so a future field of a
non-marshalable type would silently emit `null` as the conflict payload.

**The correct shape:** return `(json.RawMessage, error)` and let the two call sites handle it,
or — smaller — keep the signature and fall back to a literal
`json.RawMessage(`{"resource":"unknown"}`)` on error. The package's own convention is the former:
every other `json.Marshal` in `dualwrite.go`'s prepare paths checks (`:1456`, `:1475`).

**The cost:** small security-surface/observability risk deferred to whoever adds a field.

---

### 25. A doc comment attached to the wrong function
**Cosmetic · S3 · `observability.go:598-607`**

The comment block reads "`Metrics` exposes the bounded metric set so the serving paths can record
into it. It returns a write-only view by convention…", continues for four more lines about
`Metrics`, and then — inside the same uninterrupted block — begins
"`metricsRepository` is the repository label for process-wide gauges." It is attached to
`metricsRepository` (`:610`). `Metrics` itself (`:619`) is undocumented.

**The correct shape:** split the block; the `Metrics` paragraph moves to `:619`. Mechanical.

**The cost:** cosmetic, but it is evidence of the churn this audit is about: two sessions edited
adjacent functions and the comments merged.

---

### 26. `%v` for an error in a format string that already uses `%w`
**Cosmetic · C2 · `hierarchy_mutation.go:431`**

```go
return protocol.TaskStateV3{}, fmt.Errorf("%w: decode task %s checkpoint: %v",
    indexstore.ErrIntegrityViolation, record.Key.TaskID, err)
```

The sentinel is wrapped correctly; the underlying decode error is flattened to text, so
`errors.As` cannot reach it. (`notification_query.go:247` also uses `%v`, but on a `[]string` of
reasons, which is correct.)

**The correct shape:** `errors.Join`, or `%w` on both with Go's multi-`%w` support. The package
uses `%w` correctly nearly everywhere else (174 sites), so this is a single outlier.

**The cost:** cosmetic; a caller cannot programmatically distinguish decode failure modes under
the integrity sentinel.

---

## Top 5 by severity

1. **Finding 1 — dual-write is a scaffold with no terminal state and no tracked completion.**
   The docs promise `shadow mode → dual-write → V3-authoritative`; grep over the whole repo finds
   no shadow mode and no V3-authoritative mode, and no open beads issue mentions dual-write,
   cutover, or the migration. The package's largest file is a permanent bridge. Fix this first,
   because findings 2, 3, 18 and 22 are all downstream of it and are otherwise not worth fixing
   in place.

2. **Finding 2 — two parallel hand-maintained dispatch tables, 51 copy-pasted refusal strings.**
   `serve.go dispatch` has 28 arms that only return "requires durable dual-write execution";
   `dualwrite.go PrepareIntent` has 23 more plus ~20 copies of the same 9-step publish block.
   `MethodDescriptor` already carries behaviour as data (`methods.go:336`). The correct shape is a
   `Preparer` field on the registry, which deletes several hundred lines and makes a new entity
   family one edit instead of six.

3. **Finding 3 — 25 unreachable capability fallbacks with `ok` discarded.**
   `preparer, _ = h.Ledger.(XPreparingLedger)` cannot succeed: `*RelayLedger` is the only
   possible production `Handler.Ledger` (`relay.go:76` is the repo's only `GetTask`) and it has
   six `Prepare*` methods, none of them the entity preparers. 25 sites advertise a wiring
   topology that does not exist and teach that a failed capability assertion is benign.

4. **Finding 4 — a correctness check that silently approves when a capability is missing.**
   `rich_handlers.go:39-41` returns `nil` (= approved) from the duplicate-link/purge-marker
   validator when the ledger does not satisfy `duplicateTaskStateReader`, and
   `dualwrite.go:151-157` stacks a second silent fallback beneath it. Every neighbouring call
   site returns an error in the same situation (`linked_mutation.go:64`, `triage_accept.go:156`,
   `revert_mutation.go:107`).

5. **Finding 6 — two hand-maintained copies of the closed role vocabulary, already drifted.**
   `authz.go:80` and `authz.go:1444` list the same 11 roles in different orders, and only the
   second one's order is load-bearing (it is the first-match-wins priority for role selection).
   A canonical `serviceRoles()` already exists; the inline literal should be deleted.

*(Finding 5 — the swallowed journal write at `dualwrite.go:1906` — is the narrowest structural
item and the cheapest single fix in this report: one `if err != nil` to match the three
neighbouring journal calls in the same switch.)*
