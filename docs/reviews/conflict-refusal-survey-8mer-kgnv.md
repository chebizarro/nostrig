# Survey: Conflict() & Refuse() Call Sites

**Date**: 2026-09-08
**Sessions**: 8mer (misclassification) + kgnv (unique typed refusal codes)
**Status**: Analysis only — no fixes applied

---

## TASK 1 (8mer): Misclassified `cliapp.Conflict()` Call Sites

### Methodology

Enumerate every `cliapp.Conflict()` (and bare `Conflict()`) call site in non-test Go code. Classify each:

1. **Genuine conflict-with-concurrent-state** — correct use of Conflict()
2. **Validation refusal** — a bad-input or precondition failure that should use a different kind (`Usage`, `Rejected`, `Internal`)
3. **Coordinator-authority refusal** — a capability/authorization check that should use a different kind (`Rejected`, `Incomplete`)

The definition of a *genuine conflict*: the caller's view of state is stale or the state has been claimed/locked by another actor. The canonical remediation is "refresh and retry against the current revision."

### Full Enumeration (12 call sites)

| # | File:Line | Code | Classification | Correct Kind |
|---|-----------|------|---------------|---------------|
| 1 | `cmd/bd/formula_commands.go:51` | `formula_invalid` | ❌ **Validation refusal** | `Usage` or `Internal` |
| 2 | `internal/cliapp/formula_commands.go:128` | `cook_failed` | ❌ **Validation refusal** | `Usage` or `Internal` |
| 3 | `internal/cliapp/memory_sealing.go:149` | `epoch_key_stale` | ✅ Genuine conflict | (correct) |
| 4 | `internal/cliapp/memory_sealing.go:155` | `epoch_key_not_held` | ❌ **Authority refusal** | `Rejected` or `Incomplete` |
| 5 | `internal/cliapp/mutation_queue.go:978` | `queue_flush_conflicted` | ✅ Genuine conflict | (correct) |
| 6 | `internal/cliapp/mutation_queue.go:1005` | `queue_locked` | ✅ Genuine conflict | (correct) |
| 7 | `internal/cliapp/mutation_queue.go:1007` | `queue_version_conflict` | ✅ Genuine conflict | (correct) |
| 8 | `internal/cliapp/mutation_queue.go:1009` | `queue_leased` | ✅ Genuine conflict | (correct) |
| 9 | `internal/cliapp/revision.go:78` | `revision_mismatch` | ✅ Genuine conflict | (correct) |
| 10 | `internal/cliapp/security.go:69` | `team_key_epoch_forked` | ✅ Genuine conflict | (correct) |
| 11 | `internal/cliapp/security.go:154` | `rotation_without_recipients` | ❌ **Validation refusal** | `Usage` |
| 12 | `internal/cliapp/security.go:197` | `epoch_distribution_failed` | ❌ **Operational error** | `Internal` |

**Summary**: 5 of 12 call sites (42%) are misclassified. 7 are correct.

### Misclassification Detail

#### #1 `formula_invalid` — `cmd/bd/formula_commands.go:51`
```go
return bdcompat.WithCommand("cook", cliapp.Conflict("formula_invalid", err))
```
A formula source file fails to load or parse. This is a **local input validation failure** — the remote state is not involved. Conflict's remediation ("refresh the task and retry against its current revision") is nonsensical here.
- **Proposed fix**: `cliapp.Usage("formula_invalid", err)` — bad command input.

#### #2 `cook_failed` — `internal/cliapp/formula_commands.go:128`
```go
return formula.ProtoV1{}, Conflict("cook_failed", err)
```
Same as #1 but called from the shared `Cook()` function. Formula evaluation fails locally (context deadline already handled above). Not a state conflict.
- **Proposed fix**: Return `err` wrapped as `Usage("cook_failed", err)` or `Internal` depending on whether the failure is a bad input or a process error. Since `formula.Cook()` failures are typically bad bindings/variables, `Usage` is more appropriate.

#### #4 `epoch_key_not_held` — `internal/cliapp/memory_sealing.go:155`
```go
return payload, 0, Conflict("epoch_key_not_held",
    fmt.Errorf("this workspace holds no epoch key for %s; run manifest grant sync-keys: %w", team, err))
```
This is the **default** branch after checking for `ErrStaleEpoch` (correctly Conflict) and `ErrEpochUnverified` (correctly Incomplete). The default catches errors where the workspace holds **no** epoch key for this team at all — it was never a recipient, or the key store is empty. This is a capability/authorization gap, not a concurrency conflict. The remediation doesn't match Conflict's standard remediation.
- **Proposed fix**: `Rejected("epoch_key_not_held", ...)` if the workspace was never authorized; or `Incomplete(...)` if the key store simply hasn't been synced. The ambiguity suggests this branch should itself be split into two cases if `epochcustody` provides a distinguishable error.

#### #11 `rotation_without_recipients` — `internal/cliapp/security.go:154`
```go
return nil, Conflict("rotation_without_recipients",
    fmt.Errorf("a private team rotation requires at least one authorized recipient"))
```
The caller requests a rotation but there are zero authorized recipients. This is a **logical precondition violation** — a meaningless operation request, not a state conflict. Retrying at current revision will not help.
- **Proposed fix**: `Usage("rotation_without_recipients", ...)` — the input is invalid.

#### #12 `epoch_distribution_failed` — `internal/cliapp/security.go:197`
```go
return nil, Conflict("epoch_distribution_failed", err)
```
The NIP-44 distribution step fails (encryption of epoch key per recipient). This is an **operational error** (crypto failure, bad recipient key), not a concurrency conflict. Retrying at current revision is potentially harmful — it would regenerate the epoch key and retry against the same (potentially bad) recipient set.
- **Proposed fix**: `Internal("epoch_distribution_failed", err)` — an unexpected failure in the distribution pipeline. If the underlying error is a bad recipient key, `Usage` might be more appropriate.

---

## TASK 2 (kgnv): Conflict() Family Lacks Unique Typed Refusal Codes

### Methodology

Enumerate every `Conflict()` / `refuse()` / analogous refusal site across Go **and** TypeScript. Group by:

1. Same underlying concern (multiple sites sharing the same logical refusal)
2. Distinct concerns emitting overlapping/confusable messages
3. Sites already using typed codes

### Go — Conflict() Family (cliapp package)

#### All conflict codes (string literals, not enumerated)

| Code | File:Line | Concern Group |
|------|-----------|---------------|
| `formula_invalid` | `cmd/bd/formula_commands.go:51` | Formula evaluation failure |
| `cook_failed` | `internal/cliapp/formula_commands.go:128` | Formula evaluation failure (same concern as above) |
| `epoch_key_stale` | `internal/cliapp/memory_sealing.go:149` | Epoch key staleness |
| `epoch_key_not_held` | `internal/cliapp/memory_sealing.go:155` | Epoch key missing (no authority) |
| `queue_flush_conflicted` | `internal/cliapp/mutation_queue.go:978` | Queue flush — conflict summary |
| `queue_locked` | `internal/cliapp/mutation_queue.go:1005` | Queue entry locked |
| `queue_version_conflict` | `internal/cliapp/mutation_queue.go:1007` | Queue version conflict |
| `queue_leased` | `internal/cliapp/mutation_queue.go:1009` | Queue entry leased |
| `revision_mismatch` | `internal/cliapp/revision.go:78` | Asserted revision ≠ current |
| `team_key_epoch_forked` | `internal/cliapp/security.go:69` | Epoch fork detected |
| `rotation_without_recipients` | `internal/cliapp/security.go:154` | Zero recipients |
| `epoch_distribution_failed` | `internal/cliapp/security.go:197` | Distribution failure |
| `remote_rejected` | `internal/cliapp/mutation.go:196` | Omnibus remote refusal (sub-classified by message) |

**Key finding**: All 13 codes are ad-hoc string literals with **no enumeration**, no constant declarations, and **no test asserting completeness**. A caller must match on string prefix/suffix or trust the exit code (3 = Conflict), which collapses all of these into one indistinguishable bucket.

#### Grouping by concern

| Concern | Codes Sharing It | Overlap Risk |
|---------|-----------------|--------------|
| Formula evaluation failure | `formula_invalid`, `cook_failed` | **High** — two names for the same logical refusal |
| Queue concurrency | `queue_locked`, `queue_version_conflict`, `queue_leased` | **Medium** — distinct sub-concerns but same parent category |
| Epoch key state | `epoch_key_stale`, `epoch_key_not_held` | **Medium** — different root causes, same code family |
| Remote rejection (omnibus) | `remote_rejected` | **High** — message substring dispatch determines actual kind |
| Revision staleness | `revision_mismatch` | Low — single site |
| Team key forked | `team_key_epoch_forked` | Low — single site |
| Rotation preconditions | `rotation_without_recipients` | Low — single site |
| Distribution failure | `epoch_distribution_failed` | Low — single site |

### Go — refuse() Family (tasktemplate package)

**Already has a typed enum**: 39 `Reason*` constants in `internal/tasktemplate/types.go:307-355`, categorized into three groups:

| Group | Constants | Count |
|-------|-----------|-------|
| Template resolution/validation | `ReasonTemplateUnresolved`, `ReasonTemplateIncomplete`, `ReasonTemplateInvalid`, `ReasonTemplateVariant`, `ReasonTemplateScope`, `ReasonTemplateBody` | 6 |
| Workflow/state/labels | `ReasonWorkflowUnavailable`, `ReasonWorkflowIncomplete`, `ReasonWorkflowScope`, `ReasonStateUnknown`, `ReasonStateDisabled`, `ReasonPriorityInvalid`, `ReasonLabelUnknown`, `ReasonLabelDisabled`, `ReasonLabelGroupExclusive`, `ReasonLabelGroupRequired` | 10 |
| Project/cycle/facts | `ReasonProjectUnknown`, `ReasonProjectFactsIncomplete`, `ReasonCycleUnknown`, `ReasonCycleFactsIncomplete`, `ReasonTitleMissing`, `ReasonTitleContext`, `ReasonOverrideInvalid`, `ReasonOccurrenceInvalid`, `ReasonRecurrenceMissing`, `ReasonRecurrenceDisabled`, `ReasonFactsInvalid` | 11 |
| Form validation | `ReasonFormUnpinned`, `ReasonFormConforms`, `ReasonFormRevisionUnseen`, `ReasonFormRevisionStale`, `ReasonFormCoordinate`, `ReasonFormVariant`, `ReasonFormUnknownField`, `ReasonFormMissingField`, `ReasonFormFieldInvalid` | 9 |
| Recurrence | `ReasonSkipNotRecurring`, `ReasonSkipDisabled`, `ReasonSkipSeriesExhausted` | 3 |

The `Refusal` type carries both `Reason` (stable code) and `Detail` (human message). The `RefusalReason()` extractor allows callers to switch on the code rather than parse the message. **This is the exemplary pattern.**

### Go — refuse() Family (other packages)

| Package | File | Type of Refusal | Has Typed Codes? |
|---------|------|----------------|-----------------|
| `analytics` | `dashboard_render.go:160` | Closure returns `DashboardWidgetResult` with `result.Refused = err.Error()` | ❌ Messages are dynamic strings |
| `api/graphql` | `tokens.go:99` | Closure returns `(TokenRecord, error)` with `CodeUnauthenticated` | ❌ Only one kind — always Unauthenticated |
| `manifest` | `app_cli.go:118` | Closure writes JSON envelope, returns `exitError(code, reason)` | ❌ Uses numeric exit codes, writes message strings |

### TypeScript — Refusal Patterns

| Layer | File | Pattern | Has Typed Codes? |
|-------|------|---------|-----------------|
| **Task template** | `web/src/domain/tasktemplate/types.ts:569` | `TemplateRefusal` class + `REASON_*` constants | ✅ Mirrors Go enum (good) |
| **ContextVM/mutation** | `web/src/domain/mutation/contextvm.ts:216` | `classifyRefusal()` — substring matching on `conflict`/`stale`/`already_claimed`/`not found`/`incomplete` | ❌ String matching |
| **Mutation service** | `web/src/domain/mutation/service.ts:347` | Signed outcome `'refused'` → queue state `'conflicted'` or `'rejected'` | ❌ Relies on `classifyRefusal()` |
| **Planners** | `*-planner.ts` | `const refuse = (reason) => ({ kind: 'refused', reason })` | ❌ String reason |
| **Queue** | `web/src/domain/mutation/queue.ts:20` | `QueueState = 'conflicted' \| 'rejected'` | ❌ String union (narrow enough) |
| **Guest visibility** | `web/src/domain/store/guest-visibility.ts` | `denied()` returns `{ kind: 'denied', rules: [] }` | ❌ String kind |

### Overlap Between TASK 1 and TASK 2 Findings

The five misclassified Conflict() sites (TASK 1) are **all also missing typed codes** (TASK 2):

| Misclassified Site | TASK 1 Problem | TASK 2 Problem |
|-------------------|----------------|----------------|
| `formula_invalid` | Wrong ErrorKind | No enum constant, confusable with `cook_failed` |
| `cook_failed` | Wrong ErrorKind | No enum constant, confusable with `formula_invalid` |
| `epoch_key_not_held` | Wrong ErrorKind | No enum constant, confusable with `epoch_key_stale` |
| `rotation_without_recipients` | Wrong ErrorKind | No enum constant |
| `epoch_distribution_failed` | Wrong ErrorKind | No enum constant |

Additionally, three call sites are **correctly Conflict() but still lack typed codes**: `queue_locked`, `queue_version_conflict`, `queue_leased`. These are genuine concurrent-state conflicts, so TASK 1 doesn't flag them, but they share the TASK 2 deficit.

### Adjacent Defects (not fixes — observations only)

1. **`RemoteRejection()` does substring classification on untrusted coordinator messages** (`mutation.go:195-213`). A coordinator could return a message containing "conflict" to be treated as one, even for a policy rejection. The code parameter (`taskfabric.ConflictErrorCode`) mitigates this partially but the substring fallback is still active. The TypeScript `classifyRefusal()` has the same design (`contextvm.ts:216-226`).

2. **`queue_flush_conflicted` summaries lose per-entry granularity** (`mutation_queue.go:978`). It reports "N queued mutation(s) conflicted" as a single aggregated error, preventing the caller from determining which entries actually conflicted.

3. **Dashboard widget `refuse()` closure** (`dashboard_render.go:160`) writes `err.Error()` into `result.Refused` — the error message is the code. A widget refactoring to change a message also changes the code a downstream consumer matches on.

4. **The native Manifest CLI exit codes** (`cmd/manifest/agent_cli.go:29-38`) and `bdcompat` exit codes (`internal/bdcompat/output.go:23-49`) are two separate but numerically identical tables. If one grows a new code, the other must be updated manually. No test connects them.

5. **The `Classify()` substring fallback** (`errors.go:137-152`) uses `strings.Contains(message, "conflict")` which is over-broad — any error containing the word "conflict" in any context (e.g., "conflicting team policy") will be classified as ErrorConflict. This is the base vulnerability that makes typed codes necessary: without a typed code, the layer that converts errors to exit codes falls back to parsing the message.

### The Exemplary Pattern (tasktemplate)

The tasktemplate package demonstrates the correct approach:

```go
// types.go — enumerated constants
const (
    ReasonTemplateInvalid = "template_invalid"
    ReasonTemplateScope   = "template_scope_mismatch"
    // ... 37 more
)

// types.go — typed error
type Refusal struct {
    Reason string  // always one of the Reason* constants
    Detail string
}

// types.go — extractor for callers who need to match on the reason
func RefusalReason(err error) string { ... }
```

```typescript
// types.ts — same pattern mirrored
export class TemplateRefusal extends Error {
    readonly reason: string
    readonly detail: string
}
export const REASON_TEMPLATE_INVALID = 'template_invalid'
export function refuse(reason: string, detail = ''): TemplateRefusal { ... }
export function refusalReason(error: unknown): string { ... }
```

The Go↔TypeScript parallelism is proven by a conformance test corpus (`corpus.test.ts:198-219`) that asserts specific vectors yield specific `REASON_*` codes, not just specific messages.

---

## Proposed Remediation

### Canonical Refusal-Code Enum (for cliapp package)

Add to `internal/cliapp/` a typed refusal code set modeled on the tasktemplate pattern:

```go
// refusal_codes.go
type RefusalCode string

const (
    // Conflict (concurrent state) — genuine conflicts
    CodeRevisionMismatch        RefusalCode = "revision_mismatch"
    CodeTeamKeyEpochForked      RefusalCode = "team_key_epoch_forked"
    CodeEpochKeyStale           RefusalCode = "epoch_key_stale"
    CodeQueueLocked             RefusalCode = "queue_locked"
    CodeQueueVersionConflict    RefusalCode = "queue_version_conflict"
    CodeQueueLeased             RefusalCode = "queue_leased"
    CodeQueueFlushConflicted    RefusalCode = "queue_flush_conflicted"

    // Usage (validation) — currently misclassified as Conflict
    CodeFormulaInvalid              RefusalCode = "formula_invalid"
    CodeFormulaCookFailed           RefusalCode = "cook_failed"
    CodeRotationWithoutRecipients   RefusalCode = "rotation_without_recipients"

    // Internal (operational) — currently misclassified as Conflict
    CodeEpochDistributionFailed RefusalCode = "epoch_distribution_failed"

    // Rejected (authority) — currently misclassified as Conflict
    CodeEpochKeyNotHeld         RefusalCode = "epoch_key_not_held"

    // Remote rejection (omnibus)
    CodeRemoteRejected          RefusalCode = "remote_rejected"
)
```

### Call Site Migration Table

| Current | → Proposed Kind | → Proposed Code |
|---------|----------------|-----------------|
| `Conflict("formula_invalid", err)` | `Usage` | `CodeFormulaInvalid` |
| `Conflict("cook_failed", err)` | `Usage` | `CodeFormulaCookFailed` |
| `Conflict("epoch_key_not_held", ...)` | `Rejected` | `CodeEpochKeyNotHeld` |
| `Conflict("rotation_without_recipients", ...)` | `Usage` | `CodeRotationWithoutRecipients` |
| `Conflict("epoch_distribution_failed", err)` | `Internal` | `CodeEpochDistributionFailed` |
| `Conflict("revision_mismatch", ...)` | (unchanged) | `CodeRevisionMismatch` |
| `Conflict("team_key_epoch_forked", ...)` | (unchanged) | `CodeTeamKeyEpochForked` |
| `Outcome(ErrorConflict, "epoch_key_stale", ...)` | (unchanged) | `CodeEpochKeyStale` |
| `Conflict("queue_locked", err)` | (unchanged) | `CodeQueueLocked` |
| `Conflict("queue_version_conflict", err)` | (unchanged) | `CodeQueueVersionConflict` |
| `Conflict("queue_leased", err)` | (unchanged) | `CodeQueueLeased` |
| `Conflict("queue_flush_conflicted", ...)` | (unchanged) | `CodeQueueFlushConflicted` |

### TypeScript Migration (contextvm.ts)

Replace `classifyRefusal()` substring matching with code-based dispatch:

```typescript
// Today: parses message
if (lower.includes('conflict') || lower.includes('stale') || ...) return 'conflict'

// After: coordinator returns a typed refusal_code, matched in a map
const CONFLICT_CODES = new Set([
  'revision_mismatch', 'team_key_epoch_forked', 'epoch_key_stale',
  'queue_locked', 'queue_version_conflict', 'queue_leased', 'queue_flush_conflicted',
])
if (CONFLICT_CODES.has(refusalCode)) return 'conflict'
```

### Test to Enumerate All Codes

Add a test that:
1. Enumerates all `RefusalCode` constants via reflection or a registry pattern
2. Asserts every code used at a call site appears in the enum
3. Asserts no two codes are identical
4. Asserts the migration table above is complete (the test is the table)

```go
func TestRefusalCodesAreCompleteAndUnique(t *testing.T) {
    // Verify all Conflict/refuse call sites use a RefusalCode constant
    // Verify no duplicate codes
    // Verify the code-to-kind mapping is exhaustive
}
```

A simpler approach: the `RefusalCode` type's `Kind()` method returns the `ErrorKind` and the test verifies that every call site passes a `RefusalCode` (not a bare string).

---

## Remediation Size Estimate

| Work Item | Effort | Risk |
|-----------|--------|------|
| Define `RefusalCode` enum + `Kind()` method | Small (1 file, ~30 lines) | Low |
| Fix 5 misclassified sites (new ErrorKind) | Small (5 lines changed) | Medium — could change exit codes for edge cases |
| Update 7 correct Conflict sites (pass constants) | Small (7 lines) | Low |
| Update `RemoteRejection()` to use codes | Small | Low |
| Update TypeScript `classifyRefusal()` | Small (~10 lines) | Low — must stay compatible with old coordinators during rollout |
| Enumerate-all-codes test | Small (~50 lines) | Low |
| Dashboard/tokens/CLI refuse() → typed codes | Medium (3 packages) | Medium — changes observable behavior |
| Conformance test between Go+TS refusal codes | Small | Low |

**Total**: ~1-2 day implementation, fits in a single bead. The tasktemplate package provides a ready template.

**Recommendation**: File one bead covering the complete typed-code rollout. If the dashboard/tokens/CLI refuse() packages are deprioritized, file a second bead for those as follow-up.

---

## Call Site Quick Reference (Full Enumeration)

### Go — Conflict() call sites (all non-test)

```
cmd/bd/formula_commands.go:51          cliapp.Conflict("formula_invalid", err)
internal/cliapp/formula_commands.go:128 Conflict("cook_failed", err)
internal/cliapp/memory_sealing.go:149   Outcome(ErrorConflict, "epoch_key_stale", ...)
internal/cliapp/memory_sealing.go:155   Conflict("epoch_key_not_held", ...)
internal/cliapp/mutation_queue.go:978   Conflict("queue_flush_conflicted", ...)
internal/cliapp/mutation_queue.go:1005  Conflict("queue_locked", err)
internal/cliapp/mutation_queue.go:1007  Conflict("queue_version_conflict", err)
internal/cliapp/mutation_queue.go:1009  Conflict("queue_leased", err)
internal/cliapp/revision.go:78          Conflict("revision_mismatch", ...)
internal/cliapp/security.go:69          Conflict("team_key_epoch_forked", ...)
internal/cliapp/security.go:154         Conflict("rotation_without_recipients", ...)
internal/cliapp/security.go:197         Conflict("epoch_distribution_failed", err)
internal/cliapp/mutation.go:196         RemoteRejection → Conflict/Rejected/NotFound/Incomplete
```

### Go — refuse() call sites (pooled counts)

```
internal/tasktemplate/canonical.go      7 calls  →  refuse(ReasonTemplateInvalid|ReasonFactsInvalid, ...)
internal/tasktemplate/instantiate.go   50 calls  →  refuse(Reason*, ...)
internal/tasktemplate/recurrence.go     2 calls  →  refuse(ReasonFactsInvalid, ...)
internal/analytics/dashboard_render.go 16 calls  →  refuse(err|fmt.Errorf(...))
internal/api/graphql/tokens.go          6 calls  →  refuse()
cmd/manifest/app_cli.go                 3 calls  →  refuse(code, err, envelope)
```

### TypeScript — refusal call sites (selected)

```
web/src/domain/tasktemplate/canonical.ts      7 calls  →  refuse(REASON_*, ...)
web/src/domain/tasktemplate/instantiate.ts   ~50 calls →  refuse(REASON_*, ...)
web/src/domain/tasktemplate/form.ts          ~12 calls →  (sets Reason* constants on result objects)
web/src/domain/mutation/contextvm.ts           1 call   →  classifyRefusal(message, code)
web/src/domain/mutation/service.ts             1 call   →  outcome.refusal === 'conflict' check
web/src/domain/mutation/*-planner.ts           3 calls  →  refuse(reason) → { kind: 'refused', reason }
web/src/domain/protocol/presence.ts           11 calls  →  refuse(reason) → { display: false, ... }
```